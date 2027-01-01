package guardrail

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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

	t.Run("Webhook external URL forbidden", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		extURL := "https://evil.example/validate"
		vwc.Webhooks[0].ClientConfig.URL = &extURL
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "clientConfig.url is forbidden")
	})

	t.Run("Webhook wrong service name", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Webhooks[0].ClientConfig.Service.Name = "evil-svc"
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), "clientConfig.service.name")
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

func TestValidateBundleCertManagerMode(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	srcCopy := filepath.Join(tmp, "pr-cm-src")
	if out, err := exec.Command("cp", "-R", filepath.Join(repoRoot, "examples", "app-operator"), srcCopy).CombinedOutput(); err != nil {
		t.Fatalf("cp -R: %v\n%s", err, string(out))
	}
	applyCmd := exec.Command("git", "apply", filepath.Join(repoRoot, "e2e", "fixtures", "pr-conv.patch"))
	applyCmd.Dir = srcCopy
	if out, err := applyCmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply pr-conv.patch: %v\n%s", err, string(out))
	}
	target, err := config.LoadTargetConfig(srcCopy)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	res, err := rewrite.Rewrite(t.Context(), rewrite.Options{
		SourceDir:         srcCopy,
		BaselineDir:       filepath.Join(tmp, "baseline"),
		OutputDir:         filepath.Join(tmp, "rewritten"),
		PreviewID:         "pr-cm",
		Target:            target,
		ControllerGenPath: filepath.Join(repoRoot, "bin", "controller-gen"),
	})
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	issuer := &config.CertIssuerRef{Name: "staging-ca", Kind: "ClusterIssuer", Group: "cert-manager.io"}
	base, err := manifest.BuildBundle(manifest.BuildOptions{
		PreviewID:        "pr-cm",
		Mode:             config.ModeGroup,
		OutputDir:        res.OutputDir,
		Target:           target,
		Image:            "example.local/app-operator:pr-cm",
		CertIssuer:       issuer,
		TenantNamespaces: []string{"team-alpha"},
	})
	if err != nil {
		t.Fatalf("BuildBundle: %v", err)
	}
	opts := ValidateOptions{
		BaseGroup:          "workloads.example.io",
		TargetGroup:        "pr-cm.workloads.example.io",
		PreviewID:          "pr-cm",
		Plurals:            []string{"appworkloads", "approutes"},
		Mode:               config.ModeGroup,
		CertManagerEnabled: true,
	}
	if err := ValidateBundle(base, opts); err != nil {
		t.Fatalf("expected valid cert-manager bundle to pass, got: %v", err)
	}

	t.Run("missing Certificate rejected", func(t *testing.T) {
		b := *base
		b.Certificate = nil
		assertViolation(t, ValidateBundle(&b, opts), "Certificate is missing")
	})

	t.Run("static Secret present rejected", func(t *testing.T) {
		b := *base
		b.Secret = &corev1.Secret{}
		assertViolation(t, ValidateBundle(&b, opts), "must not include static TLS Secret")
	})

	t.Run("wildcard DNS name rejected", func(t *testing.T) {
		b := *base
		cert := base.Certificate.DeepCopy()
		_ = unstructured.SetNestedStringSlice(cert.Object, []string{"*.svc", "app-operator-webhook.as-pr-cm-system.svc.cluster.local"}, "spec", "dnsNames")
		b.Certificate = cert
		assertViolation(t, ValidateBundle(&b, opts), "dnsNames")
	})

	t.Run("foreign namespace DNS name rejected", func(t *testing.T) {
		b := *base
		cert := base.Certificate.DeepCopy()
		_ = unstructured.SetNestedStringSlice(cert.Object, []string{"app-operator-webhook.app-system.svc", "app-operator-webhook.app-system.svc.cluster.local"}, "spec", "dnsNames")
		b.Certificate = cert
		assertViolation(t, ValidateBundle(&b, opts), "dnsNames")
	})

	t.Run("invalid issuerRef kind rejected", func(t *testing.T) {
		b := *base
		cert := base.Certificate.DeepCopy()
		_ = unstructured.SetNestedField(cert.Object, "Vault", "spec", "issuerRef", "kind")
		b.Certificate = cert
		assertViolation(t, ValidateBundle(&b, opts), "issuerRef.kind")
	})

	t.Run("mismatched webhook inject-ca-from rejected", func(t *testing.T) {
		b := *base
		vwc := base.ValidatingWebhook.DeepCopy()
		vwc.Annotations[config.AnnotationCertManagerInjectCA] = "other-ns/other-cert"
		b.ValidatingWebhook = vwc
		assertViolation(t, ValidateBundle(&b, opts), config.AnnotationCertManagerInjectCA)
	})

	t.Run("missing conversion CRD inject-ca-from rejected", func(t *testing.T) {
		b := *base
		crds := make([]*apiextensionsv1.CustomResourceDefinition, len(base.CRDs))
		for i, c := range base.CRDs {
			cp := c.DeepCopy()
			delete(cp.Annotations, config.AnnotationCertManagerInjectCA)
			crds[i] = cp
		}
		b.CRDs = crds
		assertViolation(t, ValidateBundle(&b, opts), config.AnnotationCertManagerInjectCA)
	})
}

