package operator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/guardrail"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/state"
)

const (
	// FinalizerName holds deletion of PreviewSlice until ordered teardown finishes completely.
	FinalizerName = "platform.apislice.sh05.dev/finalizer"

	PhasePending       = "Pending"
	PhaseApplying      = "Applying"
	PhaseReady         = "Ready"
	PhaseDeleting      = "Deleting"
	PhaseDeleteStalled = "DeleteStalled"
	PhaseFailed        = "Failed"
)

// PreviewSliceReconciler reconciles PreviewSlice CRs inside apislice-system using the same
// TLS, guardrail, ApplySet, readiness, and ordered-teardown engine as the apislice CLI.
type PreviewSliceReconciler struct {
	client.Client
	Scheme                  *runtime.Scheme
	KubeClients             *kube.Clients
	DeleteTimeout           time.Duration
	MaxActiveSlices         int
	MaxConcurrentReconciles int
	AllowedExtraResources   []config.AllowedResourceRule
	AllowedProxyImages      []string
	DefaultProxyImage       string
	PlatformNamespace       string
	Now                     func() time.Time
	Recorder                events.EventRecorder

	quotaMu  sync.Mutex
	admitted map[string]bool
}

func (r *PreviewSliceReconciler) releaseAdmitted(name string) {
	r.quotaMu.Lock()
	defer r.quotaMu.Unlock()
	if r.admitted != nil {
		delete(r.admitted, name)
	}
}

func (r *PreviewSliceReconciler) tryAdmitSlice(ctx context.Context, name string, alreadyPersisted bool) (bool, int, error) {
	r.quotaMu.Lock()
	defer r.quotaMu.Unlock()
	if r.admitted == nil {
		r.admitted = map[string]bool{}
	}
	alreadyAdmitted := alreadyPersisted || r.admitted[name]
	otherActive, err := r.countOtherActiveSlicesLocked(ctx, name)
	if err != nil {
		return false, 0, err
	}
	if !alreadyAdmitted && otherActive >= r.MaxActiveSlices {
		return false, otherActive, nil
	}
	r.admitted[name] = true
	return true, otherActive + 1, nil
}

func isActiveSlicePhase(phase string) bool {
	switch phase {
	case PhaseApplying, PhaseReady, PhaseDeleting, PhaseDeleteStalled:
		return true
	default:
		return false
	}
}

func (r *PreviewSliceReconciler) countOtherActiveSlices(ctx context.Context, excludeName string) (int, error) {
	r.quotaMu.Lock()
	defer r.quotaMu.Unlock()
	return r.countOtherActiveSlicesLocked(ctx, excludeName)
}

func (r *PreviewSliceReconciler) countOtherActiveSlicesLocked(ctx context.Context, excludeName string) (int, error) {
	var list platformv1alpha1.PreviewSliceList
	if err := r.List(ctx, &list, client.InNamespace(config.PlatformNamespace)); err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, s := range list.Items {
		if s.Name == excludeName {
			continue
		}
		if isActiveSlicePhase(s.Status.Phase) {
			seen[s.Name] = true
		}
	}
	for name := range r.admitted {
		if name != excludeName {
			seen[name] = true
		}
	}
	return len(seen), nil
}

func (r *PreviewSliceReconciler) refreshActiveSlicesMetric(ctx context.Context) {
	if count, err := r.countOtherActiveSlices(ctx, ""); err == nil {
		recordActiveSlices(count)
	}
}

func (r *PreviewSliceReconciler) emitEvent(ps *platformv1alpha1.PreviewSlice, eventType, reason, action, msg string) {
	if r.Recorder != nil && ps != nil {
		r.Recorder.Eventf(ps, nil, eventType, reason, action, "%s", msg)
	}
}

