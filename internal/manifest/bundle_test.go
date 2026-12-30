package manifest

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/rewrite"
	"github.com/sh05/kube-apislice/internal/state"
)

func TestBuildBundleMultiTenantAndApplySet(t *testing.T) {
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
	bundle, err := BuildBundle(BuildOptions{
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

	if bundle.SystemNamespace.Name != "as-pr-a-system" {
		t.Fatalf("unexpected system namespace: %s", bundle.SystemNamespace.Name)
	}
	if len(bundle.TenantNSNames) != 2 || bundle.TenantNSNames[0] != "as-pr-a-team-alpha" || bundle.TenantNSNames[1] != "as-pr-a-team-beta" {
		t.Fatalf("unexpected tenant namespaces: %v", bundle.TenantNSNames)
	}
	if bundle.ApplySetID == "" || !strings.HasPrefix(bundle.ApplySetID, "applyset-") {
		t.Fatalf("unexpected ApplySetID: %q", bundle.ApplySetID)
	}
	if len(bundle.CRDs) != 2 {
		t.Fatalf("expected 2 CRDs (AppRoute + AppWorkload), got %d", len(bundle.CRDs))
	}
	for _, crd := range bundle.CRDs {
		if crd.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
			t.Errorf("CRD %s missing ApplySet part-of label: %v", crd.Name, crd.Labels)
		}
		if crd.Spec.Group != "pr-a.workloads.example.io" {
			t.Errorf("CRD %s unexpected group: %s", crd.Name, crd.Spec.Group)
		}
	}
	if bundle.Deployment.Spec.Template.Annotations["apislice.example.io/kustomize-overlay"] != "config/apislice" {
		t.Errorf("expected kustomize overlay annotation on Deployment, got %v", bundle.Deployment.Spec.Template.Annotations)
	}
	sc := bundle.Deployment.Spec.Template.Spec.Containers[0].SecurityContext
	if sc == nil || sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		t.Errorf("expected Deployment container capabilities.drop=[ALL], got %+v", sc)
	}
	if len(bundle.ValidatingWebhook.Webhooks) != 2 {
		t.Fatalf("expected 2 validating webhooks, got %d", len(bundle.ValidatingWebhook.Webhooks))
	}
	for _, wh := range bundle.ValidatingWebhook.Webhooks {
		if wh.NamespaceSelector.MatchLabels[config.LabelPreviewID] != "pr-a" {
			t.Errorf("webhook %s missing preview-id selector: %v", wh.Name, wh.NamespaceSelector.MatchLabels)
		}
		if wh.ClientConfig.Service.Namespace != "as-pr-a-system" {
			t.Errorf("webhook %s unexpected service namespace: %s", wh.Name, wh.ClientConfig.Service.Namespace)
		}
	}
	if len(bundle.Samples) < 2 {
		t.Fatalf("expected rewritten samples for both CRDs, got %d", len(bundle.Samples))
	}
	for _, s := range bundle.Samples {
		if s.GroupVersionKind().Group != "pr-a.workloads.example.io" {
			t.Errorf("sample %s has unexpected group %s", s.GetName(), s.GroupVersionKind().Group)
		}
	}
	if len(bundle.MemberRefs()) < 11 {
		t.Errorf("expected at least 11 ApplySet members, got %d", len(bundle.MemberRefs()))
	}
}

