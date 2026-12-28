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
		Mode:             config.ModeGroup,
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
	opts := ValidateOptions{
		BaseGroup:   "workloads.example.io",
		TargetGroup: "pr-a.workloads.example.io",
		PreviewID:   "pr-a",
		Plurals:     []string{"appworkloads", "approutes"},
		Mode:        config.ModeGroup,
	}

	if err := ValidateBundle(base, opts); err != nil {
		t.Fatalf("expected valid bundle to pass, got: %v", err)
	}

	t.Run("TenantNamespace outside prefix", func(t *testing.T) {
		b := *base
		ns := base.TenantNamespaces[0].DeepCopy()
		ns.Name = "team-rogue"
		b.TenantNamespaces = append(b.TenantNamespaces[:0:0], ns)
		assertViolation(t, ValidateBundle(&b, opts), "must start with prefix")
	})

	t.Run("TenantNamespace collides with system", func(t *testing.T) {
		b := *base
		ns := base.TenantNamespaces[0].DeepCopy()
		ns.Name = "as-pr-a-system"
		b.TenantNamespaces = append(b.TenantNamespaces[:0:0], ns)
		assertViolation(t, ValidateBundle(&b, opts), "must not collide with system namespace")
	})

	t.Run("CRD targets baseGroup", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		crd.Spec.Group = opts.BaseGroup
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		assertViolation(t, ValidateBundle(&b, opts), "base group")
	})

	t.Run("CRD conversion webhook outside systemNS", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		p := "/convert"
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ConversionReviewVersions: []string{"v1"},
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					CABundle: []byte("dummy-ca"),
					Service:  &apiextensionsv1.ServiceReference{Namespace: "other-ns", Name: config.WebhookServiceName, Path: &p},
				},
			},
		}
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		assertViolation(t, ValidateBundle(&b, opts), "conversion webhook namespace")
	})

	t.Run("CRD conversion webhook external URL forbidden", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		url := "https://evil.example/convert"
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ConversionReviewVersions: []string{"v1"},
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					URL:      &url,
					CABundle: []byte("dummy-ca"),
				},
			},
		}
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		assertViolation(t, ValidateBundle(&b, opts), "external URL is forbidden")
	})

	t.Run("CRD conversion webhook missing caBundle", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		p := "/convert"
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ConversionReviewVersions: []string{"v1"},
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					Service: &apiextensionsv1.ServiceReference{Namespace: "as-pr-a-system", Name: config.WebhookServiceName, Path: &p},
				},
			},
		}
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		assertViolation(t, ValidateBundle(&b, opts), "caBundle must not be empty")
	})

	t.Run("CRD conversion webhook invalid service name, path, and review version", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		badPath := "convert"
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ConversionReviewVersions: []string{"v1beta1"},
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					CABundle: []byte("dummy-ca"),
					Service:  &apiextensionsv1.ServiceReference{Namespace: "as-pr-a-system", Name: "wrong-svc", Path: &badPath},
				},
			},
		}
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "service name")
		assertViolation(t, err, "path must start with")
		assertViolation(t, err, "conversionReviewVersions")
	})

	t.Run("CRD multiple storage versions forbidden", func(t *testing.T) {
		b := *base
		crd := base.CRDs[0].DeepCopy()
		v2 := crd.Spec.Versions[0]
		v2.Name = "v1beta1"
		v2.Storage = true
		crd.Spec.Versions = append(crd.Spec.Versions, v2)
		b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd}
		assertViolation(t, ValidateBundle(&b, opts), "exactly 1 storage version")
	})

	for _, badGroup := range []string{"apiextensions.k8s.io", "admissionregistration.k8s.io", "rbac.authorization.k8s.io", opts.BaseGroup, "*", "networking.k8s.io"} {
		t.Run("ClusterRole grants "+badGroup, func(t *testing.T) {
			b := *base
			cr := base.ClusterRole.DeepCopy()
			cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
				APIGroups: []string{badGroup},
				Resources: []string{"things"},
				Verbs:     []string{"get"},
			})
			b.ClusterRole = cr
			assertViolation(t, ValidateBundle(&b, opts), badGroup)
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
		assertViolation(t, ValidateBundle(&b, opts), "secrets")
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
		assertViolation(t, ValidateBundle(&b, opts), "wildcard verb")
	})

	t.Run("Webhook wildcard apiGroup", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].Rules[0].APIGroups = []string{"*"}
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "forbidden apiGroup")
	})

	t.Run("Webhook baseGroup", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].Rules[0].APIGroups = []string{opts.BaseGroup}
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), opts.BaseGroup)
	})

	t.Run("Webhook broad namespaceSelector", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].NamespaceSelector = nil
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "namespaceSelector is required")
	})

	t.Run("Webhook timeout too high", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		badTimeout := int32(30)
		vwc.Webhooks[0].TimeoutSeconds = &badTimeout
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "timeoutSeconds")
	})

	t.Run("Webhook failurePolicy Ignore", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		ignore := admissionregistrationv1.Ignore
		vwc.Webhooks[0].FailurePolicy = &ignore
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "failurePolicy")
	})

	t.Run("Webhook wrong service namespace", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ClientConfig.Service.Namespace = "app-system"
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "clientConfig.service.namespace")
	})

	t.Run("Webhook empty caBundle", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ClientConfig.CABundle = nil
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "caBundle")
	})

	t.Run("Webhook sideEffects Some", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		some := admissionregistrationv1.SideEffectClassSome
		vwc.Webhooks[0].SideEffects = &some
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "sideEffects")
	})

	t.Run("Shard mode rejects CRDs and missing objectSelector", func(t *testing.T) {
		sourceDir := filepath.Join("..", "..", "examples", "app-operator")
		target, err := config.LoadTargetConfig(sourceDir)
		if err != nil {
			t.Fatal(err)
		}
		tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-sh"))
		if err != nil {
			t.Fatal(err)
		}
		shardBundle, err := manifest.BuildBundle(manifest.BuildOptions{
			PreviewID: "pr-sh",
			Mode:      config.ModeShard,
			OutputDir: sourceDir,
			Target:    target,
			Image:     "example.local/app-operator:pr-sh",
			TLS:       tlsBundle,
		})
		if err != nil {
			t.Fatal(err)
		}
		shardOpts := ValidateOptions{
			BaseGroup:   opts.BaseGroup,
			TargetGroup: opts.BaseGroup,
			PreviewID:   "pr-sh",
			Plurals:     opts.Plurals,
			Mode:        config.ModeShard,
		}
		if err := ValidateBundle(shardBundle, shardOpts); err != nil {
			t.Fatalf("expected valid shard bundle to pass, got: %v", err)
		}

		bad := *shardBundle
		bad.CRDs = []*apiextensionsv1.CustomResourceDefinition{base.CRDs[0].DeepCopy()}
		vwc := shardBundle.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ObjectSelector = nil
		bad.ValidatingWebhook = vwc
		err = ValidateBundle(&bad, shardOpts)
		assertViolation(t, err, "must not include CRDs")
		assertViolation(t, err, "objectSelector is required in shard mode")
	})

	t.Run("ExtraAllowedResources permits declared resource but never overrides forbidden rules", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules, rbacv1.PolicyRule{
			APIGroups: []string{"networking.k8s.io"},
			Resources: []string{"ingresses"},
			Verbs:     []string{"get", "list"},
		})
		b.ClusterRole = cr

		extraOpts := opts
		extraOpts.ExtraAllowedResources = []config.AllowedResourceRule{
			{APIGroup: "networking.k8s.io", Resources: []string{"ingresses"}},
			{APIGroup: "apiextensions.k8s.io", Resources: []string{"customresourcedefinitions"}},
			{APIGroup: "", Resources: []string{"secrets"}},
		}
		if err := ValidateBundle(&b, extraOpts); err != nil {
			t.Fatalf("expected extraAllowedResources to allow networking.k8s.io/ingresses, got: %v", err)
		}

		// Attempting to sneak secrets or apiextensions.k8s.io through ExtraAllowedResources MUST still be denied.
		badSecrets := *base
		cr2 := base.ClusterRole.DeepCopy()
		cr2.Rules = append(cr2.Rules, rbacv1.PolicyRule{
			APIGroups: []string{""},
			Resources: []string{"secrets"},
			Verbs:     []string{"get"},
		})
		badSecrets.ClusterRole = cr2
		assertViolation(t, ValidateBundle(&badSecrets, extraOpts), "secrets")

		badCRD := *base
		cr3 := base.ClusterRole.DeepCopy()
		cr3.Rules = append(cr3.Rules, rbacv1.PolicyRule{
			APIGroups: []string{"apiextensions.k8s.io"},
			Resources: []string{"customresourcedefinitions"},
			Verbs:     []string{"get"},
		})
		badCRD.ClusterRole = cr3
		assertViolation(t, ValidateBundle(&badCRD, extraOpts), "apiextensions.k8s.io")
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
