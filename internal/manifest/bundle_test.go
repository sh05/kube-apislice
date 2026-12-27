package manifest

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/rewrite"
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
	if bundle.CRD.Labels[applyset.LabelPartOf] != bundle.ApplySetID {
		t.Errorf("CRD missing ApplySet part-of label: %v", bundle.CRD.Labels)
	}
	if bundle.Deployment.Namespace != "as-pr-a-system" {
		t.Errorf("unexpected Deployment namespace: %s", bundle.Deployment.Namespace)
	}
	hasPrefixFlag := false
	for _, arg := range bundle.Deployment.Spec.Template.Spec.Containers[0].Args {
		if arg == "--managed-namespace-prefix=as-pr-a-" {
			hasPrefixFlag = true
		}
	}
	if !hasPrefixFlag {
		t.Errorf("Deployment missing --managed-namespace-prefix=as-pr-a-: %v", bundle.Deployment.Spec.Template.Spec.Containers[0].Args)
	}
	wh := bundle.ValidatingWebhook.Webhooks[0]
	if wh.NamespaceSelector.MatchLabels[config.LabelPreviewID] != "pr-a" {
		t.Errorf("webhook missing preview-id selector: %v", wh.NamespaceSelector.MatchLabels)
	}
	if wh.ClientConfig.Service.Namespace != "as-pr-a-system" {
		t.Errorf("unexpected webhook service namespace: %s", wh.ClientConfig.Service.Namespace)
	}
	if len(bundle.Samples) == 0 {
		t.Fatal("expected rewritten samples")
	}
	for _, s := range bundle.Samples {
		if s.GroupVersionKind().Group != "pr-a.workloads.example.io" {
			t.Errorf("sample %s has unexpected group %s", s.GetName(), s.GroupVersionKind().Group)
		}
		if s.GetNamespace() != "as-pr-a-team-alpha" {
			t.Errorf("sample %s has unexpected namespace %s", s.GetName(), s.GetNamespace())
		}
	}
	if len(bundle.MemberRefs()) < 10 {
		t.Errorf("expected at least 10 ApplySet members, got %d", len(bundle.MemberRefs()))
	}
}
