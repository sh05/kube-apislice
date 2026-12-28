package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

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
	Scheme        *runtime.Scheme
	KubeClients   *kube.Clients
	DeleteTimeout time.Duration
	Now           func() time.Time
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

	// Enforce TTL expiration by initiating safe deletion.
	if ps.Spec.TTL != "" {
		if ttl, err := time.ParseDuration(ps.Spec.TTL); err == nil && ttl > 0 && !ps.CreationTimestamp.IsZero() {
			exp := ps.CreationTimestamp.Add(ttl).UTC()
			ps.Status.ExpiresAt = &metav1.Time{Time: exp}
			if !r.now().Before(exp) {
				logger.Info("PreviewSlice TTL expired; triggering ordered deletion", "previewID", ps.Spec.PreviewID, "expiresAt", exp)
				if err := r.Delete(ctx, &ps); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: 1 * time.Second}, nil
			}
		}
	}

	if !controllerutil.ContainsFinalizer(&ps, FinalizerName) {
		controllerutil.AddFinalizer(&ps, FinalizerName)
		if err := r.Update(ctx, &ps); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 100 * time.Millisecond}, nil
	}

	if err := config.ValidatePreviewID(ps.Spec.PreviewID); err != nil {
		return r.markFailed(ctx, &ps, "InvalidPreviewID", err.Error())
	}

	mode, err := config.ParseSliceMode(ps.Spec.Mode)
	if err != nil || (mode != config.ModeGroup && mode != config.ModeShard) {
		return r.markFailed(ctx, &ps, "InvalidMode", fmt.Sprintf("invalid PreviewSlice mode %q", ps.Spec.Mode))
	}

	target := buildTargetConfig(&ps)
	opCfg := target.EffectiveOperator()

	// Load submitted bundle ConfigMap (must reside in apislice-system).
	var bundleCM corev1.ConfigMap
	if err := r.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: ps.Spec.BundleConfigMapName}, &bundleCM); err != nil {
		if apierrors.IsNotFound(err) {
			return r.markApplying(ctx, &ps, fmt.Sprintf("waiting for BundleConfigMap %s/%s", config.PlatformNamespace, ps.Spec.BundleConfigMapName), 3*time.Second)
		}
		return ctrl.Result{}, err
	}
	docs := make(map[string][]byte, len(bundleCM.Data))
	for k, v := range bundleCM.Data {
		docs[k] = []byte(v)
	}

	// Determine effective cert TTL and either delegate TLS to cert-manager or reuse/rotate self-signed secret.
	var parsedSliceTTL, parsedCertTTL time.Duration
	if ps.Spec.TTL != "" {
		parsedSliceTTL, _ = time.ParseDuration(ps.Spec.TTL)
	}
	if ps.Spec.CertTTL != "" {
		parsedCertTTL, _ = time.ParseDuration(ps.Spec.CertTTL)
	}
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

	bundle, err := manifest.BuildBundleFromManifestDocs(manifest.BuildOptions{
		PreviewID:        ps.Spec.PreviewID,
		Mode:             mode,
		Target:           target,
		Image:            ps.Spec.Image,
		TLS:              tlsBundle,
		CertIssuer:       certIssuerRef,
		CertTTL:          certTTL,
		TenantNamespaces: ps.Spec.TenantNamespaces,
	}, docs)
	if err != nil {
		return r.markFailed(ctx, &ps, "BundleBuildFailed", err.Error())
	}

	targetGroup := ps.Spec.BaseGroup
	if mode == config.ModeGroup {
		targetGroup = config.TargetGroup(ps.Spec.PreviewID, ps.Spec.BaseGroup)
	}

	// Zero-trust in-cluster guardrail check before creating ANY resource.
	if err := guardrail.ValidateBundle(bundle, guardrail.ValidateOptions{
		BaseGroup:             target.BaseGroup,
		TargetGroup:           targetGroup,
		PreviewID:             ps.Spec.PreviewID,
		Plurals:               target.AllPlurals(),
		Mode:                  mode,
		WebhookServiceName:    opCfg.WebhookServiceName,
		WebhookTLSSecretName:  opCfg.WebhookTLSSecretName,
		CertManagerEnabled:    certIssuerRef != nil,
		ExtraAllowedResources: target.ExtraAllowedResources,
	}); err != nil {
		recordGuardrailRejection()
		recordReconcileResult("guardrail_rejected")
		recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseFailed)
		setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionFalse, "GuardrailRejected", err.Error())
		return r.markFailed(ctx, &ps, "GuardrailRejected", err.Error())
	}
	setCondition(&ps.Status.Conditions, ps.Generation, "GuardrailPassed", metav1.ConditionTrue, "Passed", "all guardrails satisfied")

	var certNotAfter time.Time
	if tlsBundle != nil {
		certNotAfter = tlsBundle.NotAfter
	} else if sec, secErr := r.KubeClients.Kube.CoreV1().Secrets(systemNS).Get(ctx, opCfg.WebhookTLSSecretName, metav1.GetOptions{}); secErr == nil {
		if na, parseErr := certs.ParseLeafNotAfter(sec.Data["tls.crt"]); parseErr == nil {
			certNotAfter = na
		}
	}

	crdRecords := state.NewCRDRecords(target, targetGroup)
	var crdNames []string
	for _, c := range bundle.CRDs {
		crdNames = append(crdNames, c.Name)
	}
	primary := target.PrimaryCRD()
	owned := state.NewOwnedResourcesWithOperator(ps.Spec.PreviewID, mode, opCfg, crdNames, bundle.ValidatingWebhook != nil, bundle.MutatingWebhook != nil, bundle.TenantNSNames)
	if certIssuerRef != nil {
		owned.TLSCertificate = opCfg.WebhookTLSSecretName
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
		TTL:               ps.Spec.TTL,
		CertExpiresAt:     certNotAfter,
		CertIssuerRef:     certIssuerRef,
		Members:           bundle.MemberRefs(),
		OwnedResources:    owned,
		VerificationScope: state.NewVerificationScope(mode, target.BaseGroup, targetGroup, crdRecords),
	}

	if err := kube.Apply(ctx, r.KubeClients, bundle, rec); err != nil {
		setCondition(&ps.Status.Conditions, ps.Generation, "Applied", metav1.ConditionFalse, "ApplyError", err.Error())
		return r.markFailed(ctx, &ps, "ApplyError", err.Error())
	}
	setCondition(&ps.Status.Conditions, ps.Generation, "Applied", metav1.ConditionTrue, "Applied", "ApplySet bundle applied")

	ready, reason, err := kube.CheckReady(ctx, r.KubeClients, rec)
	if err != nil {
		return ctrl.Result{}, err
	}

	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.ApplySetID = rec.ApplySetID
	ps.Status.TargetGroup = rec.TargetGroup
	ps.Status.SystemNamespace = rec.SystemNamespace
	ps.Status.TenantNamespaces = rec.TenantNamespaces
	if !certNotAfter.IsZero() {
		ps.Status.CertExpiresAt = &metav1.Time{Time: certNotAfter}
	} else {
		ps.Status.CertExpiresAt = nil
	}
	ps.Status.StallReason = ""
	ps.Status.RemainingCRCount = 0

	if !ready {
		return r.markApplying(ctx, &ps, reason, 3*time.Second)
	}

	rec.Phase = state.PhaseReady
	_ = state.Save(ctx, r.KubeClients.Kube, rec)

	runtimeNSs, _ := kube.ManagedRuntimeNamespaces(ctx, r.KubeClients, ps.Spec.PreviewID)
	liveCRs := r.countLiveCRs(ctx, rec)
	ps.Status.Phase = PhaseReady
	ps.Status.Message = "slice ready"
	ps.Status.ManagedRuntimeNamespaces = runtimeNSs
	ps.Status.LiveCRCount = liveCRs
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionTrue, "Ready", "all readiness probes passed")
	if err := r.Status().Update(ctx, &ps); err != nil {
		return ctrl.Result{}, err
	}
	recordReconcileResult("ready")
	recordSlicePhase(ps.Spec.PreviewID, string(mode), PhaseReady)
	recordCertExpiry(ps.Spec.PreviewID, certNotAfter)
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *PreviewSliceReconciler) reconcileDelete(ctx context.Context, ps *platformv1alpha1.PreviewSlice) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(ps, FinalizerName) {
		return ctrl.Result{}, nil
	}

	_, err := state.Load(ctx, r.KubeClients.Kube, ps.Spec.PreviewID)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil {
		_, delErr := kube.Delete(ctx, r.KubeClients, kube.DeleteOptions{
			PreviewID: ps.Spec.PreviewID,
			Timeout:   r.deleteTimeout(),
		})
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
				recordReconcileResult("delete_stalled")
				recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhaseDeleteStalled)
				return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
			}
			return ctrl.Result{}, delErr
		}
	}

	// Remove the submitted BundleConfigMap only if its preview-id label matches this slice.
	if ps.Spec.BundleConfigMapName != "" {
		var cm corev1.ConfigMap
		if err := r.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: ps.Spec.BundleConfigMapName}, &cm); err == nil {
			if cm.Labels[config.LabelPreviewID] == ps.Spec.PreviewID {
				_ = r.Delete(ctx, &cm)
			}
		}
	}

	controllerutil.RemoveFinalizer(ps, FinalizerName)
	if err := r.Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	recordReconcileResult("deleted")
	clearSliceMetrics(ps.Spec.PreviewID, ps.Spec.Mode)
	return ctrl.Result{}, nil
}

