package kube

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

// StallError indicates that ordered teardown halted because CR deletion or controller-created
// runtime namespace cleanup did not finish before timeout. All ApplySet members stay intact.
type StallError struct {
	PreviewID   string
	Diagnostics *state.StallDiagnostics
}

func (e *StallError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "delete stalled for apislice %q at phase %s: %s",
		e.PreviewID, e.Diagnostics.StalledPhase, e.Diagnostics.Reason)
	for _, cr := range e.Diagnostics.RemainingCRs {
		fmt.Fprintf(&b, "\n  - CR %s/%s (deletionTimestamp=%s, finalizers=%v, status=%s %q)",
			cr.Namespace, cr.Name, cr.DeletionTimestamp, cr.Finalizers, cr.StatusPhase, cr.StatusMessage)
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
// 1. Delete all CRs across all namespaces while keeping Controller, Webhook, RBAC, TLS Secret, CRD, TenantNSs, SystemNS intact.
// 2. Wait until 0 CRs AND 0 controller-created runtime namespaces remain. On timeout, persist DeleteStalled diagnostics and return *StallError.
// 3. Delete ValidatingWebhookConfiguration.
// 4. Delete Controller Deployment, Service, Secret, ClusterRoleBinding, ClusterRole, ServiceAccount.
// 5. Delete CRD and wait for NotFound.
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
		rec = &state.PreviewRecord{
			PreviewID:         opts.PreviewID,
			BaseGroup:         opts.FallbackBaseGroup,
			TargetGroup:       targetGroup,
			Version:           opts.FallbackVersion,
			Kind:              opts.FallbackKind,
			Plural:            opts.FallbackPlural,
			SystemNamespace:   config.SystemNamespace(opts.PreviewID),
			TenantNamespaces:  tenants,
			NamespacePrefix:   config.NamespacePrefix(opts.PreviewID),
			OwnedResources:    state.NewOwnedResources(opts.PreviewID, targetGroup, opts.FallbackPlural, tenants),
			VerificationScope: state.NewVerificationScope(opts.FallbackBaseGroup, targetGroup, opts.FallbackVersion, opts.FallbackKind),
		}
	}

	recordPhase := func(phase state.Phase) {
		rec.Phase = phase
		rec.StallDiagnostics = nil
		_ = state.Save(ctx, clients.Kube, rec)
	}

	gvr := schema.GroupVersionResource{
		Group:    rec.TargetGroup,
		Version:  rec.Version,
		Resource: rec.Plural,
	}

	// Stage 1: Delete CRs across all namespaces while leaving Controller, Webhook, RBAC, TLS Secret, CRD, and Namespaces running.
	crdExists, err := existsCRD(ctx, clients, rec.OwnedResources.CRD)
	if err != nil {
		return rec, err
	}
	if crdExists {
		recordPhase(state.PhaseDeletingCRs)
		list, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return rec, fmt.Errorf("list CRs for %s: %w", rec.OwnedResources.CRD, err)
		}
		if list != nil {
			for _, item := range list.Items {
				err := clients.Dynamic.Resource(gvr).Namespace(item.GetNamespace()).Delete(ctx, item.GetName(), metav1.DeleteOptions{})
				if err != nil && !apierrors.IsNotFound(err) {
					return rec, fmt.Errorf("delete CR %s/%s: %w", item.GetNamespace(), item.GetName(), err)
				}
			}
		}
	}

	// Stage 2: Wait for finalizers AND all controller-created runtime namespaces to disappear.
	recordPhase(state.PhaseWaitingCRDeletion)
	deadline := time.Now().Add(opts.Timeout)
	for {
		var remItems []unstructured.Unstructured
		if crdExists {
			rem, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return rec, fmt.Errorf("poll CR deletion for %s: %w", rec.OwnedResources.CRD, err)
			}
			if rem != nil {
				remItems = rem.Items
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

	// Stage 3: Delete ValidatingWebhookConfiguration (verify ownership labels first).
	recordPhase(state.PhaseDeletingWebhook)
	if err := deleteOwnedWebhook(ctx, clients, rec.OwnedResources.ValidatingWebhook, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}

	// Stage 4: Delete Controller Deployment, Service, Secret, RBAC, ServiceAccount.
	recordPhase(state.PhaseDeletingWorkload)
	if err := ignoreNotFound(clients.Kube.AppsV1().Deployments(rec.SystemNamespace).Delete(ctx, rec.OwnedResources.Deployment, metav1.DeleteOptions{})); err != nil {
		return rec, fmt.Errorf("delete Deployment: %w", err)
	}
	if err := ignoreNotFound(clients.Kube.CoreV1().Services(rec.SystemNamespace).Delete(ctx, rec.OwnedResources.Service, metav1.DeleteOptions{})); err != nil {
		return rec, fmt.Errorf("delete Service: %w", err)
	}
	if err := ignoreNotFound(clients.Kube.CoreV1().Secrets(rec.SystemNamespace).Delete(ctx, rec.OwnedResources.TLSSecret, metav1.DeleteOptions{})); err != nil {
		return rec, fmt.Errorf("delete Secret: %w", err)
	}
	if err := deleteOwnedClusterRoleBinding(ctx, clients, rec.OwnedResources.ClusterRoleBinding, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}
	if err := deleteOwnedClusterRole(ctx, clients, rec.OwnedResources.ClusterRole, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}
	if err := ignoreNotFound(clients.Kube.CoreV1().ServiceAccounts(rec.SystemNamespace).Delete(ctx, rec.OwnedResources.ServiceAccount, metav1.DeleteOptions{})); err != nil {
		return rec, fmt.Errorf("delete ServiceAccount: %w", err)
	}

	// Stage 5: Delete CRD and wait for NotFound.
	recordPhase(state.PhaseDeletingCRD)
	if err := deleteOwnedCRD(ctx, clients, rec.OwnedResources.CRD, opts.PreviewID, rec.ApplySetID); err != nil {
		return rec, err
	}
	if err := pollUntil(ctx, time.Now().Add(opts.Timeout), 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		exists, err := existsCRD(ctx, clients, rec.OwnedResources.CRD)
		if err != nil {
			return false, "", err
		}
		return !exists, fmt.Sprintf("CRD %s still terminating", rec.OwnedResources.CRD), nil
	}); err != nil {
		return rec, fmt.Errorf("wait CRD deleted: %w", err)
	}

	// Stage 6: Delete ApplySet Tenant Namespaces + System Namespace and wait for NotFound.
	recordPhase(state.PhaseDeletingNamespace)
	allSliceNS := append([]string(nil), rec.TenantNamespaces...)
	if rec.SystemNamespace != "" {
		allSliceNS = append(allSliceNS, rec.SystemNamespace)
	}
	for _, nsName := range allSliceNS {
		if err := deleteOwnedNamespace(ctx, clients, nsName, opts.PreviewID, rec.ApplySetID); err != nil {
			return rec, err
		}
	}
	for _, nsName := range allSliceNS {
		if err := pollUntil(ctx, time.Now().Add(opts.Timeout), 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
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

func buildStallDiagnostics(ctx context.Context, clients *Clients, rec *state.PreviewRecord, remaining []unstructured.Unstructured, remainingNS []string) *state.StallDiagnostics {
	diag := &state.StallDiagnostics{
		StalledPhase:               state.PhaseWaitingCRDeletion,
		Reason:                     fmt.Sprintf("%d CR(s) and %d managed runtime namespace(s) remained after waiting for finalizer cleanup", len(remaining), len(remainingNS)),
		RecordedAt:                 time.Now().UTC(),
		RemainingManagedNamespaces: remainingNS,
	}
	for _, item := range remaining {
		delTS := ""
		if ts := item.GetDeletionTimestamp(); ts != nil {
			delTS = ts.UTC().Format(time.RFC3339)
		}
		phase, _, _ := unstructured.NestedString(item.Object, "status", "phase")
		msg, _, _ := unstructured.NestedString(item.Object, "status", "message")
		diag.RemainingCRs = append(diag.RemainingCRs, state.RemainingCRInfo{
			Namespace:         item.GetNamespace(),
			Name:              item.GetName(),
			DeletionTimestamp: delTS,
			Finalizers:        item.GetFinalizers(),
			StatusPhase:       phase,
			StatusMessage:     msg,
		})
	}
	pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=" + config.OperatorDeploymentName,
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