func computeBundleDigest(
	ps *platformv1alpha1.PreviewSlice,
	docs map[string][]byte,
	tlsBundle *certs.Bundle,
	proxyTLS *certs.Bundle,
	proxyImage string,
	certIssuer *config.CertIssuerRef,
	certTTL time.Duration,
) string {
	h := sha256.New()
	specJSON, _ := json.Marshal(ps.Spec)
	_, _ = h.Write(specJSON)
	_, _ = h.Write([]byte{0})

	keys := make([]string, 0, len(docs))
	for k := range docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(docs[k])
		_, _ = h.Write([]byte{0})
	}
	if tlsBundle != nil {
		certSum := sha256.Sum256(tlsBundle.ServerCert)
		_, _ = h.Write([]byte("self-signed:"))
		_, _ = h.Write(certSum[:])
	} else if certIssuer != nil {
		_, _ = h.Write([]byte("cert-manager:"))
		_, _ = h.Write([]byte(certIssuer.String()))
		_, _ = h.Write([]byte("|"))
		_, _ = h.Write([]byte(certTTL.String()))
	}
	if proxyTLS != nil {
		proxySum := sha256.Sum256(proxyTLS.ServerCert)
		_, _ = h.Write([]byte("proxy-tls:"))
		_, _ = h.Write(proxySum[:])
	}
	if proxyImage != "" {
		_, _ = h.Write([]byte("proxy-image:"))
		_, _ = h.Write([]byte(proxyImage))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (r *PreviewSliceReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *PreviewSliceReconciler) deleteTimeout() time.Duration {
	if r.DeleteTimeout > 0 {
		return r.DeleteTimeout
	}
	return 10 * time.Second
}

func (r *PreviewSliceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var ps platformv1alpha1.PreviewSlice
	if err := r.Get(ctx, req.NamespacedName, &ps); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	beforeStatus := ps.Status.DeepCopy()
	prevPhase := ps.Status.Phase

	// Refuse slices submitted outside apislice-system.
	if ps.Namespace != config.PlatformNamespace {
		ps.Status.ObservedGeneration = ps.Generation
		ps.Status.Phase = PhaseFailed
		ps.Status.Message = fmt.Sprintf("PreviewSlice must reside in %s (got %s)", config.PlatformNamespace, ps.Namespace)
		setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "InvalidNamespace", ps.Status.Message)
		_ = r.Status().Update(ctx, &ps)
		return ctrl.Result{}, nil
	}

	// Deletion path: ordered teardown with automatic requeue when DeleteStalled.
	if !ps.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &ps)
	}

	// Enforce TTL expiration (resetting origin when extendedAt is newer than creationTimestamp).
	var parsedSliceTTL, parsedCertTTL time.Duration
	if ps.Spec.TTL != "" {
		ttl, err := time.ParseDuration(ps.Spec.TTL)
		if err != nil || ttl <= 0 {
			return r.markFailed(ctx, &ps, "InvalidSpec", fmt.Sprintf("invalid spec.ttl %q (must be a positive Go duration, e.g. 24h)", ps.Spec.TTL))
		}
		parsedSliceTTL = ttl
		if !ps.CreationTimestamp.IsZero() {
			base := ps.CreationTimestamp.Time
			if ps.Spec.ExtendedAt != nil && ps.Spec.ExtendedAt.After(base) {
				base = ps.Spec.ExtendedAt.Time
			}
			exp := base.Add(ttl).UTC()
			ps.Status.ExpiresAt = &metav1.Time{Time: exp}
			if !r.now().Before(exp) {
				logger.Info("PreviewSlice TTL expired; triggering ordered deletion", "previewID", ps.Spec.PreviewID, "expiresAt", exp)
				r.emitEvent(&ps, corev1.EventTypeNormal, "TTLExpired", "Expire", fmt.Sprintf("TTL expired at %s; triggering ordered deletion", exp.Format(time.RFC3339)))
				if err := r.Delete(ctx, &ps); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: 1 * time.Second}, nil
			}
		}
	}
	if ps.Spec.CertTTL != "" {
		cttl, err := time.ParseDuration(ps.Spec.CertTTL)
		if err != nil || cttl <= 0 {
			return r.markFailed(ctx, &ps, "InvalidSpec", fmt.Sprintf("invalid spec.certTTL %q (must be a positive Go duration, e.g. 24h)", ps.Spec.CertTTL))
		}
		parsedCertTTL = cttl
	}

	if err := config.ValidatePreviewID(ps.Spec.PreviewID); err != nil {
		return r.markFailed(ctx, &ps, "InvalidPreviewID", err.Error())
	}
	if ps.Name != ps.Spec.PreviewID {
		return r.markFailed(ctx, &ps, "PreviewIDMismatch", fmt.Sprintf("PreviewSlice metadata.name %q must equal spec.previewID %q", ps.Name, ps.Spec.PreviewID))
	}

	if !controllerutil.ContainsFinalizer(&ps, FinalizerName) {
		controllerutil.AddFinalizer(&ps, FinalizerName)
		if err := r.Update(ctx, &ps); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 100 * time.Millisecond}, nil
	}

	mode, err := config.ParseSliceMode(ps.Spec.Mode)
	if err != nil || (mode != config.ModeGroup && mode != config.ModeShard) {
		return r.markFailed(ctx, &ps, "InvalidMode", fmt.Sprintf("invalid PreviewSlice mode %q", ps.Spec.Mode))
	}

	targetGroup := ps.Spec.BaseGroup
	if mode == config.ModeGroup {
		targetGroup = config.TargetGroup(ps.Spec.PreviewID, ps.Spec.BaseGroup)
	}
	if strings.TrimSpace(ps.Spec.TargetGroup) != "" && ps.Spec.TargetGroup != targetGroup {
		return r.markFailed(ctx, &ps, "InvalidTargetGroup", fmt.Sprintf("spec.targetGroup %q must equal %q for mode %s", ps.Spec.TargetGroup, targetGroup, mode))
	}

	target, err := buildTargetConfig(&ps)
	if err != nil {
		return r.markFailed(ctx, &ps, "InvalidSpec", err.Error())
	}
	opCfg := target.EffectiveOperator()

	if unapproved := findUnapprovedExtraResources(target.ExtraAllowedResources, r.AllowedExtraResources); len(unapproved) > 0 {
		msg := fmt.Sprintf("unapproved spec.extraAllowedResources entries (not permitted by operator --allowed-extra-resources): %s", strings.Join(unapproved, ", "))
		recordGuardrailRejection()
		recordReconcileResult("guardrail_rejected")
		recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseFailed)
		r.emitEvent(&ps, corev1.EventTypeWarning, "GuardrailRejected", "Validate", msg)
		setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionFalse, "GuardrailRejected", msg)
		return r.markFailed(ctx, &ps, "GuardrailRejected", msg)
	}

	// Load submitted bundle ConfigMap (must reside in config.PlatformNamespace).
	// Use PhasePending while waiting so missing submissions do not consume active quota slots.
	var bundleCM corev1.ConfigMap
	if err := r.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: ps.Spec.BundleConfigMapName}, &bundleCM); err != nil {
		if apierrors.IsNotFound(err) {
			return r.markPending(ctx, &ps, "WaitingForBundle", fmt.Sprintf("waiting for BundleConfigMap %s/%s", config.PlatformNamespace, ps.Spec.BundleConfigMapName), 3*time.Second)
		}
		return ctrl.Result{}, err
	}
	docs, err := manifest.DecodeBundleConfigMap(&bundleCM)
	if err != nil {
		return r.markFailed(ctx, &ps, "BundleDecodeFailed", err.Error())
	}

	// Determine effective cert TTL and either delegate TLS to cert-manager or reuse/rotate self-signed secret.
	certTTL := certs.EffectiveCertTTL(parsedCertTTL, parsedSliceTTL)
	systemNS := config.SystemNamespace(ps.Spec.PreviewID)

	var (
		certIssuerRef *config.CertIssuerRef
		tlsBundle     *certs.Bundle
	)
	if ps.Spec.CertIssuerRef != nil {
		ref := (&config.CertIssuerRef{
			Name:  ps.Spec.CertIssuerRef.Name,
			Kind:  ps.Spec.CertIssuerRef.Kind,
			Group: ps.Spec.CertIssuerRef.Group,
		}).Normalized()
		if err := config.ValidateCertIssuerRef(&ref); err != nil {
			return r.markFailed(ctx, &ps, "InvalidCertIssuer", err.Error())
		}
		certIssuerRef = &ref
	} else {
		var err error
		tlsBundle, err = r.loadOrGenerateTLS(ctx, systemNS, opCfg, certTTL)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	var (
		proxyTLS          *certs.Bundle
		proxyImage        string
		proxyPort         int32
		proxyRewriteNS    bool
		apiProxyRequested bool
	)
	if ps.Spec.APIProxy != nil && ps.Spec.APIProxy.Enabled && (mode == config.ModeShard || ps.Spec.APIProxy.RewriteNamespaces) {
		apiProxyRequested = true
		proxyRewriteNS = ps.Spec.APIProxy.RewriteNamespaces
		proxyPort = ps.Spec.APIProxy.Port
		if proxyPort <= 0 {
			proxyPort = config.DefaultProxyPort
		}
		if err := config.ValidateAPIProxyConfig(&config.APIProxyConfig{
			Enabled:           true,
			Image:             ps.Spec.APIProxy.Image,
			Port:              proxyPort,
			RewriteNamespaces: proxyRewriteNS,
		}); err != nil {
			return r.markFailed(ctx, &ps, "InvalidAPIProxy", err.Error())
		}
		if err := config.ValidateProxyImageAllowed(ps.Spec.APIProxy.Image, r.DefaultProxyImage, r.AllowedProxyImages); err != nil {
			recordGuardrailRejection()
			recordReconcileResult("guardrail_rejected")
			recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseFailed)
			r.emitEvent(&ps, corev1.EventTypeWarning, "GuardrailRejected", "Validate", err.Error())
			setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionFalse, "GuardrailRejected", err.Error())
			return r.markFailed(ctx, &ps, "GuardrailRejected", err.Error())
		}
		proxyImage = strings.TrimSpace(ps.Spec.APIProxy.Image)
		if proxyImage == "" {
			proxyImage = strings.TrimSpace(r.DefaultProxyImage)
		}
		if proxyImage == "" {
			proxyImage = config.DefaultProxyImage
		}
		var err error
		proxyTLS, err = r.loadOrGenerateProxyTLS(ctx, systemNS, certTTL)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	bundle, err := manifest.BuildBundleFromManifestDocs(manifest.BuildOptions{
		PreviewID:                 ps.Spec.PreviewID,
		Mode:                      mode,
		Target:                    target,
		Image:                     ps.Spec.Image,
		TLS:                       tlsBundle,
		ProxyTLS:                  proxyTLS,
		CertIssuer:                certIssuerRef,
		CertTTL:                   certTTL,
		TenantNamespaces:          ps.Spec.TenantNamespaces,
		EnforcePSARestricted:      ps.Spec.EnforcePSARestricted,
		NetworkPolicyEnabled:      ps.Spec.NetworkPolicy,
		APIProxyEnabled:           apiProxyRequested,
		APIProxyImage:             proxyImage,
		APIProxyPort:              proxyPort,
		APIProxyRewriteNamespaces: proxyRewriteNS,
		PlatformNamespace:         config.ResolvePlatformNamespace(r.PlatformNamespace),
	}, docs)
	if err != nil {
		return r.markFailed(ctx, &ps, "BundleBuildFailed", err.Error())
	}

	// Zero-trust in-cluster guardrail check before creating ANY resource.
	if err := guardrail.ValidateBundle(bundle, guardrail.ValidateOptions{
		BaseGroup:             target.BaseGroup,
		TargetGroup:           targetGroup,
		PreviewID:             ps.Spec.PreviewID,
		Plurals:               target.AllPlurals(),
		Mode:                  mode,
		ServiceAccountName:    opCfg.ServiceAccountName,
		DeploymentName:        opCfg.DeploymentName,
		WebhookServiceName:    opCfg.WebhookServiceName,
		WebhookTLSSecretName:  opCfg.WebhookTLSSecretName,
		CertManagerEnabled:    certIssuerRef != nil,
		EnforcePSARestricted:  ps.Spec.EnforcePSARestricted,
		NetworkPolicyEnabled:  ps.Spec.NetworkPolicy,
		APIProxyEnabled:       apiProxyRequested,
		ExtraAllowedResources: target.ExtraAllowedResources,
	}); err != nil {
		recordGuardrailRejection()
		recordReconcileResult("guardrail_rejected")
		recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseFailed)
		r.emitEvent(&ps, corev1.EventTypeWarning, "GuardrailRejected", "Validate", err.Error())
		setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionFalse, "GuardrailRejected", err.Error())
		return r.markFailed(ctx, &ps, "GuardrailRejected", err.Error())
	}
	setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionTrue, "Passed", "all guardrails satisfied")

	var certNotAfter time.Time
	var digestTLS *certs.Bundle
	if bundle.Secret != nil && tlsBundle != nil {
		certNotAfter = tlsBundle.NotAfter.UTC().Truncate(time.Second)
		digestTLS = tlsBundle
	} else if bundle.Certificate != nil {
		if sec, secErr := r.KubeClients.Kube.CoreV1().Secrets(systemNS).Get(ctx, opCfg.WebhookTLSSecretName, metav1.GetOptions{}); secErr == nil {
			if na, parseErr := certs.ParseLeafNotAfter(sec.Data["tls.crt"]); parseErr == nil {
				certNotAfter = na.UTC().Truncate(time.Second)
			}
		}
	}

	if proxyTLS != nil && !proxyTLS.NotAfter.IsZero() {
		proxyExp := proxyTLS.NotAfter.UTC().Truncate(time.Second)
		if certNotAfter.IsZero() || proxyExp.Before(certNotAfter) {
			certNotAfter = proxyExp
		}
	}

	digest := computeBundleDigest(&ps, docs, digestTLS, proxyTLS, proxyImage, certIssuerRef, certTTL)
	crdRecords := state.NewCRDRecords(target, targetGroup)
	primary := target.PrimaryCRD()
	owned := manifest.OwnedResourcesFromBundle(bundle, opCfg, certIssuerRef)
	var apiProxyRec *config.APIProxyConfig
	if apiProxyRequested {
		apiProxyRec = &config.APIProxyConfig{
			Enabled:           true,
			Image:             proxyImage,
			Port:              proxyPort,
			RewriteNamespaces: proxyRewriteNS,
		}
	}
	rec := &state.PreviewRecord{
		PreviewID:         ps.Spec.PreviewID,
		Mode:              mode,
		ModeReason:        "reconciled by PreviewSlice operator",
		ApplySetID:        bundle.ApplySetID,
		BaseGroup:         target.BaseGroup,
		TargetGroup:       targetGroup,
		Version:           primary.EffectiveStorageVersion(),
		Kind:              primary.Kind,
		Plural:            primary.Plural,
		CRDs:              crdRecords,
		SystemNamespace:   bundle.SystemNSName,
		TenantNamespaces:  bundle.TenantNSNames,
		NamespacePrefix:   bundle.NamespacePrefix,
		Image:             ps.Spec.Image,
		Phase:             state.PhaseApplying,
		AppliedDigest:     digest,
		TTL:               ps.Spec.TTL,
		CertExpiresAt:     certNotAfter,
		CertIssuerRef:     certIssuerRef,
		APIProxy:          apiProxyRec,
		Members:           bundle.MemberRefs(),
		OwnedResources:    owned,
		VerificationScope: state.NewVerificationScope(mode, target.BaseGroup, targetGroup, crdRecords),
	}

	prevRec, prevErr := state.Load(ctx, r.KubeClients.Kube, ps.Spec.PreviewID)
	if prevErr != nil && !apierrors.IsNotFound(prevErr) {
		return ctrl.Result{}, prevErr
	}

	if r.MaxActiveSlices > 0 {
		alreadyPersisted := prevErr == nil || ps.Status.Phase == PhaseApplying || ps.Status.Phase == PhaseReady
		admitted, totalActive, listErr := r.tryAdmitSlice(ctx, ps.Name, alreadyPersisted)
		if listErr != nil {
			return ctrl.Result{}, listErr
		}
		if !admitted {
			otherActive := totalActive
			msg := fmt.Sprintf("waiting for cluster capacity (%d/%d active slices)", otherActive, r.MaxActiveSlices)
			recordActiveSlices(otherActive)
			ps.Status.ObservedGeneration = ps.Generation
			ps.Status.Phase = PhasePending
			ps.Status.Message = msg
			setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "QuotaExceeded", msg)
			if !apiequality.Semantic.DeepEqual(beforeStatus, &ps.Status) {
				if err := r.Status().Update(ctx, &ps); err != nil {
					return ctrl.Result{}, err
				}
			}
			if prevPhase != PhasePending {
				r.emitEvent(&ps, corev1.EventTypeWarning, "QuotaExceeded", "Admit", msg)
				recordQuotaRejection()
			}
			recordReconcileResult("quota_pending")
			recordSlicePhase(ps.Spec.PreviewID, string(mode), PhasePending)
			return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
		}
		recordActiveSlices(totalActive)
	}

	needsApply := prevErr != nil ||
		prevRec.AppliedDigest != digest ||
		prevRec.Phase == state.PhaseApplying ||
		prevRec.Phase == state.PhaseFailed

	activeRec := rec
	if needsApply {
		if err := kube.Apply(ctx, r.KubeClients, bundle, rec); err != nil {
			if isTransientApplyError(err) {
				r.emitEvent(&ps, corev1.EventTypeWarning, "ApplyRetry", "Apply", err.Error())
				return r.markApplying(ctx, &ps, fmt.Sprintf("retrying transient apply error: %v", err), 3*time.Second)
			}
			r.emitEvent(&ps, corev1.EventTypeWarning, "ApplyError", "Apply", err.Error())
			setCondition(&ps.Status.Conditions, ps.Generation, "Applied", metav1.ConditionFalse, "ApplyError", err.Error())
			return r.markFailed(ctx, &ps, "ApplyError", err.Error())
		}
		r.emitEvent(&ps, corev1.EventTypeNormal, "Applied", "Apply", fmt.Sprintf("applied ApplySet %s (%d CRD(s))", rec.ApplySetID, len(rec.CRDs)))
	} else {
		activeRec = prevRec
	}
	setCondition(&ps.Status.Conditions, ps.Generation, "Applied", metav1.ConditionTrue, "Applied", "ApplySet bundle applied")

	ready, reason, err := kube.CheckReady(ctx, r.KubeClients, activeRec)
	if err != nil {
		return ctrl.Result{}, err
	}

	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.ApplySetID = activeRec.ApplySetID
	ps.Status.TargetGroup = activeRec.TargetGroup
	ps.Status.SystemNamespace = activeRec.SystemNamespace
	ps.Status.TenantNamespaces = activeRec.TenantNamespaces
	if !certNotAfter.IsZero() {
		ps.Status.CertExpiresAt = &metav1.Time{Time: certNotAfter}
	} else {
		ps.Status.CertExpiresAt = nil
	}
	ps.Status.StallReason = ""
	ps.Status.RemainingCRCount = 0

	if !ready {
		if !needsApply && prevRec != nil && prevRec.Phase == state.PhaseReady {
			prevRec.Phase = state.PhaseApplying
			_ = state.Save(ctx, r.KubeClients.Kube, prevRec)
		}
		return r.markApplying(ctx, &ps, reason, 3*time.Second)
	}

	if activeRec.Phase != state.PhaseReady || !activeRec.CertExpiresAt.UTC().Truncate(time.Second).Equal(certNotAfter) || activeRec.AppliedDigest != digest {
		activeRec.Phase = state.PhaseReady
		activeRec.CertExpiresAt = certNotAfter
		activeRec.AppliedDigest = digest
		_ = state.Save(ctx, r.KubeClients.Kube, activeRec)
	}

	runtimeNSs, _ := kube.ManagedRuntimeNamespaces(ctx, r.KubeClients, ps.Spec.PreviewID)
	liveCRs := r.countLiveCRs(ctx, activeRec)
	ps.Status.Phase = PhaseReady
	ps.Status.Message = "slice ready"
	ps.Status.ManagedRuntimeNamespaces = runtimeNSs
	ps.Status.LiveCRCount = liveCRs
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionTrue, "Ready", "all readiness probes passed")
	if !apiequality.Semantic.DeepEqual(beforeStatus, &ps.Status) {
		if err := r.Status().Update(ctx, &ps); err != nil {
			return ctrl.Result{}, err
		}
	}
	if prevPhase != PhaseReady {
		r.emitEvent(&ps, corev1.EventTypeNormal, "Ready", "Reconcile", "slice ready")
	}
	recordReconcileResult("ready")
	recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseReady)
	recordCertExpiry(ps.Spec.PreviewID, certNotAfter)
	r.refreshActiveSlicesMetric(ctx)
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *PreviewSliceReconciler) reconcileDelete(ctx context.Context, ps *platformv1alpha1.PreviewSlice) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(ps, FinalizerName) {
		return ctrl.Result{}, nil
	}

	// Only run teardown if metadata.name matches spec.previewID to prevent cross-slice deletion.
	if ps.Name == ps.Spec.PreviewID {
		_, err := state.Load(ctx, r.KubeClients.Kube, ps.Spec.PreviewID)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		delOpts := kube.DeleteOptions{
			PreviewID: ps.Spec.PreviewID,
			Timeout:   r.deleteTimeout(),
		}
		shouldDelete := err == nil
		if apierrors.IsNotFound(err) && ps.Spec.BaseGroup != "" && len(ps.Spec.CRDs) > 0 {
			c0 := ps.Spec.CRDs[0]
			delOpts.FallbackBaseGroup = ps.Spec.BaseGroup
			delOpts.FallbackVersion = c0.StorageVersion
			delOpts.FallbackKind = c0.Kind
			delOpts.FallbackPlural = c0.Plural
			shouldDelete = true
		}
		if shouldDelete {
			_, delErr := kube.Delete(ctx, r.KubeClients, delOpts)
			if delErr != nil {
				var stallErr *kube.StallError
				if errors.As(delErr, &stallErr) {
					ps.Status.ObservedGeneration = ps.Generation
					ps.Status.Phase = PhaseDeleteStalled
					ps.Status.Message = stallErr.Diagnostics.Reason
					ps.Status.StallReason = stallErr.Diagnostics.Reason
					ps.Status.RemainingCRCount = len(stallErr.Diagnostics.RemainingCRs)
					ps.Status.ManagedRuntimeNamespaces = stallErr.Diagnostics.RemainingManagedNamespaces
					setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "DeleteStalled", stallErr.Diagnostics.Reason)
					_ = r.Status().Update(ctx, ps)
					r.emitEvent(ps, corev1.EventTypeWarning, "DeleteStalled", "Teardown", stallErr.Diagnostics.Reason)
					recordReconcileResult("delete_stalled")
					recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhaseDeleteStalled)
					return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
				}
				ps.Status.ObservedGeneration = ps.Generation
				ps.Status.Phase = PhaseDeleting
				ps.Status.Message = delErr.Error()
				setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "DeleteError", delErr.Error())
				_ = r.Status().Update(ctx, ps)
				r.emitEvent(ps, corev1.EventTypeWarning, "DeleteError", "Teardown", delErr.Error())
				return ctrl.Result{}, delErr
			}
		}
	}

	// Remove the submitted BundleConfigMap ONLY when metadata.name == spec.previewID,
	// name carries the apislice-bundle- prefix, and ownership labels match this slice.
	if ps.Name == ps.Spec.PreviewID &&
		strings.HasPrefix(ps.Spec.BundleConfigMapName, "apislice-bundle-") {
		var cm corev1.ConfigMap
		if err := r.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: ps.Spec.BundleConfigMapName}, &cm); err == nil {
			if cm.Labels[config.LabelPreviewID] == ps.Spec.PreviewID &&
				cm.Labels[config.LabelManagedBy] == config.LabelManagedByValue {
				_ = r.Delete(ctx, &cm)
			}
		}
	}

	controllerutil.RemoveFinalizer(ps, FinalizerName)
	if err := r.Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	r.releaseAdmitted(ps.Name)
	r.emitEvent(ps, corev1.EventTypeNormal, "Deleted", "Teardown", "slice deleted cleanly")
	recordReconcileResult("deleted")
	clearSliceMetrics(ps.Spec.PreviewID, ps.Spec.Mode)
	r.refreshActiveSlicesMetric(ctx)
	return ctrl.Result{}, nil
}

