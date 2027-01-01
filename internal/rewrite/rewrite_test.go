package rewrite

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sh05/kube-apislice/internal/config"
)

func copyRepoForTest(t *testing.T, src, dst string) {
	t.Helper()
	cmd := exec.Command("cp", "-R", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cp -R failed: %v\n%s", err, string(out))
	}
}

func TestRewriteAndAuditsForMainAndPRPatches(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	srcOperator := filepath.Join(repoRoot, "examples", "app-operator")
	cgPath := filepath.Join(repoRoot, "bin", "controller-gen")

	cases := []struct {
		name      string
		previewID string
		patchFile string
	}{
		{name: "base", previewID: "pr-base"},
		{name: "pr-a", previewID: "pr-a", patchFile: filepath.Join(repoRoot, "e2e", "fixtures", "pr-a.patch")},
		{name: "pr-b", previewID: "pr-b", patchFile: filepath.Join(repoRoot, "e2e", "fixtures", "pr-b.patch")},
		{name: "pr-shard", previewID: "pr-shard", patchFile: filepath.Join(repoRoot, "e2e", "fixtures", "pr-shard.patch")},
		{name: "pr-conv", previewID: "pr-conv", patchFile: filepath.Join(repoRoot, "e2e", "fixtures", "pr-conv.patch")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			srcCopy := filepath.Join(tmp, "source")
			copyRepoForTest(t, srcOperator, srcCopy)

			if tc.patchFile != "" {
				cmd := exec.Command("git", "apply", tc.patchFile)
				cmd.Dir = srcCopy
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git apply %s failed: %v\n%s", tc.patchFile, err, string(out))
				}
			}

			target, err := config.LoadTargetConfig(srcCopy)
			if err != nil {
				t.Fatalf("LoadTargetConfig: %v", err)
			}
			baselineDir := filepath.Join(tmp, "baseline")
			outputDir := filepath.Join(tmp, "rewritten")

			res, err := Rewrite(t.Context(), Options{
				SourceDir:         srcCopy,
				BaselineDir:       baselineDir,
				OutputDir:         outputDir,
				PreviewID:         tc.previewID,
				Target:            target,
				ControllerGenPath: cgPath,
			})
			if err != nil {
				t.Fatalf("Rewrite: %v", err)
			}

			diffRep, err := DiffAudit(baselineDir, outputDir, target.BaseGroup, res.TargetGroup, target.CRDBasesDir())
			if err != nil {
				t.Fatalf("DiffAudit: %v", err)
			}
			if !diffRep.Passed() {
				t.Fatalf("DiffAudit failed: %+v", diffRep)
			}
			if diffRep.TotalSubstitutions == 0 {
				t.Fatal("expected >0 substitutions")
			}

			resRep, err := ResidualAudit(outputDir, target, res.TargetGroup, nil)
			if err != nil {
				t.Fatalf("ResidualAudit: %v", err)
			}
			if !resRep.Passed() {
				t.Fatalf("ResidualAudit failed: %+v", resRep)
			}
		})
	}
}

