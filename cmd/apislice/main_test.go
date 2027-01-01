package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/doctor"
	"github.com/sh05/kube-apislice/internal/report"
	"github.com/sh05/kube-apislice/internal/version"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out), runErr
}

func TestCmdVersionJSON(t *testing.T) {
	out, err := captureStdout(t, func() error {
		return cmdVersion([]string{"--json"})
	})
	if err != nil {
		t.Fatalf("cmdVersion --json failed: %v", err)
	}
	var info version.Info
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("unmarshal version JSON %q: %v", out, err)
	}
	if info.Version == "" || info.GoVersion == "" {
		t.Fatalf("unexpected version info: %+v", info)
	}
}

func TestCmdRenderShardEmitCR(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-cli",
			"--mode", "shard",
			"--source", srcDir,
			"--tenant-namespaces", "team-alpha",
			"--emit-cr",
			"--out", outDir,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender --emit-cr failed: %v", err)
	}
	for _, name := range []string{
		"preview-record.json",
		"previewslice-bundle-cm.yaml",
		"previewslice-cr.yaml",
		"previewslice.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("expected non-empty output file %s, err=%v", name, err)
		}
	}
}

func TestCmdRenderCustomPlatformNamespaceEmitCR(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	origNS := config.PlatformNamespace
	outDir := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-custom",
			"--mode", "shard",
			"--platform-namespace", "custom-apislice",
			"--source", srcDir,
			"--tenant-namespaces", "team-alpha",
			"--emit-cr",
			"--out", outDir,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender --platform-namespace --emit-cr failed: %v", err)
	}
	if config.PlatformNamespace != origNS {
		t.Fatalf("expected config.PlatformNamespace restored to %q, got %q", origNS, config.PlatformNamespace)
	}
	for _, name := range []string{
		"previewslice-bundle-cm.yaml",
		"previewslice-cr.yaml",
		"previewslice.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		text := string(data)
		if !strings.Contains(text, "namespace: custom-apislice") {
			t.Fatalf("%s missing namespace: custom-apislice:\n%s", name, text)
		}
		if strings.Contains(text, "namespace: apislice-system") {
			t.Fatalf("%s unexpectedly contains namespace: apislice-system:\n%s", name, text)
		}
	}
}

func TestCmdDoctorOfflineJSON(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdDoctor(context.Background(), []string{
			"--source", srcDir,
			"--json",
		})
	})
	if err != nil {
		t.Fatalf("cmdDoctor --json failed: %v\nout=%s", err, out)
	}
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal doctor JSON %q: %v", out, err)
	}
	if !rep.OK {
		t.Fatalf("expected doctor OK=true, got %+v", rep)
	}
}

func TestCmdFlagValidation(t *testing.T) {
	ctx := context.Background()
	if err := cmdRender(ctx, []string{}); err == nil || !strings.Contains(err.Error(), "--id") {
		t.Fatalf("expected missing --id/--out error, got %v", err)
	}
	if err := cmdStatus(ctx, []string{"--id", "pr-a", "--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on status, got %v", err)
	}
	if err := cmdList(ctx, []string{"--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on list, got %v", err)
	}
	if err := cmdDoctor(ctx, []string{"--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on doctor, got %v", err)
	}
	if err := cmdDiff(ctx, []string{"--id", "pr-a", "--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on diff, got %v", err)
	}
	if err := cmdExtend(ctx, []string{"--ttl", "1h"}); err == nil || !strings.Contains(err.Error(), "preview id") {
		t.Fatalf("expected missing --id error on extend, got %v", err)
	}
	if err := cmdExtend(ctx, []string{"--id", "pr-a", "--ttl", "0s"}); err == nil || !strings.Contains(err.Error(), "--ttl") {
		t.Fatalf("expected non-positive --ttl error on extend, got %v", err)
	}
	if err := cmdLogs(ctx, []string{}); err == nil || !strings.Contains(err.Error(), "preview id") {
		t.Fatalf("expected missing --id error on logs, got %v", err)
	}
	if err := cmdLogs(ctx, []string{"--id", "pr-a", "--tail", "-1"}); err == nil || !strings.Contains(err.Error(), "--tail") {
		t.Fatalf("expected negative --tail error on logs, got %v", err)
	}
}