func (r *PreviewSliceReconciler) loadOrGenerateTLS(ctx context.Context, systemNS string, op config.OperatorConfig, certTTL time.Duration) (*certs.Bundle, error) {
	sec, err := r.KubeClients.Kube.CoreV1().Secrets(systemNS).Get(ctx, op.WebhookTLSSecretName, metav1.GetOptions{})
	if err == nil {
		ca := sec.Data["ca.crt"]
		crt := sec.Data["tls.crt"]
		key := sec.Data["tls.key"]
		if len(ca) > 0 && len(crt) > 0 && len(key) > 0 {
			if notAfter, parseErr := certs.ParseLeafNotAfter(crt); parseErr == nil {
				remaining := notAfter.Sub(r.now())
				minRemaining := certTTL / 5
				if minRemaining > time.Hour {
					minRemaining = time.Hour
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
	return certs.GenerateWebhookTLSWithTTL(op.WebhookServiceName, systemNS, certTTL)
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
	ps.Status.ObservedGeneration = ps.Generation
	ps.Status.Phase = PhaseFailed
	ps.Status.Message = msg
	setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, reason, msg)
	if err := r.Status().Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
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

func buildTargetConfig(ps *platformv1alpha1.PreviewSlice) *config.TargetConfig {
	crds := make([]config.CRDConfig, 0, len(ps.Spec.CRDs))
	for _, c := range ps.Spec.CRDs {
		var probe map[string]any
		if c.ProbeSpecJSON != "" {
			_ = json.Unmarshal([]byte(c.ProbeSpecJSON), &probe)
		}
		var verProbes map[string]map[string]any
		if len(c.VersionProbeSpecsJSON) > 0 {
			verProbes = map[string]map[string]any{}
			for ver, raw := range c.VersionProbeSpecsJSON {
				var m map[string]any
				if json.Unmarshal([]byte(raw), &m) == nil {
					verProbes[ver] = m
				}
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
		op = &config.OperatorConfig{
			ServiceAccountName:   ps.Spec.Operator.ServiceAccountName,
			DeploymentName:       ps.Spec.Operator.DeploymentName,
			WebhookServiceName:   ps.Spec.Operator.WebhookServiceName,
			WebhookTLSSecretName: ps.Spec.Operator.WebhookTLSSecretName,
		}
	}
	var extra []config.AllowedResourceRule
	for _, e := range ps.Spec.ExtraAllowedResources {
		extra = append(extra, config.AllowedResourceRule{
			APIGroup:  e.APIGroup,
			Resources: append([]string(nil), e.Resources...),
		})
	}
	return &config.TargetConfig{
		Name:                  ps.Spec.PreviewID,
		BaseGroup:             ps.Spec.BaseGroup,
		CRDs:                  crds,
		Operator:              op,
		ExtraAllowedResources: extra,
	}
}

// SetupWithManager registers PreviewSliceReconciler with the controller-runtime Manager.
func (r *PreviewSliceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&platformv1alpha1.PreviewSlice{}).
		Complete(r)
}
