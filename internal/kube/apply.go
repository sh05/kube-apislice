package kube

import (
	"context"
	"fmt"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/state"
)

var certificateGVR = schema.GroupVersionResource{
	Group:    "cert-manager.io",
	Version:  "v1",
	Resource: "certificates",
}

// Apply creates or updates a slice bundle in strict dependency order, prunes removed
// KEP-3659 ApplySet members (such as removed tenant namespaces), and persists PreviewRecord.
func Apply(ctx context.Context, clients *Clients, bundle *manifest.Bundle, rec *state.PreviewRecord) error {
	if err := ensureNamespace(ctx, clients, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace},
	}); err != nil {
		return fmt.Errorf("ensure platform namespace %s: %w", config.PlatformNamespace, err)
	}

	var (
		prevMembers   []applyset.MemberRef
		mergedMembers []applyset.MemberRef
	)
	if rec != nil {
		if prev, err := state.Load(ctx, clients.Kube, rec.PreviewID); err == nil {
			prevMembers = prev.Members
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("load prior PreviewRecord: %w", err)
		}
		rec.Phase = state.PhaseApplying
		savedMembers := rec.Members
		mergedMembers = savedMembers
		if len(prevMembers) > 0 {
			mergedMembers = unionMembers(prevMembers, rec.Members)
		}
		rec.Members = mergedMembers
		if err := state.Save(ctx, clients.Kube, rec); err != nil {
			return fmt.Errorf("save initial PreviewRecord: %w", err)
		}
		rec.Members = savedMembers
	}

	fail := func(step string, err error) error {
		if rec != nil {
			rec.Phase = state.PhaseFailed
			if len(mergedMembers) > 0 {
				rec.Members = mergedMembers
			}
			_ = state.Save(ctx, clients.Kube, rec)
		}
		return fmt.Errorf("%s: %w", step, err)
	}

	if bundle.SystemNamespace != nil {
		if err := ensureNamespace(ctx, clients, bundle.SystemNamespace); err != nil {
			return fail("apply system namespace", err)
		}
	}
	for _, ns := range bundle.TenantNamespaces {
		if err := ensureNamespace(ctx, clients, ns); err != nil {
			return fail("apply tenant namespace "+ns.Name, err)
		}
	}
	if bundle.Secret != nil {
		if err := ensureSecret(ctx, clients, bundle.Secret); err != nil {
			return fail("apply TLS secret", err)
		}
	}
	if bundle.Certificate != nil {
		if err := ensureCertificate(ctx, clients, bundle.Certificate); err != nil {
			return fail("apply cert-manager Certificate", err)
		}
	}
	if bundle.ProxyTLSSecret != nil {
		if err := ensureSecret(ctx, clients, bundle.ProxyTLSSecret); err != nil {
			return fail("apply apiproxy TLS secret", err)
		}
	}
	if bundle.ProxyCAConfigMap != nil {
		if err := ensureConfigMap(ctx, clients, bundle.ProxyCAConfigMap); err != nil {
			return fail("apply apiproxy CA ConfigMap", err)
		}
	}
	for _, crd := range bundle.CRDs {
		if err := ensureCRD(ctx, clients, crd); err != nil {
			return fail("apply CRD "+crd.Name, err)
		}
	}
	if err := ensureServiceAccount(ctx, clients, bundle.ServiceAccount); err != nil {
		return fail("apply ServiceAccount", err)
	}
	if err := ensureClusterRole(ctx, clients, bundle.ClusterRole); err != nil {
		return fail("apply ClusterRole", err)
	}
	if err := ensureClusterRoleBinding(ctx, clients, bundle.ClusterRoleBinding); err != nil {
		return fail("apply ClusterRoleBinding", err)
	}
	if err := ensureDeployment(ctx, clients, bundle.Deployment); err != nil {
		return fail("apply Deployment", err)
	}
	if bundle.Service != nil {
		if err := ensureService(ctx, clients, bundle.Service); err != nil {
			return fail("apply Service", err)
		}
	}
	if bundle.NetworkPolicy != nil {
		if err := ensureNetworkPolicy(ctx, clients, bundle.NetworkPolicy); err != nil {
			return fail("apply NetworkPolicy", err)
		}
	}
	if bundle.ValidatingWebhook != nil {
		if err := ensureValidatingWebhook(ctx, clients, bundle.ValidatingWebhook); err != nil {
			return fail("apply ValidatingWebhookConfiguration", err)
		}
	}
	if bundle.MutatingWebhook != nil {
		if err := ensureMutatingWebhook(ctx, clients, bundle.MutatingWebhook); err != nil {
			return fail("apply MutatingWebhookConfiguration", err)
		}
	}

	if rec != nil && len(prevMembers) > 0 {
		removed := applyset.DiffRemoved(prevMembers, rec.Members)
		if err := pruneRemovedMembers(ctx, clients, rec, removed); err != nil {
			return fail("prune removed ApplySet members", err)
		}
	}

	if rec != nil {
		rec.Phase = state.PhaseApplied
		if err := state.Save(ctx, clients.Kube, rec); err != nil {
			return fmt.Errorf("save applied PreviewRecord: %w", err)
		}
	}
	return nil
}

