package guardrail

import (
	"path/filepath"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/rewrite"
)

func buildValidTestBundle(t *testing.T) *manifest.Bundle {
	t.Helper()
	sourceDir := filepath.Join("..", "..", "examples", "app-operator")
	target, err := config.LoadTargetConfig(sourceDir)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	tmp := t.TempDir()
	res, err := rewrite.Rewrite(t.Context(), rewrite.Options{
		SourceDir:         sourceDir,
		BaselineDir:       filepath.Join(tmp, "baseline"),
		OutputDir:         filepath.Join(tmp, "rewritten"),
		PreviewID:         "pr-a",
		Target:            target,
		ControllerGenPath: filepath.Join("..", "..", "bin", "controller-gen"),
	})
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-a"))
	if err != nil {
		t.Fatalf("GenerateWebhookTLS: %v", err)
	}
	bundle, err := manifest.BuildBundle(manifest.BuildOptions{
		PreviewID:        "pr-a",
		OutputDir:        res.OutputDir,
		Target:           target,
		Image:            "example.local/app-operator:pr-a",
		TLS:              tlsBundle,
		TenantNamespaces: []string{"team-alpha", "team-beta"},
	})
	if err != nil {
		t.Fatalf("BuildBundle: %v", err)
	}
	return bundle
}

func TestValidateBundleRejections(t *testing.T) {
	base := buildValidTestBundle(t)
	const (
		baseGroup   = "workloads.example.io"
		targetGroup = "pr-a.workloads.example.io"
		previewID   = "pr-a"
		plural      = "appworkloads"
	)

	if err := ValidateBundle(base, baseGroup, targetGroup, previewID, plural); err != nil {
		t.Fatalf("expected valid bundle to pass, got: %v", err)
	}

	t.Run("TenantNamespace outside prefix", func(t *testing.T) {
		b := *base
		ns := base.TenantNamespaces[0].DeepCopy()
		ns.Name = "team-rogue"
		b.TenantNamespaces = append(b.TenantNamespaces[:0:0], ns)
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "must start with prefix")
	})

	t.Run("TenantNamespace collides with system", func(t *testing.T) {
		b := *base
		ns := base.TenantNamespaces[0].DeepCopy()
		ns.Name = "as-pr-a-system"
		b.TenantNamespaces = append(b.TenantNamespaces[:0:0], ns)
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "must not collide with system namespace")
	})

	t.Run("CRD targets baseGroup", func(t *testing.T) {
		b := *base
		crd := base.CRD.DeepCopy()
		crd.Spec.Group = baseGroup
		b.CRD = crd
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "base group")
	})

	t.Run("CRD conversion webhook outside systemNS", func(t *testing.T) {
		b := *base
		crd := base.CRD.DeepCopy()
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					Service: &apiextensionsv1.ServiceReference{Namespace: "other-ns", Name: "conv"},
				},
			},
		}
		b.CRD = crd
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "conversion webhook namespace")
	})

	for _, badGroup := range []string{"apiextensions.k8s.io", "admissionregistration.k8s.io", "rbac.authorization.k8s.io", baseGroup, "*", "networking.k8s.io"} {
		t.Run("ClusterRole grants "+badGroup, func(t *testing.T) {
			b := *base
			cr := base.ClusterRole.DeepCopy()
			cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
				APIGroups: []string{badGroup},
				Resources: []string{"things"},
				Verbs:     []string{"get"},
			})
			b.ClusterRole = cr
			assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), badGroup)
		})
	}

	t.Run("ClusterRole grants secrets", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
			APIGroups: []string{""},
			Resources: []string{"secrets"},
			Verbs:     []string{"get"},
		})
		b.ClusterRole = cr
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "secrets")
	})

	t.Run("ClusterRole grants wildcard verb", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
			APIGroups: []string{""},
			Resources: []string{"configmaps"},
			Verbs:     []string{"*"},
		})
		b.ClusterRole = cr
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "wildcard verb")
	})

	t.Run("Webhook wildcard apiGroup", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].Rules[0].APIGroups = []string{"*"}
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "forbidden apiGroup")
	})

	t.Run("Webhook baseGroup", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].Rules[0].APIGroups = []string{baseGroup}
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), baseGroup)
	})

	t.Run("Webhook broad namespaceSelector", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].NamespaceSelector = nil
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "namespaceSelector is required")
	})

	t.Run("Webhook timeout too high", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		badTimeout := int32(30)
		vwc.Webhooks[0].TimeoutSeconds = &badTimeout
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "timeoutSeconds")
	})

	t.Run("Webhook failurePolicy Ignore", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		ignore := admissionregistrationv1.Ignore
		vwc.Webhooks[0].FailurePolicy = &ignore
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "failurePolicy")
	})

	t.Run("Webhook wrong service namespace", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ClientConfig.Service.Namespace = "app-system"
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "clientConfig.service.namespace")
	})

	t.Run("Webhook empty caBundle", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ClientConfig.CABundle = nil
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "caBundle")
	})

	t.Run("Webhook sideEffects Some", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		some := admissionregistrationv1.SideEffectClassSome
		vwc.Webhooks[0].SideEffects = &some
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, baseGroup, targetGroup, previewID, plural), "sideEffects")
	})
}

func assertViolation(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected guardrail violation containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("expected violation containing %q, got: %v", substr, err)
	}
}