func TestValidateBundleWorkloadRejections(t *testing.T) {
	base := buildValidTestBundle(t)
	opts := ValidateOptions{
		BaseGroup:   "workloads.example.io",
		TargetGroup: "pr-a.workloads.example.io",
		PreviewID:   "pr-a",
		Plurals:     []string{"appworkloads", "approutes"},
		Mode:        config.ModeGroup,
	}

	t.Run("ServiceAccount wrong namespace and name", func(t *testing.T) {
		b := *base
		sa := base.ServiceAccount.DeepCopy()
		sa.Namespace = "other-ns"
		sa.Name = "wrong-sa"
		b.ServiceAccount = sa
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "ServiceAccount/wrong-sa namespace")
		assertViolation(t, err, "ServiceAccount name")
	})

	t.Run("Service wrong name and missing label", func(t *testing.T) {
		b := *base
		svc := base.Service.DeepCopy()
		svc.Name = "wrong-svc"
		delete(svc.Labels, config.LabelPreviewID)
		b.Service = svc
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "Service name")
		assertViolation(t, err, "missing label")
	})

	t.Run("Deployment hostNetwork, hostPID, hostIPC, shareProcessNamespace", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		share := true
		dep.Spec.Template.Spec.HostNetwork = true
		dep.Spec.Template.Spec.HostPID = true
		dep.Spec.Template.Spec.HostIPC = true
		dep.Spec.Template.Spec.ShareProcessNamespace = &share
		b.Deployment = dep
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "hostNetwork")
		assertViolation(t, err, "hostPID")
		assertViolation(t, err, "hostIPC")
		assertViolation(t, err, "shareProcessNamespace")
	})

	t.Run("Deployment initContainers and extra sidecar rejected", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		dep.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "busybox"}}
		dep.Spec.Template.Spec.Containers = append(dep.Spec.Template.Spec.Containers, corev1.Container{Name: "sidecar", Image: "busybox"})
		b.Deployment = dep
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "initContainers")
		assertViolation(t, err, "exactly 1 container")
	})

	t.Run("Deployment hostPath and arbitrary Secret volume rejected", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		dep.Spec.Template.Spec.Volumes = append(dep.Spec.Template.Spec.Volumes,
			corev1.Volume{Name: "hp", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/var/run/docker.sock"}}},
			corev1.Volume{Name: "arb-sec", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "cluster-admin-token"}}},
		)
		b.Deployment = dep
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "hostPath")
		assertViolation(t, err, "cluster-admin-token")
	})

	t.Run("Deployment privileged and missing capabilities.drop ALL rejected", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		priv := true
		dep.Spec.Template.Spec.Containers[0].SecurityContext.Privileged = &priv
		dep.Spec.Template.Spec.Containers[0].SecurityContext.Capabilities = &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN"}}
		b.Deployment = dep
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "privileged=true")
		assertViolation(t, err, "capabilities.drop")
		assertViolation(t, err, "capabilities.add")
	})

	t.Run("Deployment wrong serviceAccountName and namespace rejected", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		dep.Namespace = "app-system"
		dep.Spec.Template.Spec.ServiceAccountName = "default"
		b.Deployment = dep
		err := ValidateBundle(&b, opts)
		assertViolation(t, err, "namespace")
		assertViolation(t, err, "serviceAccountName")
	})

	t.Run("ClusterRole dangerous subresources, apiregistration, and ClusterRoleBinding roleRef rejected", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules,
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods/exec", "serviceaccounts/token"}, Verbs: []string{"create"}},
			rbacv1.PolicyRule{APIGroups: []string{"apiregistration.k8s.io"}, Resources: []string{"apiservices"}, Verbs: []string{"create"}},
		)
		crb := base.ClusterRoleBinding.DeepCopy()
		crb.RoleRef.Name = "cluster-admin"
		b.ClusterRole = cr
		b.ClusterRoleBinding = crb
		extraOpts := opts
		extraOpts.ExtraAllowedResources = []config.AllowedResourceRule{
			{APIGroup: "", Resources: []string{"pods/exec", "serviceaccounts/token"}},
			{APIGroup: "apiregistration.k8s.io", Resources: []string{"apiservices"}},
		}
		err := ValidateBundle(&b, extraOpts)
		assertViolation(t, err, "pods/exec")
		assertViolation(t, err, "serviceaccounts/token")
		assertViolation(t, err, "apiregistration.k8s.io")
		assertViolation(t, err, "roleRef must bind")
	})

	t.Run("Deployment Projected Secret volume rejected", func(t *testing.T) {
		b := *base
		dep := base.Deployment.DeepCopy()
		dep.Spec.Template.Spec.Volumes = append(dep.Spec.Template.Spec.Volumes, corev1.Volume{
			Name: "proj-sec",
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "other-secret"}}},
					},
				},
			},
		})
		b.Deployment = dep
		assertViolation(t, ValidateBundle(&b, opts), "secret projection in projected volume is forbidden")
	})

	t.Run("Certificate namespaced Issuer rejected", func(t *testing.T) {
		b := *base
		b.Secret = nil
		b.Certificate = &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "cert-manager.io/v1",
				"kind":       "Certificate",
				"metadata": map[string]any{
					"name":      config.WebhookTLSSecretName,
					"namespace": config.SystemNamespace("pr-a"),
					"labels": map[string]any{
						config.LabelPreviewID: "pr-a",
						"applyset.kubernetes.io/part-of": base.ApplySetID,
					},
				},
				"spec": map[string]any{
					"secretName": config.WebhookTLSSecretName,
					"dnsNames": []any{
						config.WebhookServiceName + "." + config.SystemNamespace("pr-a") + ".svc",
						config.WebhookServiceName + "." + config.SystemNamespace("pr-a") + ".svc.cluster.local",
					},
					"issuerRef": map[string]any{"name": "ns-ca", "kind": "Issuer"},
				},
			},
		}
		cmOpts := opts
		cmOpts.CertManagerEnabled = true
		assertViolation(t, ValidateBundle(&b, cmOpts), "must be ClusterIssuer")
	})

	t.Run("PSA restricted and NetworkPolicy enforcement", func(t *testing.T) {
		sourceDir := filepath.Join("..", "..", "examples", "app-operator")
		target, err := config.LoadTargetConfig(sourceDir)
		if err != nil {
			t.Fatal(err)
		}
		tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-np"))
		if err != nil {
			t.Fatal(err)
		}
		npBundle, err := manifest.BuildBundle(manifest.BuildOptions{
			PreviewID:            "pr-np",
			Mode:                 config.ModeShard,
			OutputDir:            sourceDir,
			Target:               target,
			Image:                "example.local/app-operator:pr-np",
			TLS:                  tlsBundle,
			EnforcePSARestricted: true,
			NetworkPolicyEnabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		npOpts := ValidateOptions{
			BaseGroup:            opts.BaseGroup,
			TargetGroup:          opts.BaseGroup,
			PreviewID:            "pr-np",
			Plurals:              opts.Plurals,
			Mode:                 config.ModeShard,
			EnforcePSARestricted: true,
			NetworkPolicyEnabled: true,
		}
		if err := ValidateBundle(npBundle, npOpts); err != nil {
			t.Fatalf("expected valid PSA+NetworkPolicy bundle to pass, got: %v", err)
		}

		bad := *npBundle
		sysNS := npBundle.SystemNamespace.DeepCopy()
		delete(sysNS.Labels, config.LabelPSAEnforce)
		bad.SystemNamespace = sysNS
		np := npBundle.NetworkPolicy.DeepCopy()
		np.Namespace = "other-ns"
		np.Spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
		bad.NetworkPolicy = np
		vErr := ValidateBundle(&bad, npOpts)
		assertViolation(t, vErr, config.LabelPSAEnforce)
		assertViolation(t, vErr, "NetworkPolicy/")
		assertViolation(t, vErr, "both Ingress and Egress")
	})

	t.Run("Webhookless bundle passes ValidateBundle in self-signed and cert-manager modes", func(t *testing.T) {
		b := *base
		b.ValidatingWebhook = nil
		b.MutatingWebhook = nil
		b.Service = nil
		b.Secret = nil
		b.Certificate = nil
		crds := make([]*apiextensionsv1.CustomResourceDefinition, len(base.CRDs))
		for i, c := range base.CRDs {
			cp := c.DeepCopy()
			cp.Spec.Conversion = nil
			crds[i] = cp
		}
		b.CRDs = crds
		if err := ValidateBundle(&b, opts); err != nil {
			t.Fatalf("expected webhookless bundle to pass ValidateBundle, got: %v", err)
		}
		cmOpts := opts
		cmOpts.CertManagerEnabled = true
		if err := ValidateBundle(&b, cmOpts); err != nil {
			t.Fatalf("expected webhookless bundle to pass ValidateBundle with CertManagerEnabled=true, got: %v", err)
		}
	})

	t.Run("APIProxy sidecar allowed only when enabled and hardened", func(t *testing.T) {
		sourceDir := filepath.Join("..", "..", "examples", "app-operator")
		target, err := config.LoadTargetConfig(sourceDir)
		if err != nil {
			t.Fatal(err)
		}
		tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-apx"))
		if err != nil {
			t.Fatal(err)
		}
		proxyTLS, err := certs.GenerateLocalhostTLSWithTTL(config.SystemNamespace("pr-apx"), 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		apxBundle, err := manifest.BuildBundle(manifest.BuildOptions{
			PreviewID:       "pr-apx",
			Mode:            config.ModeShard,
			OutputDir:       sourceDir,
			Target:          target,
			Image:           "example.local/app-operator:pr-apx",
			TLS:             tlsBundle,
			ProxyTLS:        proxyTLS,
			APIProxyEnabled: true,
			APIProxyImage:   "example.local/apislice:e2e",
		})
		if err != nil {
			t.Fatal(err)
		}
		apxOpts := ValidateOptions{
			BaseGroup:       opts.BaseGroup,
			TargetGroup:     opts.BaseGroup,
			PreviewID:       "pr-apx",
			Plurals:         opts.Plurals,
			Mode:            config.ModeShard,
			APIProxyEnabled: true,
		}
		if err := ValidateBundle(apxBundle, apxOpts); err != nil {
			t.Fatalf("expected hardened apiproxy bundle to pass, got: %v", err)
		}
		// Must fail when APIProxyEnabled=false.
		disabledOpts := apxOpts
		disabledOpts.APIProxyEnabled = false
		assertViolation(t, ValidateBundle(apxBundle, disabledOpts), "initContainers")
		// Must fail if sidecar is renamed or drops privileged hardening.
		bad := *apxBundle
		dep := apxBundle.Deployment.DeepCopy()
		dep.Spec.Template.Spec.InitContainers[0].Name = "evil-sidecar"
		priv := true
		dep.Spec.Template.Spec.InitContainers[0].SecurityContext.Privileged = &priv
		bad.Deployment = dep
		vErr := ValidateBundle(&bad, apxOpts)
		assertViolation(t, vErr, "initContainers[0] name")
		assertViolation(t, vErr, "privileged=true")

		// Must reject command override, non-loopback --listen, secretKeyRef/envFrom, hostPort, nodeName, priorityClassName, and CSI volumes.
		bad2 := *apxBundle
		dep2 := apxBundle.Deployment.DeepCopy()
		dep2.Spec.Template.Spec.NodeName = "node-1"
		dep2.Spec.Template.Spec.PriorityClassName = "system-cluster-critical"
		dep2.Spec.Template.Spec.InitContainers[0].Command = []string{"/bin/sh", "-c", "id"}
		dep2.Spec.Template.Spec.InitContainers[0].Args = []string{"apiproxy", "--listen=0.0.0.0:16443", "--mode=shard"}
		dep2.Spec.Template.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{
			{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "db-secret"}}},
		}
		dep2.Spec.Template.Spec.Containers[0].Env = append(dep2.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{
			Name: "TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db-secret"}, Key: "tok"},
			},
		})
		dep2.Spec.Template.Spec.Containers[0].Ports = append(dep2.Spec.Template.Spec.Containers[0].Ports, corev1.ContainerPort{ContainerPort: 9999, HostPort: 9999})
		dep2.Spec.Template.Spec.Volumes = append(dep2.Spec.Template.Spec.Volumes, corev1.Volume{
			Name:         "csi-vol",
			VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "evil.csi"}},
		})
		bad2.Deployment = dep2
		vErr2 := ValidateBundle(&bad2, apxOpts)
		for _, want := range []string{"command override", "127.0.0.1", "nodeName", "priorityClassName", "envFrom", "secretKeyRef", "hostPort", "unsupported volume source"} {
			assertViolation(t, vErr2, want)
		}
	})
}