func unionMembers(a, b []applyset.MemberRef) []applyset.MemberRef {
	seen := map[string]bool{}
	var out []applyset.MemberRef
	for _, m := range append(append([]applyset.MemberRef(nil), a...), b...) {
		if !seen[m.Key()] {
			seen[m.Key()] = true
			out = append(out, m)
		}
	}
	return out
}

func crListOptionsForRecord(rec *state.PreviewRecord) metav1.ListOptions {
	if rec.EffectiveMode() == config.ModeShard {
		return metav1.ListOptions{
			LabelSelector: config.LabelPreviewID + "=" + rec.PreviewID,
		}
	}
	return metav1.ListOptions{}
}

func pruneRemovedMembers(ctx context.Context, clients *Clients, rec *state.PreviewRecord, removed []applyset.MemberRef) error {
	listOpts := crListOptionsForRecord(rec)
	crds := rec.EffectiveCRDs()
	for _, m := range removed {
		switch m.Kind {
		case "Namespace":
			ns, err := clients.Kube.CoreV1().Namespaces().Get(ctx, m.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if err := verifyApplySetMembership("Namespace", m.Name, ns.Labels, rec.ApplySetID, rec.PreviewID); err != nil {
				return err
			}
			// Refuse to prune a tenant namespace if live preview CRs still exist inside it.
			for _, crd := range crds {
				gvr := schema.GroupVersionResource{
					Group:    crd.EffectiveTargetGroup(rec.TargetGroup),
					Version:  crd.StorageVersion,
					Resource: crd.Plural,
				}
				list, err := clients.Dynamic.Resource(gvr).Namespace(m.Name).List(ctx, listOpts)
				if err != nil && !apierrors.IsNotFound(err) {
					return fmt.Errorf("check CRs (%s) before pruning namespace %s: %w", crd.Plural, m.Name, err)
				}
				if list != nil && len(list.Items) > 0 {
					return fmt.Errorf("refusing to prune tenant namespace %s: %d live CR(s) of %s still exist", m.Name, len(list.Items), crd.Plural)
				}
			}
			if err := ignoreNotFound(clients.Kube.CoreV1().Namespaces().Delete(ctx, m.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
			if err := pollUntil(ctx, time.Now().Add(60*time.Second), 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
				_, err := clients.Kube.CoreV1().Namespaces().Get(ctx, m.Name, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					return true, "", nil
				}
				if err != nil {
					return false, "", err
				}
				return false, fmt.Sprintf("pruned Namespace %s still terminating", m.Name), nil
			}); err != nil {
				return err
			}
		default:
			objGVR := schema.GroupVersionResource{Group: m.Group, Version: m.Version, Resource: m.Resource}
			var res interface {
				Get(context.Context, string, metav1.GetOptions, ...string) (*unstructured.Unstructured, error)
				Delete(context.Context, string, metav1.DeleteOptions, ...string) error
			}
			if m.Namespace != "" {
				res = clients.Dynamic.Resource(objGVR).Namespace(m.Namespace)
			} else {
				res = clients.Dynamic.Resource(objGVR)
			}
			obj, err := res.Get(ctx, m.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if err := verifyApplySetMembership(m.Kind, m.Name, obj.GetLabels(), rec.ApplySetID, rec.PreviewID); err != nil {
				return err
			}
			if err := ignoreNotFound(res.Delete(ctx, m.Name, metav1.DeleteOptions{})); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyApplySetMembership(kind, name string, labels map[string]string, applySetID, previewID string) error {
	if got := labels[config.LabelPreviewID]; got != previewID {
		return fmt.Errorf("refusing to prune %s/%s: label %s=%q does not match preview %q", kind, name, config.LabelPreviewID, got, previewID)
	}
	if applySetID != "" {
		if got := labels[applyset.LabelPartOf]; got != applySetID {
			return fmt.Errorf("refusing to prune %s/%s: label %s=%q does not match applyset %q", kind, name, applyset.LabelPartOf, got, applySetID)
		}
	}
	return nil
}

// CheckReady performs a single non-blocking readiness check covering:
// 1. All CRDs Established
// 2. Operator Deployment full rollout
// 3. Webhook EndpointSlice has >= 1 ready endpoint
// 4. DryRun=All CR creation probes across all CRDs (and non-storage versions when conversion is enabled).
func CheckReady(ctx context.Context, clients *Clients, rec *state.PreviewRecord) (bool, string, error) {
	crds := rec.EffectiveCRDs()

	// 1. All CRDs Established.
	for _, crdRec := range crds {
		crdName := crdRec.Name
		if crdName == "" {
			crdName = config.PreviewCRDName(crdRec.Plural, crdRec.EffectiveTargetGroup(rec.TargetGroup))
		}
		crd, err := clients.APIExt.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crdName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, fmt.Sprintf("CRD %s not found yet", crdName), nil
			}
			return false, "", err
		}
		established := false
		for _, c := range crd.Status.Conditions {
			if c.Type == apiextensionsv1.Established && c.Status == apiextensionsv1.ConditionTrue {
				established = true
				break
			}
		}
		if !established {
			return false, fmt.Sprintf("CRD %s not yet Established", crdName), nil
		}
	}

	// 2. Deployment Available and full rollout complete.
	dep, err := clients.Kube.AppsV1().Deployments(rec.SystemNamespace).Get(ctx, rec.OwnedResources.Deployment, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, "Deployment not found yet", nil
		}
		return false, "", err
	}
	desired := int32(1)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	available := false
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionTrue {
			available = true
			break
		}
	}
	if !available ||
		dep.Status.ObservedGeneration < dep.Generation ||
		dep.Status.UpdatedReplicas != desired ||
		dep.Status.ReadyReplicas != desired ||
		dep.Status.Replicas != desired {
		return false, fmt.Sprintf("Deployment %s/%s ready=%d/%d updated=%d total=%d available=%v",
			rec.SystemNamespace, rec.OwnedResources.Deployment, dep.Status.ReadyReplicas, desired, dep.Status.UpdatedReplicas, dep.Status.Replicas, available), nil
	}

	// 3. Webhook EndpointSlice has >= 1 ready endpoint (when a webhook Service is present).
	if rec.OwnedResources.Service != "" {
		list, err := clients.Kube.DiscoveryV1().EndpointSlices(rec.SystemNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: discoveryv1.LabelServiceName + "=" + rec.OwnedResources.Service,
		})
		if err != nil {
			return false, "", err
		}
		hasReadyEP := false
		for _, slice := range list.Items {
			for _, ep := range slice.Endpoints {
				if ep.Conditions.Ready != nil && *ep.Conditions.Ready {
					hasReadyEP = true
					break
				}
			}
			if hasReadyEP {
				break
			}
		}
		if !hasReadyEP {
			return false, fmt.Sprintf("no ready EndpointSlice for Service %s/%s", rec.SystemNamespace, rec.OwnedResources.Service), nil
		}
	}

	// 4. DryRun=All probe CRs inside a real tenant namespace verify apiserver -> schema/webhook (and conversion) TLS routing.
	probeNS := rec.SystemNamespace
	if len(rec.TenantNamespaces) > 0 {
		probeNS = rec.TenantNamespaces[0]
	}
	for _, crdRec := range crds {
		versionsToProbe := []string{crdRec.StorageVersion}
		if crdRec.ConversionEnabled && len(crdRec.Versions) > 1 {
			versionsToProbe = crdRec.Versions
		}
		for _, ver := range versionsToProbe {
			spec := crdRec.ProbeSpecForVersion(ver)
			if len(spec) == 0 {
				continue
			}
			meta := map[string]any{
				"name":      "apislice-readiness-probe",
				"namespace": probeNS,
			}
			if rec.EffectiveMode() == config.ModeShard {
				meta["labels"] = map[string]any{
					config.LabelPreviewID: rec.PreviewID,
				}
			}
			crdTargetGroup := crdRec.EffectiveTargetGroup(rec.TargetGroup)
			probeObj := &unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": crdTargetGroup + "/" + ver,
					"kind":       crdRec.Kind,
					"metadata":   meta,
					"spec":       spec,
				},
			}
			gvr := schema.GroupVersionResource{
				Group:    crdTargetGroup,
				Version:  ver,
				Resource: crdRec.Plural,
			}
			if _, err := clients.Dynamic.Resource(gvr).Namespace(probeNS).Create(ctx, probeObj, metav1.CreateOptions{
				DryRun: []string{metav1.DryRunAll},
			}); err != nil {
				return false, fmt.Sprintf("dry-run probe for %s/%s in %s failed: %v", crdRec.Plural, ver, probeNS, err), nil
			}
		}
	}
	return true, "", nil
}