func TestDiffAuditDetectsUnintendedChange(t *testing.T) {
	repoRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	srcOperator := filepath.Join(repoRoot, "examples", "app-operator")
	cgPath := filepath.Join(repoRoot, "bin", "controller-gen")
	target, err := config.LoadTargetConfig(srcOperator)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	baselineDir := filepath.Join(tmp, "baseline")
	outputDir := filepath.Join(tmp, "rewritten")

	res, err := Rewrite(t.Context(), Options{
		SourceDir:         srcOperator,
		BaselineDir:       baselineDir,
		OutputDir:         outputDir,
		PreviewID:         "pr-diff",
		Target:            target,
		ControllerGenPath: cgPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	tamperPath := filepath.Join(outputDir, "cmd", "main.go")
	orig, err := os.ReadFile(tamperPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tamperPath, append(orig, []byte("\n// unintended comment\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	diffRep, err := DiffAudit(baselineDir, outputDir, target.BaseGroup, res.TargetGroup, target.CRDBasesDir())
	if err != nil {
		t.Fatal(err)
	}
	if diffRep.Passed() {
		t.Fatal("expected DiffAudit to fail after unintended modification")
	}
	if diffRep.Findings[0].File != filepath.Join("cmd", "main.go") {
		t.Fatalf("unexpected diff finding file: %+v", diffRep.Findings[0])
	}
}

func TestResidualAuditDetectsUnconvertedReferences(t *testing.T) {
	repoRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	srcOperator := filepath.Join(repoRoot, "examples", "app-operator")
	cgPath := filepath.Join(repoRoot, "bin", "controller-gen")
	target, err := config.LoadTargetConfig(srcOperator)
	if err != nil {
		t.Fatal(err)
	}
	const targetGroup = "pr-res.workloads.example.io"

	cases := []struct {
		name    string
		relPath string
		content string
		wantHit string
	}{
		{
			name:    "go file leftover",
			relPath: filepath.Join("cmd", "extra.go"),
			content: "package main\nconst g = \"workloads.example.io\"\n",
			wantHit: "workloads.example.io",
		},
		{
			name:    "CRD leftover",
			relPath: filepath.Join("config", "crd", "bases", "pr-res.workloads.example.io_appworkloads.yaml"),
			content: "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: appworkloads.workloads.example.io\nspec:\n  group: workloads.example.io\n  names:\n    plural: appworkloads\n",
			wantHit: "spec.group",
		},
		{
			name:    "RBAC leftover",
			relPath: filepath.Join("config", "rbac", "role.yaml"),
			content: "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: app-operator-role\nrules:\n- apiGroups: [\"workloads.example.io\"]\n  resources: [\"appworkloads\"]\n  verbs: [\"get\"]\n",
			wantHit: "rules[0].apiGroups",
		},
		{
			name:    "Webhook leftover",
			relPath: filepath.Join("config", "webhook", "manifests.yaml"),
			content: "apiVersion: admissionregistration.k8s.io/v1\nkind: ValidatingWebhookConfiguration\nmetadata:\n  name: validating-webhook-configuration\nwebhooks:\n- name: vappworkload.workloads.example.io\n  clientConfig:\n    service:\n      path: /validate-workloads-example-io-v1alpha1-appworkload\n  rules:\n  - apiGroups: [\"workloads.example.io\"]\n",
			wantHit: "webhooks[0].rules[0].apiGroups",
		},
		{
			name:    "Test CR leftover",
			relPath: filepath.Join("config", "samples", "valid_appworkload.yaml"),
			content: "apiVersion: workloads.example.io/v1alpha1\nkind: AppWorkload\nmetadata:\n  name: sample\n",
			wantHit: "apiVersion",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			baselineDir := filepath.Join(tmp, "baseline")
			outputDir := filepath.Join(tmp, "rewritten")
			if _, err := Rewrite(t.Context(), Options{
				SourceDir:         srcOperator,
				BaselineDir:       baselineDir,
				OutputDir:         outputDir,
				PreviewID:         "pr-res",
				Target:            target,
				ControllerGenPath: cgPath,
			}); err != nil {
				t.Fatal(err)
			}
			targetPath := filepath.Join(outputDir, tc.relPath)
			if err := os.WriteFile(targetPath, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			rep, err := ResidualAudit(outputDir, target, targetGroup, nil)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Passed() {
				t.Fatalf("expected ResidualAudit to fail for %s", tc.name)
			}
			matched := false
			for _, f := range rep.Findings {
				if strings.Contains(f.Field, tc.wantHit) || strings.Contains(f.Detail, tc.wantHit) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected finding mentioning %q, got %+v", tc.wantHit, rep.Findings)
			}
		})
	}
}

func TestRewriteConstGroupNameMultiGroupRBACAndIgnoresTestFiles(t *testing.T) {
	tmp := t.TempDir()
	goPath := filepath.Join(tmp, "group.go")
	src := `package v1alpha1

import "k8s.io/apimachinery/pkg/runtime/schema"

const GroupName = "workloads.example.io"

// +kubebuilder:rbac:groups=other.io;workloads.example.io,resources=appworkloads,verbs=get;list
var GVK = schema.GroupVersionKind{Group: "workloads.example.io", Version: "v1alpha1", Kind: "AppWorkload"}
`
	if err := os.WriteFile(goPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	gm := config.NewGroupMapFromPairs([]config.GroupPair{{BaseGroup: "workloads.example.io", TargetGroup: "pr-x.workloads.example.io"}})
	changed, err := rewriteGoFile(goPath, gm, gm.PairsLongestFirst())
	if err != nil || !changed {
		t.Fatalf("rewriteGoFile failed: changed=%v err=%v", changed, err)
	}
	out, err := os.ReadFile(goPath)
	if err != nil {
		t.Fatal(err)
	}
	outStr := string(out)
	for _, want := range []string{
		`const GroupName = "pr-x.workloads.example.io"`,
		`groups=other.io;pr-x.workloads.example.io`,
		`Group: "pr-x.workloads.example.io"`,
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("rewritten Go file missing %q:\n%s", want, outStr)
		}
	}

	// Verify ResidualAudit skips *_test.go files.
	auditDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(auditDir, "foo_test.go"), []byte("package foo\nconst g = \"workloads.example.io\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := &config.TargetConfig{
		BaseGroup:    "workloads.example.io",
		ManifestDirs: []string{},
	}
	rep, err := ResidualAudit(auditDir, target, "pr-x.workloads.example.io", nil)
	if err != nil {
		t.Fatalf("ResidualAudit: %v", err)
	}
	if !rep.Passed() {
		t.Fatalf("expected ResidualAudit to skip *_test.go files, got findings: %+v", rep.Findings)
	}
}

func TestMultiGroupSuffixOverlapRewriteAndAudits(t *testing.T) {
	gm := config.NewGroupMap("pr-mg", config.ModeGroup, []string{"apps.example.io", "sub.apps.example.io"})
	pairs := gm.PairsLongestFirst()

	tmp := t.TempDir()
	goPath := filepath.Join(tmp, "multi.go")
	src := `package v1alpha1

import "k8s.io/apimachinery/pkg/runtime/schema"

// +kubebuilder:rbac:groups=sub.apps.example.io;apps.example.io,resources=items,verbs=get;list
// +kubebuilder:webhook:path=/validate-sub-apps-example-io-v1alpha1-item,groups=sub.apps.example.io,name=vsub.sub.apps.example.io
// +kubebuilder:webhook:path=/validate-apps-example-io-v1alpha1-item,groups=apps.example.io,name=vapp.apps.example.io
var (
	G1 = schema.GroupVersion{Group: "apps.example.io", Version: "v1alpha1"}
	G2 = schema.GroupVersion{Group: "sub.apps.example.io", Version: "v1alpha1"}
)
`
	if err := os.WriteFile(goPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := rewriteGoFile(goPath, gm, pairs)
	if err != nil || !changed {
		t.Fatalf("rewriteGoFile multi-group failed: changed=%v err=%v", changed, err)
	}
	outBytes, err := os.ReadFile(goPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(outBytes)
	for _, want := range []string{
		`groups=pr-mg.sub.apps.example.io;pr-mg.apps.example.io`,
		`/validate-pr-mg-sub-apps-example-io-v1alpha1-item`,
		`/validate-pr-mg-apps-example-io-v1alpha1-item`,
		`Group: "pr-mg.apps.example.io"`,
		`Group: "pr-mg.sub.apps.example.io"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("multi-group rewrite missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pr-mg.pr-mg.") {
		t.Fatalf("detected double-prefixed group corruption:\n%s", out)
	}

	// Verify DiffAuditGroups passes with exact inverse normalization and ResidualAudit passes with zero leftovers.
	baseDir := filepath.Join(tmp, "base")
	rewDir := filepath.Join(tmp, "rew")
	for _, d := range []string{
		filepath.Join(baseDir, "config", "crd", "bases"),
		filepath.Join(rewDir, "config", "crd", "bases"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(baseDir, "multi.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rewDir, "multi.go"), outBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	crdBase1 := "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: items.apps.example.io\nspec:\n  group: apps.example.io\n  names:\n    plural: items\n"
	crdBase2 := "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: items.sub.apps.example.io\nspec:\n  group: sub.apps.example.io\n  names:\n    plural: items\n"
	crdRew1 := replaceMultiAvoidingTargets(crdBase1, pairs, false)
	crdRew2 := replaceMultiAvoidingTargets(crdBase2, pairs, false)
	if err := os.WriteFile(filepath.Join(baseDir, "config", "crd", "bases", "apps.example.io_items.yaml"), []byte(crdBase1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "config", "crd", "bases", "sub.apps.example.io_items.yaml"), []byte(crdBase2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rewDir, "config", "crd", "bases", "pr-mg.apps.example.io_items.yaml"), []byte(crdRew1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rewDir, "config", "crd", "bases", "pr-mg.sub.apps.example.io_items.yaml"), []byte(crdRew2), 0o644); err != nil {
		t.Fatal(err)
	}

	diffRep, err := DiffAuditGroups(baseDir, rewDir, gm, filepath.Join("config", "crd", "bases"))
	if err != nil {
		t.Fatalf("DiffAuditGroups: %v", err)
	}
	if !diffRep.Passed() {
		t.Fatalf("DiffAuditGroups failed: %+v", diffRep)
	}

	target := &config.TargetConfig{
		BaseGroup: "apps.example.io",
		CRDs: []config.CRDConfig{
			{Kind: "Item", Plural: "items", Versions: []string{"v1alpha1"}},
			{Group: "sub.apps.example.io", Kind: "SubItem", Plural: "items", Versions: []string{"v1alpha1"}},
		},
		ManifestDirs: []string{"config"},
	}
	resRep, err := ResidualAudit(rewDir, target, "pr-mg.apps.example.io", nil)
	if err != nil {
		t.Fatalf("ResidualAudit: %v", err)
	}
	if !resRep.Passed() {
		t.Fatalf("ResidualAudit failed: %+v", resRep.Findings)
	}

	// Introducing a leftover secondary baseGroup must fail ResidualAudit.
	badPath := filepath.Join(rewDir, "extra.go")
	if err := os.WriteFile(badPath, []byte("package main\nconst g = \"sub.apps.example.io\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resBad, err := ResidualAudit(rewDir, target, "pr-mg.apps.example.io", nil)
	if err != nil {
		t.Fatalf("ResidualAudit bad: %v", err)
	}
	if resBad.Passed() {
		t.Fatal("expected ResidualAudit to catch leftover secondary baseGroup")
	}
}

func TestResidualAuditWithOptionsRenderedOnlyAndPreserveWebhookPaths(t *testing.T) {
	target := &config.TargetConfig{
		BaseGroup: "apps.spoke.example.io",
		CRDs: []config.CRDConfig{
			{Kind: "SpokeApp", Plural: "spokeapps", Versions: []string{"v1alpha1"}},
		},
	}
	whYAML := []byte(`apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: apislice-pr-mo-validating
webhooks:
  - name: vspokeapp.pr-mo.apps.spoke.example.io
    clientConfig:
      service:
        name: app-operator-webhook
        namespace: as-pr-mo-system
        path: /validate-apps-spoke-example-io-v1alpha1-spokeapp
    rules:
      - apiGroups: ["pr-mo.apps.spoke.example.io"]
`)
	rep, err := ResidualAuditWithOptions("", target, "pr-mo.apps.spoke.example.io", map[string][]byte{
		"50-validatingwebhook.yaml": whYAML,
	}, ResidualAuditOptions{
		RenderedOnly:         true,
		PreserveWebhookPaths: true,
	})
	if err != nil {
		t.Fatalf("ResidualAuditWithOptions: %v", err)
	}
	if !rep.Passed() {
		t.Fatalf("expected preserved webhook path to pass, got findings: %+v", rep.Findings)
	}

	// Non-path leftover inside webhook manifest must still fail strictly.
	badWH := strings.Replace(string(whYAML), "vspokeapp.pr-mo.apps.spoke.example.io", "vspokeapp.apps.spoke.example.io", 1)
	badRep, err := ResidualAuditWithOptions("", target, "pr-mo.apps.spoke.example.io", map[string][]byte{
		"50-validatingwebhook.yaml": []byte(badWH),
	}, ResidualAuditOptions{
		RenderedOnly:         true,
		PreserveWebhookPaths: true,
	})
	if err != nil {
		t.Fatalf("ResidualAuditWithOptions bad: %v", err)
	}
	if badRep.Passed() {
		t.Fatal("expected webhook name leftover to fail even when PreserveWebhookPaths=true")
	}
}