func TestBuildBundleShardMode(t *testing.T) {
	sourceDir := filepath.Join("..", "..", "examples", "app-operator")
	target, err := config.LoadTargetConfig(sourceDir)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-shard"))
	if err != nil {
		t.Fatalf("GenerateWebhookTLS: %v", err)
	}
	bundle, err := BuildBundle(BuildOptions{
		PreviewID:        "pr-shard",
		Mode:             config.ModeShard,
		OutputDir:        sourceDir,
		Target:           target,
		Image:            "example.local/app-operator:pr-shard",
		TLS:              tlsBundle,
		TenantNamespaces: []string{"team-alpha", "team-beta"},
	})
	if err != nil {
		t.Fatalf("BuildBundle shard: %v", err)
	}
	if len(bundle.CRDs) != 0 {
		t.Fatalf("shard mode must not include CRDs, got %d", len(bundle.CRDs))
	}
	if bundle.TargetGroup != target.BaseGroup {
		t.Fatalf("expected targetGroup=%q, got %q", target.BaseGroup, bundle.TargetGroup)
	}
	hasShardFlag := false
	for _, arg := range bundle.Deployment.Spec.Template.Spec.Containers[0].Args {
		if arg == "--shard-mode=true" {
			hasShardFlag = true
		}
	}
	if !hasShardFlag {
		t.Errorf("expected --shard-mode=true in Deployment args: %v", bundle.Deployment.Spec.Template.Spec.Containers[0].Args)
	}
	for _, wh := range bundle.ValidatingWebhook.Webhooks {
		if wh.ObjectSelector == nil || wh.ObjectSelector.MatchLabels[config.LabelPreviewID] != "pr-shard" {
			t.Errorf("shard webhook %s missing objectSelector lock: %+v", wh.Name, wh.ObjectSelector)
		}
	}
	for _, s := range bundle.Samples {
		if s.GetLabels()[config.LabelPreviewID] != "pr-shard" {
			t.Errorf("shard sample %s missing preview-id label: %v", s.GetName(), s.GetLabels())
		}
	}
}

func TestBuildBundleConversionWebhook(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	srcCopy := filepath.Join(tmp, "pr-conv-src")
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
		PreviewID:         "pr-conv",
		Target:            target,
		ControllerGenPath: filepath.Join(repoRoot, "bin", "controller-gen"),
	})
	if err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-conv"))
	if err != nil {
		t.Fatalf("GenerateWebhookTLS: %v", err)
	}
	bundle, err := BuildBundle(BuildOptions{
		PreviewID:        "pr-conv",
		Mode:             config.ModeGroup,
		OutputDir:        res.OutputDir,
		Target:           target,
		Image:            "example.local/app-operator:pr-conv",
		TLS:              tlsBundle,
		TenantNamespaces: []string{"team-alpha", "team-beta"},
	})
	if err != nil {
		t.Fatalf("BuildBundle: %v", err)
	}

	var workloadCRD *apiextensionsv1.CustomResourceDefinition
	for _, c := range bundle.CRDs {
		if c.Spec.Names.Plural == "appworkloads" {
			workloadCRD = c
		}
	}
	if workloadCRD == nil {
		t.Fatalf("missing rewritten appworkloads CRD")
	}
	if workloadCRD.Name != "appworkloads.pr-conv.workloads.example.io" {
		t.Fatalf("unexpected CRD name: %s", workloadCRD.Name)
	}
	verStorage := map[string]bool{}
	for _, v := range workloadCRD.Spec.Versions {
		verStorage[v.Name] = v.Storage
	}
	if verStorage["v1alpha1"] || !verStorage["v1beta1"] {
		t.Fatalf("expected v1alpha1 storage=false and v1beta1 storage=true, got %v", verStorage)
	}
	if workloadCRD.Spec.Conversion == nil || workloadCRD.Spec.Conversion.Strategy != apiextensionsv1.WebhookConverter {
		t.Fatalf("expected Webhook conversion strategy, got %+v", workloadCRD.Spec.Conversion)
	}
	cc := workloadCRD.Spec.Conversion.Webhook.ClientConfig
	if cc == nil || cc.Service == nil {
		t.Fatalf("conversion clientConfig.service missing")
	}
	if cc.Service.Namespace != "as-pr-conv-system" || cc.Service.Name != config.WebhookServiceName || *cc.Service.Path != "/convert" || *cc.Service.Port != 443 {
		t.Fatalf("unexpected conversion service ref: %+v", cc.Service)
	}
	if len(cc.CABundle) == 0 {
		t.Fatalf("conversion clientConfig.caBundle must not be empty")
	}
}