// Wait polls CheckReady until the slice is ready or timeout expires.
func Wait(ctx context.Context, clients *Clients, rec *state.PreviewRecord, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	if err := pollUntil(ctx, deadline, 1*time.Second, func(ctx context.Context) (bool, string, error) {
		return CheckReady(ctx, clients, rec)
	}); err != nil {
		return fmt.Errorf("wait slice ready: %w", err)
	}

	if rec.PreviewID != "main" {
		rec.Phase = state.PhaseReady
		if err := state.Save(ctx, clients.Kube, rec); err != nil {
			return fmt.Errorf("save ready PreviewRecord: %w", err)
		}
	}
	return nil
}

func pollUntil(ctx context.Context, deadline time.Time, interval time.Duration, fn func(context.Context) (bool, string, error)) error {
	var lastMsg string
	for {
		ok, msg, err := fn(ctx)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if msg != "" {
			lastMsg = msg
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out: %s", lastMsg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func ensureObject[T metav1.Object](
	ctx context.Context,
	name string,
	desired T,
	get func(context.Context, string, metav1.GetOptions) (T, error),
	create func(context.Context, T, metav1.CreateOptions) (T, error),
	update func(context.Context, T, metav1.UpdateOptions) (T, error),
	merge func(existing, desired T) T,
) error {
	existing, err := get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	updated := merge(existing, desired)
	updated.SetResourceVersion(existing.GetResourceVersion())
	_, err = update(ctx, updated, metav1.UpdateOptions{})
	return err
}

func preserveInjectedCA(existingCA map[string][]byte, name string, cur []byte) []byte {
	if len(cur) > 0 {
		return cur
	}
	if ca, ok := existingCA[name]; ok {
		return append([]byte(nil), ca...)
	}
	return cur
}

func ensureNamespace(ctx context.Context, c *Clients, desired *corev1.Namespace) error {
	existing, err := c.Kube.CoreV1().Namespaces().Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = c.Kube.CoreV1().Namespaces().Create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	// Refuse to adopt a pre-existing namespace carrying a different (or missing) preview-id label.
	if wantID := desired.Labels[config.LabelPreviewID]; wantID != "" {
		if gotID := existing.Labels[config.LabelPreviewID]; gotID != wantID {
			return fmt.Errorf("refusing to adopt existing Namespace %q: label %s=%q does not match expected %q", desired.Name, config.LabelPreviewID, gotID, wantID)
		}
	}
	updated := existing.DeepCopy()
	if updated.Labels == nil {
		updated.Labels = map[string]string{}
	}
	// Remove stale platform-managed PSA labels if disabled on desired.
	if desired.Labels[config.LabelPreviewID] != "" {
		for _, k := range []string{config.LabelPSAEnforce, config.LabelPSAEnforceVersion, config.LabelPSAWarn, config.LabelPSAAudit} {
			if _, keep := desired.Labels[k]; !keep {
				delete(updated.Labels, k)
			}
		}
	}
	for k, v := range desired.Labels {
		updated.Labels[k] = v
	}
	_, err = c.Kube.CoreV1().Namespaces().Update(ctx, updated, metav1.UpdateOptions{})
	return err
}

func ensureSecret(ctx context.Context, c *Clients, desired *corev1.Secret) error {
	api := c.Kube.CoreV1().Secrets(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(_, d *corev1.Secret) *corev1.Secret {
		return d.DeepCopy()
	})
}

func ensureConfigMap(ctx context.Context, c *Clients, desired *corev1.ConfigMap) error {
	api := c.Kube.CoreV1().ConfigMaps(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(_, d *corev1.ConfigMap) *corev1.ConfigMap {
		return d.DeepCopy()
	})
}

func ensureCertificate(ctx context.Context, c *Clients, desired *unstructured.Unstructured) error {
	res := c.Dynamic.Resource(certificateGVR).Namespace(desired.GetNamespace())
	return ensureObject(
		ctx,
		desired.GetName(),
		desired.DeepCopy(),
		func(ctx context.Context, name string, opts metav1.GetOptions) (*unstructured.Unstructured, error) {
			return res.Get(ctx, name, opts)
		},
		func(ctx context.Context, obj *unstructured.Unstructured, opts metav1.CreateOptions) (*unstructured.Unstructured, error) {
			return res.Create(ctx, obj, opts)
		},
		func(ctx context.Context, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error) {
			return res.Update(ctx, obj, opts)
		},
		func(existing, d *unstructured.Unstructured) *unstructured.Unstructured {
			updated := d.DeepCopy()
			if status, found := existing.Object["status"]; found {
				updated.Object["status"] = status
			}
			return updated
		},
	)
}

func ensureCRD(ctx context.Context, c *Clients, desired *apiextensionsv1.CustomResourceDefinition) error {
	api := c.APIExt.ApiextensionsV1().CustomResourceDefinitions()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *apiextensionsv1.CustomResourceDefinition) *apiextensionsv1.CustomResourceDefinition {
			updated := d.DeepCopy()
			updated.Status = existing.Status
			if updated.Annotations[config.AnnotationCertManagerInjectCA] != "" &&
				updated.Spec.Conversion != nil && updated.Spec.Conversion.Webhook != nil && updated.Spec.Conversion.Webhook.ClientConfig != nil &&
				len(updated.Spec.Conversion.Webhook.ClientConfig.CABundle) == 0 &&
				existing.Spec.Conversion != nil && existing.Spec.Conversion.Webhook != nil && existing.Spec.Conversion.Webhook.ClientConfig != nil &&
				len(existing.Spec.Conversion.Webhook.ClientConfig.CABundle) > 0 {
				updated.Spec.Conversion.Webhook.ClientConfig.CABundle = append([]byte(nil), existing.Spec.Conversion.Webhook.ClientConfig.CABundle...)
			}
			return updated
		})
	})
}