func (r *PreviewSliceReconciler) loadOrGenerateTLSBundle(
	ctx context.Context,
	systemNS string,
	secretName string,
	certTTL time.Duration,
	generate func(time.Duration) (*certs.Bundle, error),
) (*certs.Bundle, error) {
	var prevCA []byte
	now := r.now()
	sec, err := r.KubeClients.Kube.CoreV1().Secrets(systemNS).Get(ctx, secretName, metav1.GetOptions{})
	if err == nil {
		ca := sec.Data["ca.crt"]
		prevCA = ca
		crt := sec.Data["tls.crt"]
		key := sec.Data["tls.key"]
		if len(ca) > 0 && len(crt) > 0 && len(key) > 0 {
			if notAfter, parseErr := certs.ParseLeafNotAfter(crt); parseErr == nil {
				remaining := notAfter.Sub(now)
				minRemaining := certTTL / 3
				if minRemaining > 8*time.Hour {
					minRemaining = 8 * time.Hour
				}
				if remaining > minRemaining {
					return &certs.Bundle{
						CABundle:   ca,
						ServerCert: crt,
						ServerKey:  key,
						NotAfter:   notAfter,
					}, nil
				}
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}
	next, genErr := generate(certTTL)
	if genErr != nil {
		return nil, genErr
	}
	// Dual-CA overlap avoids x509 outages during rolling update / secret propagation.
	if len(prevCA) > 0 {
		next.CABundle = certs.MergeCABundlesAt(prevCA, next.CABundle, now)
	}
	return next, nil
}

func (r *PreviewSliceReconciler) loadOrGenerateTLS(ctx context.Context, systemNS string, op config.OperatorConfig, certTTL time.Duration) (*certs.Bundle, error) {
	return r.loadOrGenerateTLSBundle(ctx, systemNS, op.WebhookTLSSecretName, certTTL, func(ttl time.Duration) (*certs.Bundle, error) {
		return certs.GenerateWebhookTLSWithTTL(op.WebhookServiceName, systemNS, ttl)
	})
}

func (r *PreviewSliceReconciler) loadOrGenerateProxyTLS(ctx context.Context, systemNS string, certTTL time.Duration) (*certs.Bundle, error) {
	return r.loadOrGenerateTLSBundle(ctx, systemNS, config.ProxyTLSSecretName, certTTL, func(ttl time.Duration) (*certs.Bundle, error) {
		return certs.GenerateLocalhostTLSWithTTL(systemNS, ttl)
	})
}

func (r *PreviewSliceReconciler) countLiveCRs(ctx context.Context, rec *state.PreviewRecord) int {
	listOpts := metav1.ListOptions{}
	if rec.EffectiveMode() == config.ModeShard {
		listOpts.LabelSelector = config.LabelPreviewID + "=" + rec.PreviewID
	}
	total := 0
	for _, crdRec := range rec.EffectiveCRDs() {
		gvr := schema.GroupVersionResource{Group: rec.TargetGroup, Version: crdRec.StorageVersion, Resource: crdRec.Plural}
		if list, err := r.KubeClients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, listOpts); err == nil {
			total += len(list.Items)
		}
	}
	return total
}

func (r *PreviewSliceReconciler) markPending(ctx context.Context, ps *platformv1alpha1.PreviewSlice, reason, msg string, requeueAfter time.Duration) (ctrl.Result, error) {
	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.Phase = PhasePending
	ps.Status.Message = msg
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, reason, msg)
	if err := r.Status().Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	recordReconcileResult("pending")
	recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhasePending)
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *PreviewSliceReconciler) markApplying(ctx context.Context, ps *platformv1alpha1.PreviewSlice, msg string, requeueAfter time.Duration) (ctrl.Result, error) {
	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.Phase = PhaseApplying
	ps.Status.Message = msg
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "Applying", msg)
	if err := r.Status().Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	recordReconcileResult("applying")
	recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhaseApplying)
	if ps.Status.CertExpiresAt != nil {
		recordCertExpiry(ps.Spec.PreviewID, ps.Status.CertExpiresAt.Time)
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *PreviewSliceReconciler) markFailed(ctx context.Context, ps *platformv1alpha1.PreviewSlice, reason, msg string) (ctrl.Result, error) {
	r.releaseAdmitted(ps.Name)
	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.Phase = PhaseFailed
	ps.Status.Message = msg
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, reason, msg)
	if err := r.Status().Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	if reason != "GuardrailRejected" && reason != "ApplyError" {
		r.emitEvent(ps, corev1.EventTypeWarning, reason, "Reconcile", msg)
	}
	if reason != "GuardrailRejected" {
		recordReconcileResult("failed")
		recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhaseFailed)
	}
	return ctrl.Result{}, nil
}