func TestCmdDiffJSONAndMarkdown(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	jsonOut, err := captureStdout(t, func() error {
		return cmdDiff(context.Background(), []string{
			"--id", "pr-diff",
			"--mode", "shard",
			"--source", srcDir,
			"--cert-issuer", "ClusterIssuer/staging-ca",
			"--enforce-psa-restricted",
			"--network-policy",
			"--json",
		})
	})
	if err != nil {
		t.Fatalf("cmdDiff --json failed: %v", err)
	}
	var plan report.DiffPlan
	if err := json.Unmarshal([]byte(jsonOut), &plan); err != nil {
		t.Fatalf("unmarshal diff JSON %q: %v", jsonOut, err)
	}
	if plan.TLSMode != "cert-manager" || plan.CertIssuer != "ClusterIssuer/staging-ca" || !plan.EnforcePSARestricted || !plan.NetworkPolicy || !plan.GuardrailPassed || len(plan.Members) == 0 {
		t.Fatalf("unexpected diff plan: %+v", plan)
	}

	mdOut, err := captureStdout(t, func() error {
		return cmdDiff(context.Background(), []string{
			"--id", "pr-diff",
			"--mode", "shard",
			"--source", srcDir,
			"--markdown",
		})
	})
	if err != nil {
		t.Fatalf("cmdDiff --markdown failed: %v", err)
	}
	if !strings.Contains(mdOut, "Diff Plan `pr-diff`") || !strings.Contains(mdOut, "self-signed") {
		t.Fatalf("unexpected diff markdown:\n%s", mdOut)
	}
}

