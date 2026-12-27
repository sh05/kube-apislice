package guardrail

import (
	"fmt"
	"slices"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
)

var forbiddenRBACGroups = map[string]bool{
	"apiextensions.k8s.io":         true,
	"admissionregistration.k8s.io": true,
	"rbac.authorization.k8s.io":    true,
	"certificates.k8s.io":          true,
	"*":                            true,
}

// ValidationError collects all guardrail violations found in an apislice bundle.
type ValidationError struct {
	Violations []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("apislice bundle failed %d guardrail check(s):\n- %s",
		len(e.Violations), strings.Join(e.Violations, "\n- "))
}

// ValidateBundle enforces platform-managed cluster-scoped guardrails for multi-tenant apislice bundles:
// - System and tenant namespace naming + ApplySet ownership labels
// - CRD groupisolation + conversion webhook namespace confinement
// - ClusterRole strict allowlist (forbids CRD/webhook/RBAC/secrets/wildcards/baseGroup)
// - ValidatingWebhookConfiguration locked to targetGroup + slice preview-id label selector
func ValidateBundle(bundle *manifest.Bundle, baseGroup, targetGroup, previewID, plural string) error {
	var violations []string
	add := func(format string, args ...any) {
		violations = append(violations, fmt.Sprintf(format, args...))
	}

	if bundle == nil {
		return &ValidationError{Violations: []string{"bundle is nil"}}
	}
	if bundle.TargetGroup == baseGroup || bundle.TargetGroup != targetGroup {
		add("bundle target group %q must equal %q and never %q", bundle.TargetGroup, targetGroup, baseGroup)
	}
	if bundle.ApplySetID == "" {
		add("bundle ApplySetID must not be empty")
	}

	systemNS := config.SystemNamespace(previewID)
	prefix := config.NamespacePrefix(previewID)

	validateNamespaces(bundle, previewID, systemNS, prefix, add)
	validateCRD(bundle.CRD, baseGroup, targetGroup, systemNS, plural, add)
	validateRBAC(bundle.ClusterRole, bundle.ClusterRoleBinding, baseGroup, targetGroup, plural, systemNS, add)
	validateWebhook(bundle.ValidatingWebhook, baseGroup, targetGroup, previewID, systemNS, add)

	if len(violations) > 0 {
		return &ValidationError{Violations: violations}
	}
	return nil
}

func validateNamespaces(bundle *manifest.Bundle, previewID, systemNS, prefix string, add func(string, ...any)) {
	if bundle.SystemNamespace == nil {
		add("SystemNamespace is missing")
	} else {
		if bundle.SystemNamespace.Name != systemNS {
			add("SystemNamespace name %q must equal %q", bundle.SystemNamespace.Name, systemNS)
		}
		if bundle.SystemNamespace.Labels[config.LabelPreviewID] != previewID {
			add("SystemNamespace/%s missing label %s=%q", bundle.SystemNamespace.Name, config.LabelPreviewID, previewID)
		}
		if bundle.SystemNamespace.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("SystemNamespace/%s missing label %s=%q", bundle.SystemNamespace.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
	}
	if len(bundle.TenantNamespaces) == 0 {
		add("at least one TenantNamespace is required")
	}
	for _, ns := range bundle.TenantNamespaces {
		if !strings.HasPrefix(ns.Name, prefix) {
			add("TenantNamespace/%s must start with prefix %q", ns.Name, prefix)
		}
		if ns.Name == systemNS {
			add("TenantNamespace/%s must not collide with system namespace %q", ns.Name, systemNS)
		}
		if ns.Labels[config.LabelPreviewID] != previewID {
			add("TenantNamespace/%s missing label %s=%q", ns.Name, config.LabelPreviewID, previewID)
		}
		if ns.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			add("TenantNamespace/%s missing label %s=%q", ns.Name, applyset.LabelPartOf, bundle.ApplySetID)
		}
	}
}

func validateCRD(crd *apiextensionsv1.CustomResourceDefinition, baseGroup, targetGroup, systemNS, plural string, add func(string, ...any)) {
	if crd == nil {
		add("CRD is missing")
		return
	}
	if crd.Spec.Group == baseGroup {
		add("CRD spec.group must not be base group %q", baseGroup)
	}
	if crd.Spec.Group != targetGroup {
		add("CRD spec.group %q must equal %q", crd.Spec.Group, targetGroup)
	}
	expectedName := config.PreviewCRDName(plural, targetGroup)
	if crd.Name != expectedName {
		add("CRD metadata.name %q must equal %q", crd.Name, expectedName)
	}
	if crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
		wh := crd.Spec.Conversion.Webhook
		if wh == nil || wh.ClientConfig == nil || wh.ClientConfig.Service == nil {
			add("CRD conversion webhook must reference an in-cluster Service in namespace %q", systemNS)
		} else if wh.ClientConfig.Service.Namespace != systemNS {
			add("CRD conversion webhook namespace %q must equal system namespace %q", wh.ClientConfig.Service.Namespace, systemNS)
		}
	}
}

