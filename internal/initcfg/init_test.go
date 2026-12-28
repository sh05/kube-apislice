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
}

func TestGenerateFailsWithoutCRDs(t *testing.T) {
	if _, _, err := Generate(Options{SourceDir: t.TempDir()}); err == nil {
		t.Fatal("expected error when config/crd/bases is missing")
	}
}