func TestCmdInitAndCompletion(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdInit([]string{"--source", srcDir, "--out", "-"})
	})
	if err != nil {
		t.Fatalf("cmdInit --out - failed: %v", err)
	}
	if !strings.Contains(out, "baseGroup: workloads.example.io") || !strings.Contains(out, "schemas/apislice.schema.json") {
		t.Fatalf("unexpected cmdInit output:\n%s", out)
	}

	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := captureStdout(t, func() error {
			return cmdCompletion([]string{shell})
		})
		if err != nil || !strings.Contains(script, "doctor") || !strings.Contains(script, "extend") || !strings.Contains(script, "logs") || !strings.Contains(script, "completion") {
			t.Fatalf("cmdCompletion %s failed: err=%v out=%s", shell, err, script)
		}
		for _, wantFlag := range []string{"enforce-psa-restricted", "network-policy", "events", "ttl", "tail", "platform-namespace"} {
			if !strings.Contains(script, wantFlag) {
				t.Fatalf("cmdCompletion %s missing flag %q:\n%s", shell, wantFlag, script)
			}
		}
		if shell == "fish" {
			if !strings.Contains(script, "__fish_seen_subcommand_from diff' -l 'platform-namespace'") {
				t.Fatalf("fish completion for diff missing --platform-namespace:\n%s", script)
			}
		} else if idx := strings.Index(script, "diff)"); idx < 0 || !strings.Contains(script[idx:strings.Index(script[idx:], ";;")+idx], "--platform-namespace") {
			t.Fatalf("%s completion for diff missing --platform-namespace:\n%s", shell, script)
		}
	}
	if err := cmdCompletion([]string{"powershell"}); err == nil {
		t.Fatal("expected unsupported shell error")
	}
	zshScript, err := captureStdout(t, func() error {
		return cmdCompletion([]string{"zsh"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, wantFlag := range []string{"--push", "--build", "--from-previewslice", "--direct"} {
		if !strings.Contains(zshScript, wantFlag) {
			t.Fatalf("zsh completion missing flag %q", wantFlag)
		}
	}
}

func TestStatusFromPreviewSlice(t *testing.T) {
	ps := &platformv1alpha1.PreviewSlice{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-ps", Namespace: "apislice-system"},
		Spec: platformv1alpha1.PreviewSliceSpec{
			PreviewID:   "pr-ps",
			Mode:        "group",
			BaseGroup:   "widgets.example.io",
			TargetGroup: "pr-ps.widgets.example.io",
			Image:       "ghcr.io/org/widget:pr-ps",
			TTL:         "12h",
			CRDs: []platformv1alpha1.PreviewSliceCRD{
				{Kind: "Widget", Plural: "widgets", Versions: []string{"v1alpha1"}, StorageVersion: "v1alpha1"},
			},
		},
		Status: platformv1alpha1.PreviewSliceStatus{
			Phase:                    "Ready",
			ApplySetID:               "applyset-test",
			TargetGroup:              "pr-ps.widgets.example.io",
			SystemNamespace:          "as-pr-ps-system",
			TenantNamespaces:         []string{"as-pr-ps-team-alpha"},
			ManagedRuntimeNamespaces: []string{"as-pr-ps-rt-1"},
			LiveCRCount:              2,
		},
	}
	rep := statusFromPreviewSlice(ps)
	if rep.Record.PreviewID != "pr-ps" || rep.Record.SystemNamespace != "as-pr-ps-system" || rep.LiveCRCount != 2 || len(rep.ManagedRuntimeNamespaces) != 1 {
		t.Fatalf("unexpected StatusReport from PreviewSlice: %+v (rec=%+v)", rep, rep.Record)
	}
	md := report.FormatStatusMarkdown(rep)
	if !strings.Contains(md, "<!-- apislice-status:pr-ps -->") || !strings.Contains(md, "as-pr-ps-rt-1") {
		t.Fatalf("unexpected markdown from PreviewSlice status:\n%s", md)
	}
	// When Status.TargetGroup is empty, CRD name must fall back to Spec.TargetGroup (never "widgets.").
	ps.Status.TargetGroup = ""
	ps.Spec.APIProxy = &platformv1alpha1.PreviewSliceAPIProxy{Enabled: true, Image: "ghcr.io/sh05/kube-apislice:v0.1.0", RewriteNamespaces: true}
	repFallback := statusFromPreviewSlice(ps)
	if repFallback.Record.CRDs[0].Name != "widgets.pr-ps.widgets.example.io" {
		t.Fatalf("expected fallback CRD name widgets.pr-ps.widgets.example.io, got %q", repFallback.Record.CRDs[0].Name)
	}
	if repFallback.Record.APIProxy == nil || !repFallback.Record.APIProxy.Enabled || repFallback.Record.APIProxy.Port != config.DefaultProxyPort {
		t.Fatalf("expected APIProxy populated with default port, got %+v", repFallback.Record.APIProxy)
	}
}

func TestCmdRenderGroupModePassesResidualAudit(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	cgPath, err := filepath.Abs(filepath.Join("..", "..", "bin", "controller-gen"))
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-grp",
			"--mode", "group",
			"--source", srcDir,
			"--controller-gen", cgPath,
			"--emit-cr",
			"--out", outDir,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender --mode group failed (expected ResidualAudit to pass): %v", err)
	}
	depBytes, err := os.ReadFile(filepath.Join(outDir, "manifests", "40-deployment.yaml"))
	if err != nil {
		t.Fatalf("read rendered 40-deployment.yaml: %v", err)
	}
	depStr := string(depBytes)
	if strings.Contains(depStr, "APISLICE_BASE_GROUP") {
		t.Fatalf("40-deployment.yaml must not inject APISLICE_BASE_GROUP:\n%s", depStr)
	}
	if !strings.Contains(depStr, "APISLICE_TARGET_GROUP") {
		t.Fatalf("40-deployment.yaml missing APISLICE_TARGET_GROUP:\n%s", depStr)
	}
}

func TestCmdInjectProxyAndCompletion(t *testing.T) {
	inFile := filepath.Join(t.TempDir(), "main.yaml")
	outFile := filepath.Join(t.TempDir(), "injected.yaml")
	input := `apiVersion: apps/v1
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
`
	if err := os.WriteFile(inFile, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdInjectProxy([]string{
		"--input", inFile,
		"--output", outFile,
		"--namespace", "vanilla-system",
		"--group", "widgets.example.io",
		"--proxy-image", "example.local/apislice:e2e",
	}); err != nil {
		t.Fatalf("cmdInjectProxy failed: %v", err)
	}
	outBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(outBytes), config.ProxySidecarName) || !strings.Contains(string(outBytes), "--mode=main") {
		t.Fatalf("unexpected inject-proxy output:\n%s", outBytes)
	}
	zshScript, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"apiproxy", "inject-proxy", "--api-proxy", "--proxy-image"} {
		if !strings.Contains(zshScript, want) {
			t.Fatalf("zsh completion missing %q", want)
		}
	}
}

func TestCmdRenderVanillaOperatorGroupAndShard(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "vanilla-operator"))
	if err != nil {
		t.Fatal(err)
	}
	cgPath, err := filepath.Abs(filepath.Join("..", "..", "bin", "controller-gen"))
	if err != nil {
		t.Fatal(err)
	}

	groupOut := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-vang",
			"--mode", "group",
			"--source", srcDir,
			"--controller-gen", cgPath,
			"--out", groupOut,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender vanilla group failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(groupOut, "manifests", "21-secret-apiproxy-tls.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected no proxy TLS Secret in group mode, stat err=%v", err)
	}
	grpDep, err := os.ReadFile(filepath.Join(groupOut, "manifests", "40-deployment.yaml"))
	if err != nil {
		t.Fatalf("read group 40-deployment.yaml: %v", err)
	}
	if strings.Contains(string(grpDep), config.ProxySidecarName) {
		t.Fatalf("expected zero %s sidecar overhead in group mode:\n%s", config.ProxySidecarName, grpDep)
	}

	shardOut := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-vans",
			"--mode", "shard",
			"--source", srcDir,
			"--proxy-image", "example.local/apislice:e2e",
			"--out", shardOut,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender vanilla shard failed: %v", err)
	}
	for _, f := range []string{"21-secret-apiproxy-tls.yaml", "22-configmap-apiproxy-ca.yaml"} {
		if _, err := os.Stat(filepath.Join(shardOut, "manifests", f)); err != nil {
			t.Fatalf("expected %s in shard mode: %v", f, err)
		}
	}
	shardDep, err := os.ReadFile(filepath.Join(shardOut, "manifests", "40-deployment.yaml"))
	if err != nil {
		t.Fatalf("read shard 40-deployment.yaml: %v", err)
	}
	if !strings.Contains(string(shardDep), config.ProxySidecarName) || !strings.Contains(string(shardDep), "--mode=shard") {
		t.Fatalf("expected %s native sidecar in shard mode 40-deployment.yaml:\n%s", config.ProxySidecarName, shardDep)
	}
}