func validateRBAC(
	cr *rbacv1.ClusterRole,
	crb *rbacv1.ClusterRoleBinding,
	baseGroup, targetGroup, plural, systemNS string,
	add func(string, ...any),
) {
	allowedResources := map[string]map[string]bool{
		targetGroup: {
			plural:                 true,
			plural + "/status":     true,
			plural + "/finalizers": true,
		},
		"": {
			"namespaces":     true,
			"services":       true,
			"configmaps":     true,
			"resourcequotas": true,
			"events":         true,
		},
		"apps": {
			"deployments": true,
		},
	}

	if cr == nil {
		add("ClusterRole is missing")
	} else {
		owner := "ClusterRole/" + cr.Name
		for i, rule := range cr.Rules {
			if len(rule.APIGroups) == 0 {
				add("%s rules[%d]: apiGroups must not be empty", owner, i)
			}
			for _, g := range rule.APIGroups {
				if forbiddenRBACGroups[g] {
					add("%s rules[%d]: forbidden apiGroup %q", owner, i, g)
					continue
				}
				if g == baseGroup {
					add("%s rules[%d]: must not grant access to base apiGroup %q", owner, i, baseGroup)
					continue
				}
				allowedRes, ok := allowedResources[g]
				if !ok {
					add("%s rules[%d]: apiGroup %q is not in preview allowlist", owner, i, g)
					continue
				}
				for _, res := range rule.Resources {
					if res == "*" {
						add("%s rules[%d]: wildcard resource \"*\" is forbidden", owner, i)
					} else if res == "secrets" {
						add("%s rules[%d]: resource \"secrets\" is forbidden", owner, i)
					} else if !allowedRes[res] {
						add("%s rules[%d]: resource %q in apiGroup %q is not in preview allowlist", owner, i, res, g)
					}
				}
			}
			for _, verb := range rule.Verbs {
				if verb == "*" {
					add("%s rules[%d]: wildcard verb \"*\" is forbidden", owner, i)
				}
			}
		}
	}

	if crb == nil {
		add("ClusterRoleBinding is missing")
	} else {
		owner := "ClusterRoleBinding/" + crb.Name
		if len(crb.Subjects) == 0 {
			add("%s: must bind at least one ServiceAccount subject in %q", owner, systemNS)
		}
		for i, s := range crb.Subjects {
			if s.Kind != "ServiceAccount" || s.Namespace != systemNS {
				add("%s subjects[%d]: only ServiceAccount in namespace %q is allowed (got %s in %q)", owner, i, systemNS, s.Kind, s.Namespace)
			}
		}
	}
}

func validateWebhook(vwc *admissionregistrationv1.ValidatingWebhookConfiguration, baseGroup, targetGroup, previewID, systemNS string, add func(string, ...any)) {
	if vwc == nil {
		add("ValidatingWebhookConfiguration is missing")
		return
	}
	if len(vwc.Webhooks) == 0 {
		add("ValidatingWebhookConfiguration/%s must define at least one webhook", vwc.Name)
		return
	}
	for i, wh := range vwc.Webhooks {
		prefix := fmt.Sprintf("ValidatingWebhookConfiguration/%s webhooks[%d]", vwc.Name, i)
		if len(wh.Rules) == 0 {
			add("%s: rules must not be empty", prefix)
		}
		for j, rule := range wh.Rules {
			if len(rule.APIGroups) != 1 || rule.APIGroups[0] != targetGroup {
				add("%s rules[%d]: apiGroups must be strictly [%q], got %v", prefix, j, targetGroup, rule.APIGroups)
			}
			for _, g := range rule.APIGroups {
				if g == baseGroup || g == "*" {
					add("%s rules[%d]: forbidden apiGroup %q", prefix, j, g)
				}
			}
		}
		if wh.NamespaceSelector == nil {
			add("%s: namespaceSelector is required", prefix)
		} else if wh.NamespaceSelector.MatchLabels[config.LabelPreviewID] != previewID {
			add("%s: namespaceSelector must lock %s=%q", prefix, config.LabelPreviewID, previewID)
		}
		if wh.FailurePolicy == nil || *wh.FailurePolicy != admissionregistrationv1.Fail {
			add("%s: failurePolicy must be Fail", prefix)
		}
		if wh.TimeoutSeconds == nil || *wh.TimeoutSeconds < 1 || *wh.TimeoutSeconds > 10 {
			add("%s: timeoutSeconds must be set within [1, 10]", prefix)
		}
		if wh.SideEffects == nil || *wh.SideEffects != admissionregistrationv1.SideEffectClassNone {
			add("%s: sideEffects must be None", prefix)
		}
		if wh.MatchPolicy == nil || *wh.MatchPolicy != admissionregistrationv1.Exact {
			add("%s: matchPolicy must be Exact", prefix)
		}
		if !slices.Contains(wh.AdmissionReviewVersions, "v1") {
			add("%s: admissionReviewVersions must contain \"v1\"", prefix)
		}
		if wh.ClientConfig.Service == nil || wh.ClientConfig.Service.Namespace != systemNS {
			add("%s: clientConfig.service.namespace must equal %q", prefix, systemNS)
		}
		if len(wh.ClientConfig.CABundle) == 0 {
			add("%s: clientConfig.caBundle must not be empty", prefix)
		}
	}
}