func ensureServiceAccount(ctx context.Context, c *Clients, desired *corev1.ServiceAccount) error {
	api := c.Kube.CoreV1().ServiceAccounts(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *corev1.ServiceAccount) *corev1.ServiceAccount {
		updated := d.DeepCopy()
		updated.Secrets = existing.Secrets
		return updated
	})
}

func ensureClusterRole(ctx context.Context, c *Clients, desired *rbacv1.ClusterRole) error {
	api := c.Kube.RbacV1().ClusterRoles()
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(_, d *rbacv1.ClusterRole) *rbacv1.ClusterRole {
		return d.DeepCopy()
	})
}

func ensureClusterRoleBinding(ctx context.Context, c *Clients, desired *rbacv1.ClusterRoleBinding) error {
	api := c.Kube.RbacV1().ClusterRoleBindings()
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(_, d *rbacv1.ClusterRoleBinding) *rbacv1.ClusterRoleBinding {
		return d.DeepCopy()
	})
}

func ensureDeployment(ctx context.Context, c *Clients, desired *appsv1.Deployment) error {
	api := c.Kube.AppsV1().Deployments(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *appsv1.Deployment) *appsv1.Deployment {
		updated := d.DeepCopy()
		updated.Status = existing.Status
		return updated
	})
}

func ensureService(ctx context.Context, c *Clients, desired *corev1.Service) error {
	api := c.Kube.CoreV1().Services(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *corev1.Service) *corev1.Service {
		updated := d.DeepCopy()
		updated.Spec.ClusterIP = existing.Spec.ClusterIP
		updated.Spec.ClusterIPs = existing.Spec.ClusterIPs
		return updated
	})
}

