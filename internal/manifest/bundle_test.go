package manifest

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
