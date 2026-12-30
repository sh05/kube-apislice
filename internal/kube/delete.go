package kube

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

// StallError indicates that ordered teardown halted because CR deletion or controller-created
// runtime namespace cleanup did not finish before timeout. All ApplySet members (including any
// CRD conversion backend) stay intact.
type StallError struct {
	PreviewID   string
	Diagnostics *state.StallDiagnostics
}

func (e *StallError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "delete stalled for apislice %q at phase %s: %s",
		e.PreviewID, e.Diagnostics.StalledPhase, e.Diagnostics.Reason)
	for _, cr := range e.Diagnostics.RemainingCRs {
		fmt.Fprintf(&b, "\n  - CR %s %s/%s (deletionTimestamp=%s, finalizers=%v, status=%s %q)",
			cr.CRD, cr.Namespace, cr.Name, cr.DeletionTimestamp, cr.Finalizers, cr.StatusPhase, cr.StatusMessage)
	}
	for _, ns := range e.Diagnostics.RemainingManagedNamespaces {
		fmt.Fprintf(&b, "\n  - managed runtime Namespace %s still exists", ns)
	}
	for _, pod := range e.Diagnostics.ControllerPods {
		fmt.Fprintf(&b, "\n  - controller pod %s/%s (phase=%s, ready=%v)",
			pod.Namespace, pod.Name, pod.Phase, pod.Ready)
	}
	return b.String()
}

// DeleteOptions configures ordered two-phase apislice teardown.
type DeleteOptions struct {
	PreviewID  string
	Timeout    time.Duration
	KeepRecord bool
	// Fallback metadata used only if PreviewRecord ConfigMap is already missing.
	FallbackBaseGroup string
	FallbackVersion   string
	FallbackKind      string
	FallbackPlural    string
}

// ManagedRuntimeNamespaces lists runtime Namespaces dynamically created by this slice's controller.
func ManagedRuntimeNamespaces(ctx context.Context, clients *Clients, previewID string) ([]string, error) {
	sel := fmt.Sprintf("%s=%s,%s=%s",
		config.LabelPreviewID, previewID,
		config.LabelCreatedBy, config.CreatedByPreviewController,
	)
	list, err := clients.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for _, ns := range list.Items {
		names = append(names, ns.Name)
	}
	sort.Strings(names)
	return names, nil
}

