package initcfg

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sh05/kube-apislice/internal/config"
)

func TestGenerateForAppOperator(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}

	cfg, yamlBytes, err := Generate(Options{SourceDir: srcDir})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if cfg.BaseGroup != "workloads.example.io" {
		t.Fatalf("expected baseGroup workloads.example.io, got %q", cfg.BaseGroup)
	}
	if len(cfg.CRDs) != 2 {
		t.Fatalf("expected 2 CRDs, got %+v", cfg.CRDs)
	}
	plurals := cfg.AllPlurals()
	if !slices.Contains(plurals, "appworkloads") || !slices.Contains(plurals, "approutes") {
		t.Fatalf("unexpected discovered plurals: %v", plurals)
	}
	if cfg.Kustomize == nil || cfg.Kustomize.Overlay != "config/apislice" {
		t.Fatalf("expected config/apislice overlay detected, got %+v", cfg.Kustomize)
	}
	if len(cfg.GoReferenceFiles) == 0 {
		t.Fatalf("expected discovered GoReferenceFiles")
	}
	if !strings.HasPrefix(string(yamlBytes), "# yaml-language-server: $schema=") {
		t.Fatalf("missing JSON schema header comment:\n%s", string(yamlBytes))
	}

	// Ensure written apislice.yaml reloads cleanly via config.LoadTargetConfig.
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, config.TargetConfigFileName), yamlBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.LoadTargetConfig(tmp)
	if err != nil {
		t.Fatalf("LoadTargetConfig failed on generated apislice.yaml: %v", err)
	}
	if reloaded.BaseGroup != cfg.BaseGroup || len(reloaded.CRDs) != 2 {
		t.Fatalf("reloaded config mismatch: %+v", reloaded)
	}
	if reloaded.DefaultMode != config.ModeGroup {
		t.Fatalf("expected defaultMode=group, got %q", reloaded.DefaultMode)
	}
	if reloaded.ControllerGen == nil || reloaded.ControllerGen.RBACRoleName != "app-operator-role" {
		t.Fatalf("expected detected rbacRoleName=app-operator-role, got %+v", reloaded.ControllerGen)
	}
	if len(reloaded.CRDs[0].ProbeSpec) == 0 {
		t.Fatalf("expected probeSpec extracted from config/samples, got %+v", reloaded.CRDs)
	}
}

func TestGenerateWebhooklessLegacyControllersLayout(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"config/crd/bases", "controllers", "api/v1alpha1"} {
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	crdYAML := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.widgets.example.io
spec:
  group: widgets.example.io
  names:
    kind: Widget
    plural: widgets
  versions:
    - name: v1alpha1
      served: true
      storage: true
`
	if err := os.WriteFile(filepath.Join(dir, "config/crd/bases/widgets.widgets.example.io.yaml"), []byte(crdYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api/v1alpha1/groupversion_info.go"), []byte("package v1alpha1\nconst GroupName = \"widgets.example.io\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Generate(Options{SourceDir: dir})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if cfg.DefaultMode != config.ModeGroup {
		t.Fatalf("expected defaultMode=group, got %q", cfg.DefaultMode)
	}
	if cfg.ControllerGen == nil || cfg.ControllerGen.RBACRoleName != "manager-role" || cfg.ControllerGen.InternalPaths != "./controllers/..." {
		t.Fatalf("unexpected controllerGen defaults: %+v", cfg.ControllerGen)
	}
}

func TestGenerateFailsWithoutCRDs(t *testing.T) {
	if _, _, err := Generate(Options{SourceDir: t.TempDir()}); err == nil {
		t.Fatal("expected error when config/crd/bases is missing")
	}
}

func TestDiscoverOperatorAndSamplesHandleMalformedYAML(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"config/manager", "config/samples"} {
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "config/manager/manager.yaml"), []byte("kind: Deployment\n  bad: [unterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config/samples/bad.yaml"), []byte("spec:\n\tbad: [unterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Must terminate promptly instead of looping infinitely.
	_ = discoverOperatorConfig(dir)
	crds := []config.CRDConfig{{Kind: "Widget", Plural: "widgets", Versions: []string{"v1alpha1"}}}
	applySampleProbeSpecs(filepath.Join(dir, "config/samples"), []string{"widgets.example.io"}, "widgets.example.io", crds)
}

func TestGenerateMultiGroup(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"config/crd/bases", "api/apps/v1alpha1", "api/net/v1alpha1", "config/samples"} {
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	crd1 := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeapps.apps.example.io
spec:
  group: apps.example.io
  names:
    kind: SpokeApp
    plural: spokeapps
  versions:
    - name: v1alpha1
      served: true
      storage: true
`
	crd2 := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeroutes.net.example.io
spec:
  group: net.example.io
  names:
    kind: SpokeRoute
    plural: spokeroutes
  versions:
    - name: v1alpha1
      served: true
      storage: true
`
	if err := os.WriteFile(filepath.Join(dir, "config/crd/bases/apps.example.io_spokeapps.yaml"), []byte(crd1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config/crd/bases/net.example.io_spokeroutes.yaml"), []byte(crd2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api/apps/v1alpha1/gv.go"), []byte("package v1alpha1\nconst GroupName = \"apps.example.io\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api/net/v1alpha1/gv.go"), []byte("package v1alpha1\nconst GroupName = \"net.example.io\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config/samples/route.yaml"), []byte("apiVersion: net.example.io/v1alpha1\nkind: SpokeRoute\nmetadata:\n  name: r1\nspec:\n  host: a.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Generate(Options{SourceDir: dir})
	if err != nil {
		t.Fatalf("Generate multi-group failed: %v", err)
	}
	if cfg.BaseGroup != "apps.example.io" || len(cfg.CRDs) != 2 {
		t.Fatalf("unexpected baseGroup/CRDs: %+v", cfg)
	}
	if cfg.CRDs[0].Group != "" || cfg.CRDs[1].Group != "net.example.io" {
		t.Fatalf("expected primary group omitted and secondary group set: %+v", cfg.CRDs)
	}
	if len(cfg.GoReferenceFiles) != 2 || len(cfg.CRDs[1].ProbeSpec) == 0 {
		t.Fatalf("expected both Go ref files and secondary probeSpec discovered: refs=%v crds=%+v", cfg.GoReferenceFiles, cfg.CRDs)
	}
}