func TestCmdRenderManifestOnlyAndTransformCR(t *testing.T) {
	contractDir := t.TempDir()
	manifestDir := t.TempDir()
	overlayDir := filepath.Join(manifestDir, "overlay")
	if err := os.MkdirAll(overlayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	contract := `apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: mo-op
rewriteStrategy: manifest-only
baseGroup: apps.spoke.example.io
crds:
  - kind: SpokeApp
    plural: spokeapps
    versions: [v1alpha1]
  - group: net.spoke.example.io
    kind: SpokeRoute
    plural: spokeroutes
    versions: [v1alpha1]
kustomize:
  overlay: overlay
`
	if err := os.WriteFile(filepath.Join(contractDir, "apislice.yaml"), []byte(contract), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlayDir, "kustomization.yaml"), []byte("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - all.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	allYAML := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeapps.apps.spoke.example.io
spec:
  group: apps.spoke.example.io
  names:
    kind: SpokeApp
    plural: spokeapps
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: spokeroutes.net.spoke.example.io
spec:
  group: net.spoke.example.io
  names:
    kind: SpokeRoute
    plural: spokeroutes
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: manager-role
rules:
  - apiGroups: ["apps.spoke.example.io"]
    resources: ["spokeapps"]
    verbs: ["get", "list"]
  - apiGroups: ["net.spoke.example.io"]
    resources: ["spokeroutes"]
    verbs: ["get", "list"]
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app-operator
spec:
  template:
    spec:
      containers:
        - name: manager
          image: example.local/mo:v1
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: wh
webhooks:
  - name: vspokeapp.apps.spoke.example.io
    admissionReviewVersions: ["v1"]
    clientConfig:
      service:
        name: app-operator-webhook
        namespace: sys
        path: /validate-apps-spoke-example-io-v1alpha1-spokeapp
    rules:
      - apiGroups: ["apps.spoke.example.io"]
        apiVersions: ["v1alpha1"]
        operations: ["CREATE"]
        resources: ["spokeapps"]
    sideEffects: None
`
	if err := os.WriteFile(filepath.Join(overlayDir, "all.yaml"), []byte(allYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	_, err := captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-mo",
			"--source", contractDir,
			"--manifest-source", manifestDir,
			"--image", "example.local/mo:v1",
			"--out", outDir,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender manifest-only failed: %v", err)
	}
	depBytes, err := os.ReadFile(filepath.Join(outDir, "manifests", "40-deployment.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(depBytes), "APISLICE_TARGET_GROUPS") || !strings.Contains(string(depBytes), "pr-mo.apps.spoke.example.io,pr-mo.net.spoke.example.io") {
		t.Fatalf("expected APISLICE_TARGET_GROUPS in rendered deployment:\n%s", depBytes)
	}

	// --build must be rejected for manifest-only.
	errBuild := cmdRender(context.Background(), []string{
		"--id", "pr-mo",
		"--source", contractDir,
		"--manifest-source", manifestDir,
		"--build",
		"--out", t.TempDir(),
	})
	if errBuild == nil || !strings.Contains(errBuild.Error(), "--build is not supported") {
		t.Fatalf("expected --build rejection for manifest-only, got: %v", errBuild)
	}

	// cmdDoctor passes without controller-gen for manifest-only.
	docOut, docErr := captureStdout(t, func() error {
		return cmdDoctor(context.Background(), []string{"--source", contractDir, "--json"})
	})
	if docErr != nil || !strings.Contains(docOut, "manifest-only") {
		t.Fatalf("expected doctor OK for manifest-only, err=%v out=%s", docErr, docOut)
	}

	// cmdTransformCR works cleanly with --source and --prefix-namespaces.
	inCR := filepath.Join(t.TempDir(), "cr.yaml")
	if err := os.WriteFile(inCR, []byte("apiVersion: net.spoke.example.io/v1alpha1\nkind: SpokeRoute\nmetadata:\n  name: r1\n  namespace: team-alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	txOut, err := captureStdout(t, func() error {
		return cmdTransformCR([]string{
			"--id", "pr-mo",
			"--source", contractDir,
			"--prefix-namespaces",
			"--input", inCR,
		})
	})
	if err != nil {
		t.Fatalf("cmdTransformCR failed: %v", err)
	}
	if !strings.Contains(txOut, "apiVersion: pr-mo.net.spoke.example.io/v1alpha1") || !strings.Contains(txOut, "namespace: as-pr-mo-team-alpha") {
		t.Fatalf("unexpected cmdTransformCR output:\n%s", txOut)
	}

	// Completion includes transform-cr, --rewrite-strategy, and --manifest-source.
	zshOut, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"transform-cr", "--rewrite-strategy", "--manifest-source"} {
		if !strings.Contains(zshOut, want) {
			t.Fatalf("zsh completion missing %q", want)
		}
	}
}