func TestBuildBundleCertManagerMode(t *testing.T) {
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
	bundle, err := BuildBundle(BuildOptions{
		PreviewID:        "pr-cm",
		Mode:             config.ModeGroup,
		OutputDir:        res.OutputDir,
		Target:           target,
		Image:            "example.local/app-operator:pr-cm",
		CertIssuer:       issuer,
		CertTTL:          36 * time.Hour,
		TenantNamespaces: []string{"team-alpha"},
	})
	if err != nil {
		t.Fatalf("BuildBundle cert-manager group: %v", err)
	}
	if bundle.Secret != nil {
		t.Fatal("cert-manager mode must omit static TLS Secret")
	}
	if bundle.Certificate == nil {
		t.Fatal("cert-manager mode must synthesize Certificate")
	}
	if bundle.Certificate.GetAPIVersion() != "cert-manager.io/v1" || bundle.Certificate.GetKind() != "Certificate" {
		t.Fatalf("unexpected Certificate GVK: %s %s", bundle.Certificate.GetAPIVersion(), bundle.Certificate.GetKind())
	}
	wantInject := "as-pr-cm-system/" + config.WebhookTLSSecretName
	if got := bundle.ValidatingWebhook.Annotations[config.AnnotationCertManagerInjectCA]; got != wantInject {
		t.Fatalf("expected webhook inject annotation %q, got %q", wantInject, got)
	}
	if len(bundle.ValidatingWebhook.Webhooks[0].ClientConfig.CABundle) != 0 {
		t.Fatal("cert-manager webhook must not embed static caBundle")
	}
	dns, _, _ := unstructured.NestedStringSlice(bundle.Certificate.Object, "spec", "dnsNames")
	if len(dns) != 2 || dns[0] != "app-operator-webhook.as-pr-cm-system.svc" || dns[1] != "app-operator-webhook.as-pr-cm-system.svc.cluster.local" {
		t.Fatalf("unexpected Certificate dnsNames: %v", dns)
	}
	dur, _, _ := unstructured.NestedString(bundle.Certificate.Object, "spec", "duration")
	if dur != "36h0m0s" {
		t.Fatalf("unexpected Certificate duration: %q", dur)
	}
	if bundle.Deployment.Spec.Template.Annotations["apislice.sh05.dev/cert-issuer"] != "ClusterIssuer/staging-ca" {
		t.Fatalf("expected cert-issuer annotation on Deployment template, got %v", bundle.Deployment.Spec.Template.Annotations)
	}
	var convFound bool
	for _, crd := range bundle.CRDs {
		if crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter {
			convFound = true
			if got := crd.Annotations[config.AnnotationCertManagerInjectCA]; got != wantInject {
				t.Fatalf("conversion CRD %s missing inject annotation %q (got %q)", crd.Name, wantInject, got)
			}
			if len(crd.Spec.Conversion.Webhook.ClientConfig.CABundle) != 0 {
				t.Fatalf("conversion CRD %s must leave caBundle empty in cert-manager mode", crd.Name)
			}
		}
	}
	if !convFound {
		t.Fatal("expected conversion-enabled CRD in pr-conv fixture")
	}
	hasCertRef := false
	for _, ref := range bundle.MemberRefs() {
		if ref.Kind == "Certificate" && ref.Group == "cert-manager.io" {
			hasCertRef = true
		}
		if ref.Kind == "Secret" {
			t.Fatal("cert-manager MemberRefs must not contain Secret")
		}
	}
	if !hasCertRef {
		t.Fatal("expected Certificate in MemberRefs")
	}
	files, err := bundle.RenderYAMLFiles()
	if err != nil {
		t.Fatalf("RenderYAMLFiles: %v", err)
	}
	if _, ok := files["20-certificate-tls.yaml"]; !ok {
		t.Fatal("expected 20-certificate-tls.yaml in rendered files")
	}
	if _, ok := files["20-secret-tls.yaml"]; ok {
		t.Fatal("unexpected 20-secret-tls.yaml in cert-manager rendered files")
	}

	// Verify BuildPreviewSliceSubmission propagates CertIssuerRef.
	rec := &state.PreviewRecord{
		PreviewID:     "pr-cm",
		CertIssuerRef: issuer,
		CRDs:          state.NewCRDRecords(target, bundle.TargetGroup),
	}
	_, ps, err := BuildPreviewSliceSubmission(bundle, rec, target, 36*time.Hour)
	if err != nil {
		t.Fatalf("BuildPreviewSliceSubmission: %v", err)
	}
	if ps.Spec.CertIssuerRef == nil || ps.Spec.CertIssuerRef.Name != "staging-ca" || ps.Spec.CertIssuerRef.Kind != "ClusterIssuer" {
		t.Fatalf("expected CertIssuerRef propagated to PreviewSlice, got %+v", ps.Spec.CertIssuerRef)
	}

	// Verify shard mode also works with cert-manager.
	shardBundle, err := BuildBundle(BuildOptions{
		PreviewID:  "pr-cm-s",
		Mode:       config.ModeShard,
		OutputDir:  filepath.Join(repoRoot, "examples", "app-operator"),
		Target:     target,
		Image:      "example.local/app-operator:pr-cm-s",
		CertIssuer: issuer,
	})
	if err != nil {
		t.Fatalf("BuildBundle cert-manager shard: %v", err)
	}
	if shardBundle.Secret != nil || shardBundle.Certificate == nil {
		t.Fatalf("shard cert-manager bundle must have Certificate and no Secret")
	}
}