func TestValidateBundleMultiGroup(t *testing.T) {
	base := buildValidTestBundle(t)
	gm := config.NewGroupMap("pr-a", config.ModeGroup, []string{"workloads.example.io", "net.example.io"})
	expectedCRDs := []ExpectedCRD{
		{BaseGroup: "workloads.example.io", TargetGroup: "pr-a.workloads.example.io", Plural: "appworkloads"},
		{BaseGroup: "net.example.io", TargetGroup: "pr-a.net.example.io", Plural: "approutes"},
	}
	opts := ValidateOptions{
		BaseGroup:    "workloads.example.io",
		TargetGroup:  "pr-a.workloads.example.io",
		GroupMap:     gm,
		PreviewID:    "pr-a",
		ExpectedCRDs: expectedCRDs,
		Mode:         config.ModeGroup,
	}

	b := *base
	crd1 := base.CRDs[0].DeepCopy()
	crd1.Spec.Group = "pr-a.workloads.example.io"
	crd1.Spec.Names.Plural = "appworkloads"
	crd1.Name = "appworkloads.pr-a.workloads.example.io"
	crd2 := base.CRDs[0].DeepCopy()
	crd2.Spec.Group = "pr-a.net.example.io"
	crd2.Spec.Names.Plural = "approutes"
	crd2.Name = "approutes.pr-a.net.example.io"
	b.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd1, crd2}

	cr := base.ClusterRole.DeepCopy()
	cr.Rules = []rbacv1.PolicyRule{
		{APIGroups: []string{"pr-a.workloads.example.io"}, Resources: []string{"appworkloads", "appworkloads/status"}, Verbs: []string{"get", "list", "update"}},
		{APIGroups: []string{"pr-a.net.example.io"}, Resources: []string{"approutes", "approutes/status"}, Verbs: []string{"get", "list", "update"}},
	}
	b.ClusterRole = cr

	vwc := base.ValidatingWebhook.DeepCopy()
	vwc.Webhooks[0].Rules[0].APIGroups = []string{"pr-a.workloads.example.io"}
	if len(vwc.Webhooks) > 1 {
		vwc.Webhooks[1].Rules[0].APIGroups = []string{"pr-a.net.example.io"}
	}
	b.ValidatingWebhook = vwc

	if err := ValidateBundle(&b, opts); err != nil {
		t.Fatalf("expected valid multi-group bundle to pass, got: %v", err)
	}

	// Secondary baseGroup must be rejected in CRD, RBAC, and Webhook.
	badCRD := crd2.DeepCopy()
	badCRD.Spec.Group = "net.example.io"
	badCRD.Name = "approutes.net.example.io"
	badB := b
	badB.CRDs = []*apiextensionsv1.CustomResourceDefinition{crd1, badCRD}
	badCR := cr.DeepCopy()
	badCR.Rules = append(badCR.Rules, rbacv1.PolicyRule{APIGroups: []string{"net.example.io"}, Resources: []string{"approutes"}, Verbs: []string{"get"}})
	badB.ClusterRole = badCR
	badVWC := vwc.DeepCopy()
	badVWC.Webhooks[0].Rules[0].APIGroups = []string{"net.example.io"}
	badB.ValidatingWebhook = badVWC

	vErr := ValidateBundle(&badB, opts)
	assertViolation(t, vErr, "must not be base group \"net.example.io\"")
	assertViolation(t, vErr, "must not grant access to base apiGroup \"net.example.io\"")
	assertViolation(t, vErr, "forbidden apiGroup \"net.example.io\"")
}