func setCondition(conds *[]metav1.Condition, gen int64, condType string, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(conds, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: gen,
		Reason:             reason,
		Message:            msg,
	})
}

func isTransientApplyError(err error) bool {
	return apierrors.IsConflict(err) ||
		apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) ||
		apierrors.IsServiceUnavailable(err)
}

func findUnapprovedExtraResources(requested, approved []config.AllowedResourceRule) []string {
	if len(requested) == 0 {
		return nil
	}
	allowMap := map[string]map[string]bool{}
	for _, rule := range approved {
		if allowMap[rule.APIGroup] == nil {
			allowMap[rule.APIGroup] = map[string]bool{}
		}
		for _, res := range rule.Resources {
			allowMap[rule.APIGroup][res] = true
		}
	}
	var rejected []string
	for _, rule := range requested {
		for _, res := range rule.Resources {
			if !allowMap[rule.APIGroup][res] {
				rejected = append(rejected, rule.APIGroup+"/"+res)
			}
		}
	}
	return rejected
}

func buildTargetConfig(ps *platformv1alpha1.PreviewSlice) (*config.TargetConfig, error) {
	crds := make([]config.CRDConfig, 0, len(ps.Spec.CRDs))
	for i, c := range ps.Spec.CRDs {
		var probe map[string]any
		if c.ProbeSpecJSON != "" {
			if err := json.Unmarshal([]byte(c.ProbeSpecJSON), &probe); err != nil {
				return nil, fmt.Errorf("invalid spec.crds[%d].probeSpecJSON: %w", i, err)
			}
		}
		var verProbes map[string]map[string]any
		if len(c.VersionProbeSpecsJSON) > 0 {
			verProbes = map[string]map[string]any{}
			for ver, raw := range c.VersionProbeSpecsJSON {
				var m map[string]any
				if err := json.Unmarshal([]byte(raw), &m); err != nil {
					return nil, fmt.Errorf("invalid spec.crds[%d].versionProbeSpecsJSON[%q]: %w", i, ver, err)
				}
				verProbes[ver] = m
			}
		}
		crds = append(crds, config.CRDConfig{
			Kind:              c.Kind,
			Plural:            c.Plural,
			Versions:          append([]string(nil), c.Versions...),
			StorageVersion:    c.StorageVersion,
			Conversion:        c.ConversionEnabled,
			ProbeSpec:         probe,
			VersionProbeSpecs: verProbes,
		})
	}
	var op *config.OperatorConfig
	if ps.Spec.Operator != nil {
		var extraNS, extraPod map[string]string
		if len(ps.Spec.Operator.ExtraNamespaceLabels) > 0 {
			extraNS = make(map[string]string, len(ps.Spec.Operator.ExtraNamespaceLabels))
			for k, v := range ps.Spec.Operator.ExtraNamespaceLabels {
				extraNS[k] = v
			}
		}
		if len(ps.Spec.Operator.ExtraPodLabels) > 0 {
			extraPod = make(map[string]string, len(ps.Spec.Operator.ExtraPodLabels))
			for k, v := range ps.Spec.Operator.ExtraPodLabels {
				extraPod[k] = v
			}
		}
		op = &config.OperatorConfig{
			ServiceAccountName:   ps.Spec.Operator.ServiceAccountName,
			DeploymentName:       ps.Spec.Operator.DeploymentName,
			WebhookServiceName:   ps.Spec.Operator.WebhookServiceName,
			WebhookTLSSecretName: ps.Spec.Operator.WebhookTLSSecretName,
			Args:                 append([]string(nil), ps.Spec.Operator.Args...),
			WebhookCertDir:       ps.Spec.Operator.WebhookCertDir,
			WebhookPort:          ps.Spec.Operator.WebhookPort,
			HealthPort:           ps.Spec.Operator.HealthPort,
			ExtraNamespaceLabels: extraNS,
			ExtraPodLabels:       extraPod,
		}
		if err := config.ValidateOperatorConfig(op); err != nil {
			return nil, fmt.Errorf("invalid spec.operator: %w", err)
		}
	}
	var extra []config.AllowedResourceRule
	for _, e := range ps.Spec.ExtraAllowedResources {
		extra = append(extra, config.AllowedResourceRule{
			APIGroup:  e.APIGroup,
			Resources: append([]string(nil), e.Resources...),
		})
	}
	target := &config.TargetConfig{
		Name:                  ps.Spec.PreviewID,
		BaseGroup:             ps.Spec.BaseGroup,
		CRDs:                  crds,
		Operator:              op,
		ExtraAllowedResources: extra,
	}
	if ps.Spec.APIProxy != nil {
		target.APIProxy = &config.APIProxyConfig{
			Enabled:           ps.Spec.APIProxy.Enabled,
			Image:             ps.Spec.APIProxy.Image,
			Port:              ps.Spec.APIProxy.Port,
			RewriteNamespaces: ps.Spec.APIProxy.RewriteNamespaces,
		}
	}
	if err := target.ValidateCore(); err != nil {
		return nil, err
	}
	return target, nil
}

func (r *PreviewSliceReconciler) mapConfigMapToPreviewSlices(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj == nil || obj.GetNamespace() != config.PlatformNamespace {
		return nil
	}
	var list platformv1alpha1.PreviewSliceList
	if err := r.List(ctx, &list, client.InNamespace(config.PlatformNamespace)); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, ps := range list.Items {
		if ps.Spec.BundleConfigMapName == obj.GetName() {
			reqs = append(reqs, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: ps.Namespace,
					Name:      ps.Name,
				},
			})
		}
	}
	return reqs
}

// SetupWithManager registers PreviewSliceReconciler with the controller-runtime Manager.
func (r *PreviewSliceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	workers := r.MaxConcurrentReconciles
	if workers <= 0 {
		workers = 4
	}
	bundlePred := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj != nil &&
			obj.GetNamespace() == config.PlatformNamespace &&
			strings.HasPrefix(obj.GetName(), "apislice-bundle-")
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&platformv1alpha1.PreviewSlice{}).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.mapConfigMapToPreviewSlices), builder.WithPredicates(bundlePred)).
		WithOptions(controller.Options{MaxConcurrentReconciles: workers}).
		Complete(r)
}