func TestBuildBundlePSARestrictedAndNetworkPolicy(t *testing.T) {
	sourceDir := filepath.Join("..", "..", "examples", "app-operator")
	target, err := config.LoadTargetConfig(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-sec"))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := BuildBundle(BuildOptions{
		PreviewID:            "pr-sec",
		Mode:                 config.ModeShard,
		OutputDir:            sourceDir,
		Target:               target,
		Image:                "example.local/app-operator:pr-sec",
		TLS:                  tlsBundle,
		TenantNamespaces:     []string{"team-alpha"},
		EnforcePSARestricted: true,
		NetworkPolicyEnabled: true,
	})
	if err != nil {
		t.Fatalf("BuildBundle security: %v", err)
	}
	if bundle.SystemNamespace.Labels[config.LabelPSAEnforce] != "restricted" ||
		bundle.TenantNamespaces[0].Labels[config.LabelPSAEnforce] != "restricted" ||
		bundle.SystemNamespace.Labels[config.LabelPSAWarn] != "restricted" {
		t.Fatalf("expected PSA restricted labels on system/tenant NS, got sys=%v tenant=%v", bundle.SystemNamespace.Labels, bundle.TenantNamespaces[0].Labels)
	}
	if bundle.NetworkPolicy == nil || bundle.NetworkPolicy.Name != config.SystemNetworkPolicyName || bundle.NetworkPolicy.Namespace != "as-pr-sec-system" {
		t.Fatalf("unexpected synthesized NetworkPolicy: %+v", bundle.NetworkPolicy)
	}
	hasNPRef := false
	for _, ref := range bundle.MemberRefs() {
		if ref.Kind == "NetworkPolicy" && ref.Group == "networking.k8s.io" {
			hasNPRef = true
		}
	}
	if !hasNPRef {
		t.Fatal("expected NetworkPolicy in MemberRefs")
	}
	files, err := bundle.RenderYAMLFiles()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["42-networkpolicy.yaml"]; !ok {
		t.Fatal("expected 42-networkpolicy.yaml in rendered files")
	}
	rec := &state.PreviewRecord{
		PreviewID: "pr-sec",
		CRDs:      state.NewCRDRecords(target, bundle.TargetGroup),
	}
	_, ps, err := BuildPreviewSliceSubmission(bundle, rec, target, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !ps.Spec.EnforcePSARestricted || !ps.Spec.NetworkPolicy {
		t.Fatalf("expected PSA & NetworkPolicy propagated to PreviewSlice.Spec, got %+v", ps.Spec)
	}
}