func TestValidateBundleReadOnlyRBACAllowlist(t *testing.T) {
	base := buildValidTestBundle(t)
	opts := ValidateOptions{
		BaseGroup:   "workloads.example.io",
		TargetGroup: "pr-a.workloads.example.io",
		PreviewID:   "pr-a",
		Plurals:     []string{"appworkloads", "approutes"},
		Mode:        config.ModeGroup,
	}

	t.Run("read-only eligible cluster groups and core resources allowed only with read-only verbs", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules,
			rbacv1.PolicyRule{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"storageclasses"}, Verbs: []string{"get", "list", "watch"}},
			rbacv1.PolicyRule{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "list"}},
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes", "persistentvolumes"}, Verbs: []string{"get", "list", "watch"}},
			rbacv1.PolicyRule{APIGroups: []string{"batch"}, Resources: []string{"jobs"}, Verbs: []string{"get", "list", "watch"}},
		)
		b.ClusterRole = cr
		roOpts := opts
		roOpts.ExtraAllowedResources = []config.AllowedResourceRule{
			{APIGroup: "storage.k8s.io", Resources: []string{"storageclasses"}, ReadOnly: true},
			{APIGroup: "apiextensions.k8s.io", Resources: []string{"customresourcedefinitions"}, ReadOnly: true},
			{APIGroup: "", Resources: []string{"nodes", "persistentvolumes"}, ReadOnly: true},
			{APIGroup: "batch", Resources: []string{"jobs"}, ReadOnly: true},
		}
		if err := ValidateBundle(&b, roOpts); err != nil {
			t.Fatalf("expected valid read-only extra RBAC bundle to pass, got: %v", err)
		}

		// Write verbs must be rejected for read-only-eligible groups/resources and ReadOnly: true regular resources.
		for _, tc := range []struct {
			name string
			rule rbacv1.PolicyRule
			want string
		}{
			{"storageclasses create", rbacv1.PolicyRule{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"storageclasses"}, Verbs: []string{"create"}}, "read-only verbs"},
			{"crds patch", rbacv1.PolicyRule{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"patch"}}, "read-only verbs"},
			{"nodes delete", rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"delete"}}, "read-only verbs"},
			{"persistentvolumes wildcard verb", rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"persistentvolumes"}, Verbs: []string{"*"}}, "read-only verbs"},
			{"batch jobs create under readOnly", rbacv1.PolicyRule{APIGroups: []string{"batch"}, Resources: []string{"jobs"}, Verbs: []string{"create"}}, "read-only verbs"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := *base
				badCR := base.ClusterRole.DeepCopy()
				badCR.Rules = append(badCR.Rules, tc.rule)
				bad.ClusterRole = badCR
				assertViolation(t, ValidateBundle(&bad, roOpts), tc.want)
			})
		}
	})

	t.Run("readOnly false never unlocks read-only eligible cluster resources", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules,
			rbacv1.PolicyRule{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"storageclasses"}, Verbs: []string{"get"}},
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get"}},
		)
		b.ClusterRole = cr
		rwOpts := opts
		rwOpts.ExtraAllowedResources = []config.AllowedResourceRule{
			{APIGroup: "storage.k8s.io", Resources: []string{"storageclasses"}, ReadOnly: false},
			{APIGroup: "", Resources: []string{"nodes"}, ReadOnly: false},
		}
		vErr := ValidateBundle(&b, rwOpts)
		assertViolation(t, vErr, "storage.k8s.io")
		assertViolation(t, vErr, "nodes")
	})

	t.Run("secrets and always-forbidden groups/subresources remain strictly forbidden even with readOnly true", func(t *testing.T) {
		b := *base
		cr := base.ClusterRole.DeepCopy()
		cr.Rules = append(cr.Rules,
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}},
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets/status"}, Verbs: []string{"get"}},
			rbacv1.PolicyRule{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"clusterroles"}, Verbs: []string{"get"}},
			rbacv1.PolicyRule{APIGroups: []string{"admissionregistration.k8s.io"}, Resources: []string{"validatingwebhookconfigurations"}, Verbs: []string{"get"}},
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods/exec", "serviceaccounts/token"}, Verbs: []string{"get"}},
		)
		b.ClusterRole = cr
		roOpts := opts
		roOpts.ExtraAllowedResources = []config.AllowedResourceRule{
			{APIGroup: "", Resources: []string{"secrets", "secrets/status", "pods/exec", "serviceaccounts/token"}, ReadOnly: true},
			{APIGroup: "rbac.authorization.k8s.io", Resources: []string{"clusterroles"}, ReadOnly: true},
			{APIGroup: "admissionregistration.k8s.io", Resources: []string{"validatingwebhookconfigurations"}, ReadOnly: true},
		}
		vErr := ValidateBundle(&b, roOpts)
		for _, want := range []string{"secrets", "secrets/status", "rbac.authorization.k8s.io", "admissionregistration.k8s.io", "pods/exec", "serviceaccounts/token"} {
			assertViolation(t, vErr, want)
		}
	})
}