func ensureNetworkPolicy(ctx context.Context, c *Clients, desired *networkingv1.NetworkPolicy) error {
	api := c.Kube.NetworkingV1().NetworkPolicies(desired.Namespace)
	return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(_, d *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicy {
		return d.DeepCopy()
	})
}

func ensureValidatingWebhook(ctx context.Context, c *Clients, desired *admissionregistrationv1.ValidatingWebhookConfiguration) error {
	api := c.Kube.AdmissionregistrationV1().ValidatingWebhookConfigurations()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *admissionregistrationv1.ValidatingWebhookConfiguration) *admissionregistrationv1.ValidatingWebhookConfiguration {
			updated := d.DeepCopy()
			if updated.Annotations[config.AnnotationCertManagerInjectCA] != "" {
				existingCA := map[string][]byte{}
				for _, wh := range existing.Webhooks {
					if len(wh.ClientConfig.CABundle) > 0 {
						existingCA[wh.Name] = wh.ClientConfig.CABundle
					}
				}
				for i := range updated.Webhooks {
					updated.Webhooks[i].ClientConfig.CABundle = preserveInjectedCA(existingCA, updated.Webhooks[i].Name, updated.Webhooks[i].ClientConfig.CABundle)
				}
			}
			return updated
		})
	})
}

func ensureMutatingWebhook(ctx context.Context, c *Clients, desired *admissionregistrationv1.MutatingWebhookConfiguration) error {
	api := c.Kube.AdmissionregistrationV1().MutatingWebhookConfigurations()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return ensureObject(ctx, desired.Name, desired, api.Get, api.Create, api.Update, func(existing, d *admissionregistrationv1.MutatingWebhookConfiguration) *admissionregistrationv1.MutatingWebhookConfiguration {
			updated := d.DeepCopy()
			if updated.Annotations[config.AnnotationCertManagerInjectCA] != "" {
				existingCA := map[string][]byte{}
				for _, wh := range existing.Webhooks {
					if len(wh.ClientConfig.CABundle) > 0 {
						existingCA[wh.Name] = wh.ClientConfig.CABundle
					}
				}
				for i := range updated.Webhooks {
					updated.Webhooks[i].ClientConfig.CABundle = preserveInjectedCA(existingCA, updated.Webhooks[i].Name, updated.Webhooks[i].ClientConfig.CABundle)
				}
			}
			return updated
		})
	})
}