func TestBuildBundleWebhooklessVanillaOperatorPreservesDefaults(t *testing.T) {
	runAs := int64(1000)
	crd := &apiextensionsv1.CustomResourceDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.pr-van.widgets.example.io"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "pr-van.widgets.example.io",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: "Widget", Plural: "widgets"},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1alpha1", Served: true, Storage: true},
			},
		},
	}
	cr := &rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: "manager-role"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"pr-van.widgets.example.io"}, Resources: []string{"widgets"}, Verbs: []string{"get", "list", "watch"}},
		},
	}
	dep := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: "vanilla-operator"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					SecurityContext: &corev1.PodSecurityContext{RunAsUser: &runAs},
					Containers: []corev1.Container{
						{
							Name:            "manager",
							Image:           "example.local/vanilla:v1",
							ImagePullPolicy: corev1.PullAlways,
							Args:            []string{"--leader-elect"},
							VolumeMounts:    []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/custom-health", Port: intstr.FromInt32(9081)}},
							},
						},
					},
					Volumes: []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
				},
			},
		},
	}
	crdB, _ := yaml.Marshal(crd)
	crB, _ := yaml.Marshal(cr)
	depB, _ := yaml.Marshal(dep)

	target := &config.TargetConfig{
		Name:      "vanilla-operator",
		BaseGroup: "widgets.example.io",
		CRDs:      []config.CRDConfig{{Kind: "Widget", Plural: "widgets", Versions: []string{"v1alpha1"}, StorageVersion: "v1alpha1"}},
		Operator: &config.OperatorConfig{
			ServiceAccountName: "vanilla-sa",
			DeploymentName:     "vanilla-operator",
		},
	}
	bundle, err := BuildBundleFromManifestDocs(BuildOptions{
		PreviewID:        "pr-van",
		Mode:             config.ModeGroup,
		Target:           target,
		Image:            "example.local/vanilla:pr-van",
		TenantNamespaces: []string{"team-alpha"},
	}, map[string][]byte{
		"crds.yaml":        crdB,
		"clusterrole.yaml": crB,
		"deployment.yaml":  depB,
	})
	if err != nil {
		t.Fatalf("BuildBundleFromManifestDocs webhookless failed: %v", err)
	}
	if bundle.Secret != nil || bundle.Certificate != nil || bundle.Service != nil || bundle.ValidatingWebhook != nil {
		t.Fatalf("expected webhookless bundle to omit TLS Secret, Certificate, Service, and Webhook")
	}
	c := bundle.Deployment.Spec.Template.Spec.Containers[0]
	for _, arg := range c.Args {
		if strings.HasPrefix(arg, "--handler-id") || strings.HasPrefix(arg, "--preview-id") || strings.HasPrefix(arg, "--shard-mode") {
			t.Fatalf("unexpected proprietary flag injected into vanilla operator: %v", c.Args)
		}
	}
	if c.ImagePullPolicy != corev1.PullAlways {
		t.Fatalf("expected ImagePullPolicy Always preserved, got %q", c.ImagePullPolicy)
	}
	if *bundle.Deployment.Spec.Template.Spec.SecurityContext.RunAsUser != 1000 || *c.SecurityContext.RunAsUser != 1000 {
		t.Fatalf("expected RunAsUser=1000 preserved")
	}
	if len(bundle.Deployment.Spec.Template.Spec.Volumes) != 1 || bundle.Deployment.Spec.Template.Spec.Volumes[0].Name != "tmp" {
		t.Fatalf("expected non-webhook-certs volume preserved, got %+v", bundle.Deployment.Spec.Template.Spec.Volumes)
	}
	if c.LivenessProbe == nil || c.LivenessProbe.HTTPGet == nil || c.LivenessProbe.HTTPGet.Path != "/custom-health" {
		t.Fatalf("expected custom LivenessProbe preserved, got %+v", c.LivenessProbe)
	}
	envMap := map[string]string{}
	for _, e := range c.Env {
		envMap[e.Name] = e.Value
	}
	if envMap["APISLICE_PREVIEW_ID"] != "pr-van" || envMap["APISLICE_MODE"] != "group" || envMap["APISLICE_TARGET_GROUP"] != "pr-van.widgets.example.io" {
		t.Fatalf("expected APISLICE_* env vars injected, got %+v", envMap)
	}
	const demoWorkloadNamespaceLabel = "staging.example.io/workload-namespace"
	if _, leaked := bundle.SystemNamespace.Labels[demoWorkloadNamespaceLabel]; leaked {
		t.Fatalf("demo label %s must not be hardcoded on vanilla namespace", demoWorkloadNamespaceLabel)
	}
}