// Delete executes two-phase ordered teardown for a multi-tenant apislice:
// 1. Delete all owned CRs across all namespaces while keeping Controller, Webhook/Conversion backend, RBAC, TLS Secret, CRD, TenantNSs, SystemNS intact.
//    In shard mode, only CRs carrying apislice.sh05.dev/preview-id=<id> are targeted.
// 2. Wait until 0 owned CRs AND 0 controller-created runtime namespaces remain. On timeout, persist DeleteStalled diagnostics and return *StallError.
// 3. Delete ValidatingWebhookConfiguration (and MutatingWebhookConfiguration if present).
// 4. Delete Controller Deployment, Service, Secret, ClusterRoleBinding, ClusterRole, ServiceAccount.
// 5. (group mode only) Delete owned CRDs and wait for NotFound.
// 6. Delete ApplySet Tenant Namespaces + System Namespace and wait for NotFound.
// 7. Delete ApplySet parent ConfigMap (unless KeepRecord is true).
func Delete(ctx context.Context, clients *Clients, opts DeleteOptions) (*state.PreviewRecord, error) {
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 60 * time.Second
	}

	rec, err := state.Load(ctx, clients.Kube, opts.PreviewID)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("load PreviewRecord for %s: %w", opts.PreviewID, err)
		}
		if opts.FallbackBaseGroup == "" {
			return nil, fmt.Errorf("PreviewRecord %s/%s not found (specify fallback target metadata if already removed)",
				config.PlatformNamespace, config.PreviewRecordName(opts.PreviewID))
		}
		targetGroup := config.TargetGroup(opts.PreviewID, opts.FallbackBaseGroup)
		var tenants []string
		for _, t := range config.DefaultTenantNamespaces {
			tenants = append(tenants, config.TenantNamespace(opts.PreviewID, t))
		}
		crdName := config.PreviewCRDName(opts.FallbackPlural, targetGroup)
		crdRec := state.CRDRecord{
			Name:           crdName,
			Kind:           opts.FallbackKind,
			Plural:         opts.FallbackPlural,
			Versions:       []string{opts.FallbackVersion},
			StorageVersion: opts.FallbackVersion,
		}
		rec = &state.PreviewRecord{
			PreviewID:         opts.PreviewID,
			Mode:              config.ModeGroup,
			BaseGroup:         opts.FallbackBaseGroup,
			TargetGroup:       targetGroup,
			Version:           opts.FallbackVersion,
			Kind:              opts.FallbackKind,
			Plural:            opts.FallbackPlural,
			CRDs:              []state.CRDRecord{crdRec},
			SystemNamespace:   config.SystemNamespace(opts.PreviewID),
			TenantNamespaces:  tenants,
			NamespacePrefix:   config.NamespacePrefix(opts.PreviewID),
			OwnedResources:    state.NewOwnedResources(opts.PreviewID, config.ModeGroup, []string{crdName}, true, false, tenants),
			VerificationScope: state.NewVerificationScope(config.ModeGroup, opts.FallbackBaseGroup, targetGroup, []state.CRDRecord{crdRec}),
		}
	}

	recordPhase := func(phase state.Phase) {
		rec.Phase = phase
		rec.StallDiagnostics = nil
		_ = state.Save(ctx, clients.Kube, rec)
	}

	// Refuse tampered or inconsistent PreviewRecords before issuing any deletion.
	if rec.PreviewID != opts.PreviewID {
		return rec, fmt.Errorf("refusing to delete slice %q: PreviewRecord previewID %q mismatch", opts.PreviewID, rec.PreviewID)
	}
	expectedSysNS := config.SystemNamespace(opts.PreviewID)
	if rec.SystemNamespace != expectedSysNS {
		return rec, fmt.Errorf("refusing to delete slice %q: PreviewRecord systemNamespace %q must equal %q", opts.PreviewID, rec.SystemNamespace, expectedSysNS)
	}
	if rec.EffectiveMode() == config.ModeGroup {
		if rec.TargetGroup == rec.BaseGroup || !strings.HasPrefix(rec.TargetGroup, opts.PreviewID+".") {
			return rec, fmt.Errorf("refusing to delete slice %q: invalid group-mode targetGroup %q (baseGroup=%q)", opts.PreviewID, rec.TargetGroup, rec.BaseGroup)
		}
	}

	crds := rec.EffectiveCRDs()
	listOpts := crListOptionsForRecord(rec)

	// Stage 1: Delete CRs across all namespaces while leaving Controller, Webhook/Conversion backend, RBAC, TLS Secret, CRD, and Namespaces running.
	existingCRDs := map[string]bool{}
	for _, crdRec := range crds {
		crdName := crdRec.Name
		if crdName == "" {
			crdName = config.PreviewCRDName(crdRec.Plural, rec.TargetGroup)
		}
		crdObj, getErr := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crdName, metav1.GetOptions{})
		if apierrors.IsNotFound(getErr) {
			existingCRDs[crdName] = false
			continue
		}
		if getErr != nil {
			return rec, getErr
		}
		if rec.EffectiveMode() == config.ModeGroup {
			if err := verifyOwnedLabels("CustomResourceDefinition", crdName, crdObj.Labels, opts.PreviewID, rec.ApplySetID); err != nil {
				return rec, err
			}
		}
		existingCRDs[crdName] = true
	}

	if len(crds) > 0 {
		recordPhase(state.PhaseDeletingCRs)
		for _, crdRec := range crds {
			crdName := crdRec.Name
			if crdName == "" {
				crdName = config.PreviewCRDName(crdRec.Plural, rec.TargetGroup)
			}
			if !existingCRDs[crdName] {
				continue
			}
			gvr := schema.GroupVersionResource{
				Group:    rec.TargetGroup,
				Version:  crdRec.StorageVersion,
				Resource: crdRec.Plural,
			}
			list, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, listOpts)
			if err != nil && !apierrors.IsNotFound(err) {
				return rec, fmt.Errorf("list CRs for %s: %w", crdName, err)
			}
			if list != nil {
				for _, item := range list.Items {
					if rec.EffectiveMode() == config.ModeShard {
						if item.GetLabels()[config.LabelPreviewID] != opts.PreviewID ||
							!strings.HasPrefix(item.GetNamespace(), config.NamespacePrefix(opts.PreviewID)) {
							continue
						}
					}
					err := clients.Dynamic.Resource(gvr).Namespace(item.GetNamespace()).Delete(ctx, item.GetName(), metav1.DeleteOptions{})
					if err != nil && !apierrors.IsNotFound(err) {
						return rec, fmt.Errorf("delete CR %s %s/%s: %w", crdRec.Plural, item.GetNamespace(), item.GetName(), err)
					}
				}
			}
		}
	}

	// Stage 2: Wait for finalizers AND all controller-created runtime namespaces to disappear.
	recordPhase(state.PhaseWaitingCRDeletion)
	deadline := time.Now().Add(opts.Timeout)
	for {
		var remItems []remainingCRWithCRD
		for _, crdRec := range crds {
			crdName := crdRec.Name
			if crdName == "" {
				crdName = config.PreviewCRDName(crdRec.Plural, rec.TargetGroup)
			}
			if !existingCRDs[crdName] {
				continue
			}
			gvr := schema.GroupVersionResource{
				Group:    rec.TargetGroup,
				Version:  crdRec.StorageVersion,
				Resource: crdRec.Plural,
			}
			rem, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, listOpts)
			if err != nil && !apierrors.IsNotFound(err) {
				return rec, fmt.Errorf("poll CR deletion for %s: %w", crdName, err)
			}
			if rem != nil {
				for _, item := range rem.Items {
					if rec.EffectiveMode() == config.ModeShard {
						if item.GetLabels()[config.LabelPreviewID] != opts.PreviewID ||
							!strings.HasPrefix(item.GetNamespace(), config.NamespacePrefix(opts.PreviewID)) {
							continue
						}
					}
					// Re-issue delete for CRs created during finalization so teardown converges.
					if item.GetDeletionTimestamp() == nil {
						_ = clients.Dynamic.Resource(gvr).Namespace(item.GetNamespace()).Delete(ctx, item.GetName(), metav1.DeleteOptions{})
					}
					remItems = append(remItems, remainingCRWithCRD{CRD: crdName, Item: item})
				}
			}
		}
		remNS, err := ManagedRuntimeNamespaces(ctx, clients, opts.PreviewID)
		if err != nil {
			return rec, fmt.Errorf("poll managed runtime namespaces: %w", err)
		}
		if len(remItems) == 0 && len(remNS) == 0 {
			break
		}
		if time.Now().After(deadline) {
			diag := buildStallDiagnostics(ctx, clients, rec, remItems, remNS)
			rec.Phase = state.PhaseDeleteStalled
			rec.StallDiagnostics = diag
			_ = state.Save(ctx, clients.Kube, rec)
			return rec, &StallError{
				PreviewID:   opts.PreviewID,
				Diagnostics: diag,
			}
		}
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}

	// Stage 3: Delete Validating/Mutating WebhookConfigurations (verify ownership labels first).
	recordPhase(state.PhaseDeletingWebhook)
	if rec.OwnedResources.ValidatingWebhook != "" {
		if err := deleteOwnedWebhook(ctx, clients, rec.OwnedResources.ValidatingWebhook, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if rec.OwnedResources.MutatingWebhook != "" {
		if err := deleteOwnedMutatingWebhook(ctx, clients, rec.OwnedResources.MutatingWebhook, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}

	// Stage 4: Delete Controller Deployment, Service, NetworkPolicy, Secret, Certificate, RBAC, ServiceAccount.
	recordPhase(state.PhaseDeletingWorkload)
	if rec.OwnedResources.Deployment != "" {
		if err := deleteOwnedDeployment(ctx, clients, expectedSysNS, rec.OwnedResources.Deployment, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if rec.OwnedResources.Service != "" {
		if err := deleteOwnedService(ctx, clients, expectedSysNS, rec.OwnedResources.Service, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if rec.OwnedResources.NetworkPolicy != "" {
		if err := deleteOwnedNetworkPolicy(ctx, clients, expectedSysNS, rec.OwnedResources.NetworkPolicy, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if rec.OwnedResources.TLSSecret != "" {
		if rec.CertIssuerRef == nil {
			if err := deleteOwnedSecret(ctx, clients, expectedSysNS, rec.OwnedResources.TLSSecret, opts.PreviewID, rec.ApplySetID); err != nil {
				return rec, err
			}
		} else {
			if err := ignoreNotFound(clients.Kube.CoreV1().Secrets(expectedSysNS).Delete(ctx, rec.OwnedResources.TLSSecret, metav1.DeleteOptions{})); err != nil {
				return rec, fmt.Errorf("delete Secret: %w", err)
			}
		}
	}
	if rec.OwnedResources.TLSCertificate != "" || (rec.CertIssuerRef != nil && rec.OwnedResources.TLSSecret != "") {
		certName := rec.OwnedResources.TLSCertificate
		if certName == "" {
			certName = rec.OwnedResources.TLSSecret
		}
		if certName != "" {
			if err := clients.Dynamic.Resource(certificateGVR).Namespace(expectedSysNS).Delete(ctx, certName, metav1.DeleteOptions{}); err != nil &&
				!apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
				return rec, fmt.Errorf("delete cert-manager Certificate: %w", err)
			}
		}
	}
	if rec.OwnedResources.ProxyTLSSecret != "" {
		if err := deleteOwnedSecret(ctx, clients, expectedSysNS, rec.OwnedResources.ProxyTLSSecret, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if rec.OwnedResources.ProxyCAConfigMap != "" {
		if err := deleteOwnedConfigMap(ctx, clients, expectedSysNS, rec.OwnedResources.ProxyCAConfigMap, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	if err := deleteOwnedClusterRoleBinding(ctx, clients, rec.OwnedResources.ClusterRoleBinding, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}
	if err := deleteOwnedClusterRole(ctx, clients, rec.OwnedResources.ClusterRole, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}
	if rec.OwnedResources.ServiceAccount != "" {
		if err := deleteOwnedServiceAccount(ctx, clients, expectedSysNS, rec.OwnedResources.ServiceAccount, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}

	// Stage 5: Delete owned CRDs and wait for NotFound (group mode only; NEVER delete shared CRDs in shard mode).
	if rec.EffectiveMode() == config.ModeGroup {
		ownedCRDs := rec.OwnedResources.EffectiveCRDs()
		if len(ownedCRDs) > 0 {
			recordPhase(state.PhaseDeletingCRD)
			crdDeadline := time.Now().Add(opts.Timeout)
			for _, crdName := range ownedCRDs {
				if err := deleteOwnedCRD(ctx, clients, crdName, opts.PreviewID, rec.ApplySetID); err != nil {
					return rec, err
				}
			}
			for _, crdName := range ownedCRDs {
				name := crdName
				if err := pollUntil(ctx, crdDeadline, 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
					exists, err := existsCRD(ctx, clients, name)
					if err != nil {
						return false, "", err
					}
					return !exists, fmt.Sprintf("CRD %s still terminating", name), nil
				}); err != nil {
					return rec, fmt.Errorf("wait CRD %s deleted: %w", name, err)
				}
			}
		}
	}

	// Stage 6: Delete ApplySet Tenant Namespaces + System Namespace and wait for NotFound.
	recordPhase(state.PhaseDeletingNamespace)
	nsDeadline := time.Now().Add(opts.Timeout)
	allSliceNS := append([]string(nil), rec.TenantNamespaces...)
	if expectedSysNS != "" {
		allSliceNS = append(allSliceNS, expectedSysNS)
	}
	for _, nsName := range allSliceNS {
		if err := deleteOwnedNamespace(ctx, clients, nsName, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	for _, nsName := range allSliceNS {
		if err := pollUntil(ctx, nsDeadline, 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
			_, err := clients.Kube.CoreV1().Namespaces().Get(ctx, nsName, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, "", nil
			}
			if err != nil {
				return false, "", err
			}
			return false, fmt.Sprintf("Namespace %s still terminating", nsName), nil
		}); err != nil {
			return rec, fmt.Errorf("wait Namespace %s deleted: %w", nsName, err)
		}
	}

	// Stage 7: Delete ApplySet parent ConfigMap unless caller explicitly kept it.
	if !opts.KeepRecord {
		if err := state.Delete(ctx, clients.Kube, opts.PreviewID); err != nil {
			return rec, fmt.Errorf("delete PreviewRecord: %w", err)
		}
	}
	return rec, nil
}

type remainingCRWithCRD struct {
	CRD  string
	Item unstructured.Unstructured
}

const maxStallDiagnosticCRs = 50

func buildStallDiagnostics(ctx context.Context, clients *Clients, rec *state.PreviewRecord, remaining []remainingCRWithCRD, remainingNS []string) *state.StallDiagnostics {
	var convProtected []string
	for _, c := range rec.EffectiveCRDs() {
		if c.ConversionEnabled {
			convProtected = append(convProtected, c.Name)
		}
	}
	diag := &state.StallDiagnostics{
		StalledPhase:               state.PhaseWaitingCRDeletion,
		Reason:                     fmt.Sprintf("%d CR(s) and %d managed runtime namespace(s) remained after waiting for finalizer cleanup", len(remaining), len(remainingNS)),
		RecordedAt:                 time.Now().UTC(),
		RemainingManagedNamespaces: remainingNS,
		ConversionProtectedCRDs:    convProtected,
	}
	for i, rc := range remaining {
		if i >= maxStallDiagnosticCRs {
			break
		}
		item := rc.Item
		delTS := ""
		if ts := item.GetDeletionTimestamp(); ts != nil {
			delTS = ts.UTC().Format(time.RFC3339)
		}
		phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
		msg, _, _ := unstructured.NestedString(item.Object, "status", "message")
		diag.RemainingCRs = append(diag.RemainingCRs, state.RemainingCRInfo{
			CRD:               rc.CRD,
			Namespace:         item.GetNamespace(),
			Name:              item.GetName(),
			DeletionTimestamp: delTS,
			Finalizers:        item.GetFinalizers(),
			StatusPhase:       phase,
			StatusMessage:     msg,
		})
	}
	depLabel := rec.OwnedResources.Deployment
	if depLabel == "" {
		depLabel = config.OperatorDeploymentName
	}
	pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=" + depLabel,
	})
	if err == nil {
		for _, p := range pods.Items {
			ready := false
			msg := p.Status.Message
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					ready = true
				} else if c.Type == corev1.PodReady && msg == "" {
					msg = c.Message
				}
			}
			diag.ControllerPods = append(diag.ControllerPods, state.PodHealthInfo{
				Namespace: p.Namespace,
				Name:      p.Name,
				Phase:     string(p.Status.Phase),
				Ready:     ready,
				Message:   msg,
			})
		}
	}
	return diag
}

func existsCRD(ctx context.Context, c *Clients, name string) (bool, error) {
	_, err := c.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func verifyOwnedLabels(kind, name string, labels map[string]string, previewID, applySetID string) error {
	if got := labels[config.LabelPreviewID]; got != previewID {
		return fmt.Errorf("refusing to delete %s/%s: label %s=%q does not match preview %q",
			kind, name, config.LabelPreviewID, got, previewID)
	}
	if applySetID != "" {
		if got := labels[applyset.LabelPartOf]; got != applySetID {
			return fmt.Errorf("refusing to delete %s/%s: label %s=%q does not match applyset %q",
				kind, name, applyset.LabelPartOf, got, applySetID)
		}
	}
	return nil
}

func deleteOwnedWebhook(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("ValidatingWebhookConfiguration", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedMutatingWebhook(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.Kube.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("MutatingWebhookConfiguration", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.AdmissionregistrationV1().MutatingWebhookConfigurations().Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedClusterRoleBinding(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.Kube.RbacV1().ClusterRoleBindings().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("ClusterRoleBinding", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.RbacV1().ClusterRoleBindings().Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedClusterRole(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.Kube.RbacV1().ClusterRoles().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("ClusterRole", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.RbacV1().ClusterRoles().Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedCRD(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("CustomResourceDefinition", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.APIExt.ApiextensionsV1().CustomResourceDefinitions().Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedDeployment(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("Deployment", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.AppsV1().Deployments(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedService(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("Service", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.CoreV1().Services(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedNetworkPolicy(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.NetworkingV1().NetworkPolicies(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("NetworkPolicy", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.NetworkingV1().NetworkPolicies(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedSecret(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("Secret", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.CoreV1().Secrets(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedConfigMap(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("ConfigMap", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.CoreV1().ConfigMaps(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedServiceAccount(ctx context.Context, c *Clients, namespace, name, previewID, applySetID string) error {
	obj, err := c.Kube.CoreV1().ServiceAccounts(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("ServiceAccount", namespace+"/"+name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.CoreV1().ServiceAccounts(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func deleteOwnedNamespace(ctx context.Context, c *Clients, name, previewID, applySetID string) error {
	obj, err := c.Kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := verifyOwnedLabels("Namespace", name, obj.Labels, previewID, applySetID); err != nil {
		return err
	}
	return ignoreNotFound(c.Kube.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{}))
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