func TestBuildBundleAPIProxySidecarAndInjectMain(t *testing.T) {
	sourceDir := filepath.Join("..", "..", "examples", "app-operator")
	target, err := config.LoadTargetConfig(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, config.SystemNamespace("pr-px"))
	if err != nil {
		t.Fatal(err)
	}
	proxyTLS, err := certs.GenerateLocalhostTLSWithTTL(config.SystemNamespace("pr-px"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Shard mode injects native sidecar + Secret + ConfigMap + loopback env vars.
	bundle, err := BuildBundle(BuildOptions{
		PreviewID:            "pr-px",
		Mode:                 config.ModeShard,
		OutputDir:            sourceDir,
		Target:               target,
		Image:                "example.local/app-operator:pr-px",
		TLS:                  tlsBundle,
		ProxyTLS:             proxyTLS,
		APIProxyEnabled:      true,
		APIProxyImage:        "example.local/apislice:e2e",
		APIProxyPort:         16443,
		NetworkPolicyEnabled: true,
	})
	if err != nil {
		t.Fatalf("BuildBundle apiProxy shard: %v", err)
	}
	if bundle.ProxyTLSSecret == nil || bundle.ProxyCAConfigMap == nil {
		t.Fatal("expected ProxyTLSSecret and ProxyCAConfigMap created")
	}
	podSpec := bundle.Deployment.Spec.Template.Spec
	if podSpec.AutomountServiceAccountToken == nil || *podSpec.AutomountServiceAccountToken {
		t.Fatal("expected automountServiceAccountToken=false")
	}
	if len(podSpec.InitContainers) != 1 || podSpec.InitContainers[0].Name != config.ProxySidecarName {
		t.Fatalf("expected apislice-apiproxy native sidecar, got %+v", podSpec.InitContainers)
	}
	if podSpec.InitContainers[0].RestartPolicy == nil || *podSpec.InitContainers[0].RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Fatalf("expected restartPolicy=Always on sidecar")
	}
	envMap := map[string]string{}
	for _, e := range podSpec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}
	if envMap["KUBERNETES_SERVICE_HOST"] != "127.0.0.1" || envMap["KUBERNETES_SERVICE_PORT"] != "16443" {
		t.Fatalf("expected loopback KUBERNETES_SERVICE_* on manager, got %+v", envMap)
	}

	// Re-normalizing via BuildPreviewSliceSubmission -> BuildBundleFromManifestDocs must remain idempotent.
	rec := &state.PreviewRecord{PreviewID: "pr-px", CRDs: state.NewCRDRecords(target, bundle.TargetGroup)}
	cm, ps, err := BuildPreviewSliceSubmission(bundle, rec, target, 24*time.Hour)
	if err != nil {
		t.Fatalf("BuildPreviewSliceSubmission: %v", err)
	}
	if ps.Spec.APIProxy == nil || !ps.Spec.APIProxy.Enabled {
		t.Fatalf("expected apiProxy propagated to PreviewSlice.Spec, got %+v", ps.Spec.APIProxy)
	}
	docs, err := DecodeBundleConfigMap(cm)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := BuildBundleFromManifestDocs(BuildOptions{
		PreviewID:       "pr-px",
		Mode:            config.ModeShard,
		Target:          target,
		Image:           "example.local/app-operator:pr-px",
		TLS:             tlsBundle,
		ProxyTLS:        proxyTLS,
		APIProxyEnabled: true,
		APIProxyImage:   "example.local/apislice:e2e",
		APIProxyPort:    16443,
	}, docs)
	if err != nil {
		t.Fatalf("BuildBundleFromManifestDocs idempotency: %v", err)
	}
	if len(rebuilt.Deployment.Spec.Template.Spec.InitContainers) != 1 {
		t.Fatalf("expected exactly 1 sidecar after re-normalization, got %d", len(rebuilt.Deployment.Spec.Template.Spec.InitContainers))
	}

	// Group mode without rewriteNamespaces must NOT inject sidecar.
	groupNoProxy, err := BuildBundle(BuildOptions{
		PreviewID:       "pr-pxg",
		Mode:            config.ModeGroup,
		OutputDir:       sourceDir,
		Target:          target,
		Image:           "example.local/app-operator:pr-pxg",
		TLS:             tlsBundle,
		APIProxyEnabled: true,
	})
	if err != nil {
		t.Fatalf("BuildBundle group apiProxy no-rewrite: %v", err)
	}
	if groupNoProxy.ProxyTLSSecret != nil || len(groupNoProxy.Deployment.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatalf("expected zero proxy overhead in group mode without rewriteNamespaces")
	}

	// InjectMainProxyYAML injects main-mode sidecar + Secret + ConfigMap + webhook objectSelector exclusion.
	mainIn := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: vanilla-operator
  namespace: vanilla-system
spec:
  template:
    spec:
      containers:
        - name: manager
          image: example.local/vanilla:main
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: vanilla-validating
webhooks:
  - name: vwidget.kb.io
`
	injected, err := InjectMainProxyYAML([]byte(mainIn), MainProxyInjectOptions{
		Namespace:  "vanilla-system",
		Group:      "widgets.example.io",
		ProxyImage: "example.local/apislice:e2e",
		ProxyPort:  16443,
	})
	if err != nil {
		t.Fatalf("InjectMainProxyYAML: %v", err)
	}
	outStr := string(injected)
	for _, want := range []string{"name: apislice-apiproxy-tls", "name: apislice-proxy-ca", "--mode=main", "--group=widgets.example.io", "KUBERNETES_SERVICE_HOST", "DoesNotExist", config.LabelPreviewID} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("InjectMainProxyYAML output missing %q:\n%s", want, outStr)
		}
	}

	// Verify Namespace comes before Secret/ConfigMap, multi-NS + multi-container injection works, and disabling proxy restores AutomountServiceAccountToken.
	multiIn := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: op-a
  namespace: ns-a
spec:
  template:
    spec:
      containers:
        - name: manager
          image: example.local/a:v1
        - name: kube-rbac-proxy
          image: example.local/rbac:v1
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: op-b
  namespace: ns-b
spec:
  template:
    spec:
      containers:
        - name: manager
          image: example.local/b:v1
---
apiVersion: v1
kind: Namespace
metadata:
  name: ns-a
`
	multiOut, err := InjectMainProxyYAML([]byte(multiIn), MainProxyInjectOptions{
		Group:      "widgets.example.io",
		ProxyImage: "example.local/apislice:e2e",
	})
	if err != nil {
		t.Fatalf("InjectMainProxyYAML multi-ns: %v", err)
	}
	multiStr := string(multiOut)
	if idxNS, idxSec := strings.Index(multiStr, "kind: Namespace"), strings.Index(multiStr, "kind: Secret"); idxNS < 0 || idxSec < 0 || idxNS > idxSec {
		t.Fatalf("expected Namespace emitted before Secret (ns=%d sec=%d)", idxNS, idxSec)
	}
	if strings.Count(multiStr, "name: apislice-apiproxy-tls") != 2 {
		t.Fatalf("expected ProxyTLSSecret emitted for both ns-a and ns-b:\n%s", multiStr)
	}
	if strings.Count(multiStr, "mountPath: /var/run/secrets/kubernetes.io/serviceaccount") < 5 {
		t.Fatalf("expected projected SA mounted on sidecar + all app containers:\n%s", multiStr)
	}

	// Verify toggle true -> false cleans AutomountServiceAccountToken and annotation.
	dep := &appsv1.Deployment{}
	dep.Spec.Template.Spec.Containers = []corev1.Container{{Name: "manager"}}
	injectProxySidecar(dep, proxySidecarOpts{Enabled: true, Image: "img", Port: 16443, Mode: "shard", Group: "g", CertPEM: []byte("cert")})
	if dep.Spec.Template.Spec.AutomountServiceAccountToken == nil || *dep.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Fatalf("expected AutomountServiceAccountToken=false after enable")
	}
	injectProxySidecar(dep, proxySidecarOpts{Enabled: false})
	if dep.Spec.Template.Spec.AutomountServiceAccountToken != nil {
		t.Fatalf("expected AutomountServiceAccountToken cleared to nil after disable, got %v", *dep.Spec.Template.Spec.AutomountServiceAccountToken)
	}
	if _, exists := dep.Spec.Template.Annotations["apislice.sh05.dev/proxy-tls-sha256"]; exists {
		t.Fatalf("expected proxy-tls-sha256 annotation cleared after disable")
	}
}
