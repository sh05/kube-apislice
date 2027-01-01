package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadTargetConfigMultiCRDAndLegacyFallback(t *testing.T) {
	t.Run("apislice.yaml multi-CRD", func(t *testing.T) {
		dir := t.TempDir()
		content := `apiVersion: apislice.sh05.dev/v1alpha1
kind: SliceConfig
name: demo-operator
baseGroup: workloads.example.io
crds:
  - kind: AppWorkload
    plural: appworkloads
    versions: [v1alpha1, v1beta1]
    storageVersion: v1beta1
    conversion: true
  - kind: AppRoute
    plural: approutes
    versions: [v1alpha1]
kustomize:
  overlay: config/apislice
goReferenceFiles:
  - api/...
  - internal/...
manifestDirs:
  - config
apiDiffPaths:
  - api/
  - config/crd/
  - apislice.yaml
`
		if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadTargetConfig(dir)
		if err != nil {
			t.Fatalf("LoadTargetConfig: %v", err)
		}
		if len(cfg.CRDs) != 2 {
			t.Fatalf("expected 2 CRDs, got %d", len(cfg.CRDs))
		}
		if cfg.CRDs[0].StorageVersion != "v1beta1" || !cfg.CRDs[0].Conversion {
			t.Fatalf("unexpected primary CRD: %+v", cfg.CRDs[0])
		}
		if cfg.CRDs[1].EffectiveStorageVersion() != "v1alpha1" {
			t.Fatalf("expected default storageVersion v1alpha1, got %q", cfg.CRDs[1].EffectiveStorageVersion())
		}
		if cfg.KustomizeOverlay() != filepath.Join("config", "apislice") {
			t.Fatalf("unexpected overlay: %s", cfg.KustomizeOverlay())
		}
		if got := strings.Join(cfg.AllPlurals(), ","); got != "appworkloads,approutes" {
			t.Fatalf("unexpected plurals: %s", got)
		}
		if defOp := cfg.EffectiveOperator(); defOp.DeploymentName != OperatorDeploymentName || defOp.WebhookServiceName != WebhookServiceName {
			t.Fatalf("unexpected default operator config: %+v", defOp)
		}
	})

	t.Run("custom operator names and extraAllowedResources", func(t *testing.T) {
		dir := t.TempDir()
		content := `name: custom-op
baseGroup: workloads.example.io
crds:
  - kind: AppWorkload
    plural: appworkloads
    versions: [v1alpha1]
operator:
  serviceAccountName: custom-sa
  deploymentName: custom-ctrl
  webhookServiceName: custom-wh
  webhookTLSSecretName: custom-tls
extraAllowedResources:
  - apiGroup: networking.k8s.io
    resources: [ingresses]
goReferenceFiles: [api/...]
manifestDirs: [config]
`
		if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadTargetConfig(dir)
		if err != nil {
			t.Fatalf("LoadTargetConfig: %v", err)
		}
		op := cfg.EffectiveOperator()
		if op.ServiceAccountName != "custom-sa" || op.DeploymentName != "custom-ctrl" || op.WebhookServiceName != "custom-wh" || op.WebhookTLSSecretName != "custom-tls" {
			t.Fatalf("unexpected custom operator config: %+v", op)
		}
		if len(cfg.ExtraAllowedResources) != 1 || cfg.ExtraAllowedResources[0].APIGroup != "networking.k8s.io" {
			t.Fatalf("unexpected extraAllowedResources: %+v", cfg.ExtraAllowedResources)
		}
	})

	t.Run("legacy preview-target.yaml fallback", func(t *testing.T) {
		dir := t.TempDir()
		content := `name: legacy-operator
baseGroup: workloads.example.io
version: v1alpha1
kind: AppWorkload
plural: appworkloads
goReferenceFiles:
  - api/v1alpha1/groupversion_info.go
manifestDirs:
  - config/crd/bases
`
		if err := os.WriteFile(filepath.Join(dir, LegacyTargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadTargetConfig(dir)
		if err != nil {
			t.Fatalf("LoadTargetConfig legacy: %v", err)
		}
		if len(cfg.CRDs) != 1 || cfg.CRDs[0].Kind != "AppWorkload" || cfg.CRDs[0].Plural != "appworkloads" {
			t.Fatalf("unexpected normalized legacy CRDs: %+v", cfg.CRDs)
		}
	})

	t.Run("invalid duplicate plural and bad storageVersion", func(t *testing.T) {
		dir := t.TempDir()
		content := `name: bad
baseGroup: workloads.example.io
crds:
  - kind: A
    plural: things
    versions: [v1alpha1]
    storageVersion: v1beta1
  - kind: B
    plural: things
    versions: [v1alpha1]
goReferenceFiles: [api/...]
manifestDirs: [config]
`
		if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadTargetConfig(dir)
		if err == nil || !strings.Contains(err.Error(), "duplicated") || !strings.Contains(err.Error(), "storageVersion") {
			t.Fatalf("expected duplicate plural and storageVersion errors, got: %v", err)
		}
	})
}

func TestResolveMode(t *testing.T) {
	ctx := t.Context()
	target := &TargetConfig{APIDiffPaths: []string{"api/", "config/crd/"}}

	t.Run("explicit modes", func(t *testing.T) {
		m, _, _, err := ResolveMode(ctx, ModeShard, "", "", "", target)
		if err != nil || m != ModeShard {
			t.Fatalf("expected shard, got %q err=%v", m, err)
		}
		m, _, _, err = ResolveMode(ctx, ModeGroup, "", "", "", target)
		if err != nil || m != ModeGroup {
			t.Fatalf("expected group, got %q err=%v", m, err)
		}
	})

	t.Run("auto default safe fallback to group", func(t *testing.T) {
		m, reason, _, err := ResolveMode(ctx, ModeAuto, "", "", "", target)
		if err != nil || m != ModeGroup || !strings.Contains(reason, "defaulting safely") {
			t.Fatalf("expected safe group fallback, got mode=%q reason=%q err=%v", m, reason, err)
		}
	})

	t.Run("auto vs base-source", func(t *testing.T) {
		base := t.TempDir()
		same := t.TempDir()
		changed := t.TempDir()

		write := func(root, rel, data string) {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		write(base, "api/v1alpha1/types.go", "package v1alpha1\n// v1\n")
		write(base, "internal/controller/c.go", "package controller\n// v1\n")

		write(same, "api/v1alpha1/types.go", "package v1alpha1\n// v1\n")
		write(same, "internal/controller/c.go", "package controller\n// logic change only\n")

		write(changed, "api/v1alpha1/types.go", "package v1alpha1\n// v2 schema\n")
		write(changed, "internal/controller/c.go", "package controller\n// v1\n")

		m, _, files, err := ResolveMode(ctx, ModeAuto, same, base, "", target)
		if err != nil || m != ModeShard || len(files) != 0 {
			t.Fatalf("expected shard when only internal/ changed, got mode=%q files=%v err=%v", m, files, err)
		}
		m, _, files, err = ResolveMode(ctx, ModeAuto, changed, base, "", target)
		if err != nil || m != ModeGroup || len(files) != 1 || files[0] != "api/v1alpha1/types.go" {
			t.Fatalf("expected group when api/ changed, got mode=%q files=%v err=%v", m, files, err)
		}
	})

	t.Run("auto vs base-ref git", func(t *testing.T) {
		repo := t.TempDir()
		run := func(args ...string) {
			cmd := exec.Command("git", args...)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
			}
		}
		if err := os.MkdirAll(filepath.Join(repo, "api", "v1alpha1"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "internal"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "api", "v1alpha1", "types.go"), []byte("package v1alpha1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "internal", "ctrl.go"), []byte("package internal\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run("init")
		run("add", ".")
		run("commit", "-m", "base")

		if err := os.WriteFile(filepath.Join(repo, "internal", "ctrl.go"), []byte("package internal\n// changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		m, _, _, err := ResolveMode(ctx, ModeAuto, repo, "", "HEAD", target)
		if err != nil || m != ModeShard {
			t.Fatalf("expected shard for internal-only git diff, got mode=%q err=%v", m, err)
		}

		if err := os.WriteFile(filepath.Join(repo, "api", "v1alpha1", "new_types.go"), []byte("package v1alpha1\n// new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		m, _, files, err := ResolveMode(ctx, ModeAuto, repo, "", "HEAD", target)
		if err != nil || m != ModeGroup || len(files) != 1 {
			t.Fatalf("expected group for untracked api/ file, got mode=%q files=%v err=%v", m, files, err)
		}
	})
}

func TestParseAndValidateCertIssuerFlag(t *testing.T) {
	if ref, err := ParseCertIssuerFlag(""); err != nil || ref != nil {
		t.Fatalf("expected nil for empty flag, got ref=%+v err=%v", ref, err)
	}
	ref, err := ParseCertIssuerFlag("selfsigned-ca")
	if err != nil {
		t.Fatalf("ParseCertIssuerFlag bare name: %v", err)
	}
	if ref.Kind != "ClusterIssuer" || ref.Name != "selfsigned-ca" || ref.Group != "cert-manager.io" || ref.String() != "ClusterIssuer/selfsigned-ca" {
		t.Fatalf("unexpected bare ClusterIssuer ref: %+v", ref)
	}
	for _, bad := range []string{"Issuer/ns-ca", "issuer/ns-ca", "Secret/foo", "a/b/c", "ClusterIssuer/", "ClusterIssuer/INVALID_NAME", "ClusterIssuer/-bad"} {
		if _, err := ParseCertIssuerFlag(bad); err == nil {
			t.Fatalf("expected error for invalid cert-issuer %q", bad)
		}
	}
	if err := ValidateCertIssuerRef(nil); err == nil {
		t.Fatal("expected error for nil CertIssuerRef")
	}
	if err := ValidateCertIssuerRef(&CertIssuerRef{Name: "ok", Kind: "Issuer", Group: "cert-manager.io"}); err == nil {
		t.Fatal("expected error for namespaced Issuer")
	}
	if err := ValidateCertIssuerRef(&CertIssuerRef{Name: "ok", Kind: "ClusterIssuer", Group: "bad group"}); err == nil {
		t.Fatal("expected error for whitespace in group")
	}
}

func TestParseAllowedExtraResourcesFlag(t *testing.T) {
	if rules, err := ParseAllowedExtraResourcesFlag(""); err != nil || len(rules) != 0 {
		t.Fatalf("expected empty rules, got rules=%+v err=%v", rules, err)
	}
	rules, err := ParseAllowedExtraResourcesFlag("batch:jobs, networking.k8s.io:ingresses, batch:cronjobs, batch:jobs")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rules) != 2 || rules[0].APIGroup != "batch" || len(rules[0].Resources) != 2 || rules[1].APIGroup != "networking.k8s.io" {
		t.Fatalf("unexpected parsed rules: %+v", rules)
	}
	for _, bad := range []string{"jobs", "batch:", "batch: bad res"} {
		if _, err := ParseAllowedExtraResourcesFlag(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestDefaultModeAndValidateOperatorConfig(t *testing.T) {
	dir := t.TempDir()
	content := `name: vanilla-op
baseGroup: widgets.example.io
crds:
  - kind: Widget
    plural: widgets
    versions: [v1alpha1]
operator:
  args: ["--leader-elect=false"]
  webhookCertDir: /tmp/certs
  webhookPort: 9443
  healthPort: 8081
  extraNamespaceLabels:
    env: staging
  extraPodLabels:
    team: platform
goReferenceFiles: [api/...]
manifestDirs: [config]
`
	if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTargetConfig(dir)
	if err != nil {
		t.Fatalf("LoadTargetConfig: %v", err)
	}
	if got := cfg.EffectiveDefaultMode(); got != ModeGroup {
		t.Fatalf("expected defaultMode fallback to group, got %q", got)
	}
	if cg := cfg.EffectiveControllerGen(); cg.RBACRoleName != "manager-role" {
		t.Fatalf("expected default rbacRoleName manager-role, got %q", cg.RBACRoleName)
	}
	op := cfg.EffectiveOperator()
	if op.WebhookCertDir != "/tmp/certs" || op.WebhookPort != 9443 || op.HealthPort != 8081 || len(op.Args) != 1 {
		t.Fatalf("unexpected effective operator: %+v", op)
	}

	for _, tc := range []struct {
		name string
		op   *OperatorConfig
		want string
	}{
		{"relative certDir", &OperatorConfig{WebhookCertDir: "tmp/certs"}, "absolute path"},
		{"traversal certDir", &OperatorConfig{WebhookCertDir: "/tmp/../etc"}, "without '..'"},
		{"negative port", &OperatorConfig{WebhookPort: -1}, "webhookPort"},
		{"overflow health port", &OperatorConfig{HealthPort: 70000}, "healthPort"},
		{"reserved ns apislice", &OperatorConfig{ExtraNamespaceLabels: map[string]string{"apislice.sh05.dev/preview-id": "spoof"}}, "reserved prefix"},
		{"reserved ns applyset", &OperatorConfig{ExtraNamespaceLabels: map[string]string{"applyset.kubernetes.io/part-of": "spoof"}}, "reserved prefix"},
		{"reserved ns psa", &OperatorConfig{ExtraNamespaceLabels: map[string]string{"pod-security.kubernetes.io/enforce": "privileged"}}, "reserved prefix"},
		{"reserved pod label", &OperatorConfig{ExtraPodLabels: map[string]string{"apislice.sh05.dev/preview-id": "spoof"}}, "reserved prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateOperatorConfig(tc.op)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestAllowedProxyImagesAndResolveSliceConfig(t *testing.T) {
	prefixes := ParseAllowedProxyImagesFlag("ghcr.io/my-org/, example.local/apislice:")
	if len(prefixes) != 2 {
		t.Fatalf("expected 2 prefixes, got %v", prefixes)
	}
	if err := ValidateProxyImageAllowed("", "ghcr.io/sh05/kube-apislice:v0.1.0", prefixes); err != nil {
		t.Fatalf("empty requested image should be allowed: %v", err)
	}
	if err := ValidateProxyImageAllowed("ghcr.io/sh05/kube-apislice:v0.1.0", "ghcr.io/sh05/kube-apislice:v0.1.0", prefixes); err != nil {
		t.Fatalf("matching default image should be allowed: %v", err)
	}
	if err := ValidateProxyImageAllowed("ghcr.io/my-org/proxy:v1", "ghcr.io/sh05/kube-apislice:v0.1.0", prefixes); err != nil {
		t.Fatalf("matching prefix should be allowed: %v", err)
	}
	if err := ValidateProxyImageAllowed("evil.example.com/proxy:latest", "ghcr.io/sh05/kube-apislice:v0.1.0", prefixes); err == nil {
		t.Fatal("expected unapproved proxy image rejected")
	}

	// Empty allowlist falls back to rejecting anything other than defaultImg.
	if err := ValidateProxyImageAllowed("ghcr.io/other/proxy:v1", "ghcr.io/sh05/kube-apislice:v0.1.0", nil); err == nil {
		t.Fatal("expected unapproved image rejected when allowlist empty")
	}

	t.Setenv("APISLICE_NAMESPACE", "env-apislice")
	if got := ResolvePlatformNamespace(""); got != "env-apislice" {
		t.Fatalf("expected APISLICE_NAMESPACE env-apislice, got %q", got)
	}
	if got := ResolvePlatformNamespace("flag-apislice"); got != "flag-apislice" {
		t.Fatalf("expected override flag-apislice, got %q", got)
	}

	target := &TargetConfig{
		Name:      "demo",
		BaseGroup: "widgets.example.io",
		CRDs:      []CRDConfig{{Kind: "Widget", Plural: "widgets", Versions: []string{"v1alpha1"}}},
	}
	resolved, err := ResolveSliceConfig(t.Context(), ResolveSliceConfigInput{
		PreviewID:         "pr-res",
		Target:            target,
		RequestedMode:     ModeShard,
		TTL:               "12h",
		DefaultProxyImage: "ghcr.io/sh05/kube-apislice:v0.1.0",
	})
	if err != nil {
		t.Fatalf("ResolveSliceConfig failed: %v", err)
	}
	if resolved.TargetGroup != "widgets.example.io" || resolved.SystemNamespace != "as-pr-res-system" || resolved.PlatformNamespace != "env-apislice" || resolved.ExplicitAPIProxyImage != "" || resolved.APIProxy.Image != "ghcr.io/sh05/kube-apislice:v0.1.0" {
		t.Fatalf("unexpected ResolvedSliceConfig: %+v", resolved)
	}
}

func TestMultiGroupTargetConfigAndGroupMap(t *testing.T) {
	t.Run("same plural across distinct groups allowed", func(t *testing.T) {
		dir := t.TempDir()
		content := `name: multi-op
baseGroup: apps.example.io
crds:
  - kind: Item
    plural: items
    versions: [v1alpha1]
  - group: sub.apps.example.io
    kind: SubItem
    plural: items
    versions: [v1alpha1]
goReferenceFiles: [api/...]
manifestDirs: [config]
`
		if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadTargetConfig(dir)
		if err != nil {
			t.Fatalf("expected multi-group same-plural config to be valid, got: %v", err)
		}
		if got := strings.Join(cfg.AllBaseGroups(), ","); got != "apps.example.io,sub.apps.example.io" {
			t.Fatalf("unexpected AllBaseGroups: %s", got)
		}
		gm := cfg.GroupMap("pr-mg", ModeGroup)
		if gm.TargetGroupFor("apps.example.io") != "pr-mg.apps.example.io" || gm.TargetGroupFor("sub.apps.example.io") != "pr-mg.sub.apps.example.io" {
			t.Fatalf("unexpected GroupMap targets: %+v", gm.Pairs())
		}
		pairsLF := gm.PairsLongestFirst()
		if len(pairsLF) != 2 || pairsLF[0].BaseGroup != "sub.apps.example.io" {
			t.Fatalf("expected longest-first pair order, got: %+v", pairsLF)
		}
		if _, ok := cfg.FindCRDByGroupAndPlural("sub.apps.example.io", "items"); !ok {
			t.Fatal("FindCRDByGroupAndPlural failed for secondary group")
		}
		if gm.BaseGroupsCSV() != "apps.example.io,sub.apps.example.io" ||
			gm.TargetGroupsCSV() != "pr-mg.apps.example.io,pr-mg.sub.apps.example.io" ||
			gm.MapString() != "apps.example.io=pr-mg.apps.example.io,sub.apps.example.io=pr-mg.sub.apps.example.io" {
			t.Fatalf("unexpected CSV/MapString outputs: base=%q target=%q map=%q", gm.BaseGroupsCSV(), gm.TargetGroupsCSV(), gm.MapString())
		}
		bg, ok := gm.BaseGroupFor("pr-mg.sub.apps.example.io")
		if !ok || bg != "sub.apps.example.io" {
			t.Fatalf("unexpected BaseGroupFor result: bg=%q ok=%v", bg, ok)
		}
	})

	t.Run("duplicate (group, plural) and invalid crd.group rejected", func(t *testing.T) {
		dir := t.TempDir()
		content := `name: bad-mg
baseGroup: apps.example.io
crds:
  - group: net.example.io
    kind: A
    plural: routes
    versions: [v1alpha1]
  - group: net.example.io
    kind: B
    plural: routes
    versions: [v1alpha1]
  - group: INVALID_GROUP
    kind: C
    plural: cs
    versions: [v1alpha1]
goReferenceFiles: [api/...]
manifestDirs: [config]
`
		if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadTargetConfig(dir)
		if err == nil || !strings.Contains(err.Error(), "duplicated") || !strings.Contains(err.Error(), "DNS-1123 subdomain") {
			t.Fatalf("expected duplicate (group,plural) and invalid group errors, got: %v", err)
		}
	})
}

func TestManifestOnlyConfigAndResolveSliceConfig(t *testing.T) {
	dir := t.TempDir()
	content := `name: manifest-only-op
rewriteStrategy: manifest-only
manifestSource: ../manifests
baseGroup: apps.spoke.example.io
crds:
  - kind: SpokeApp
    plural: spokeapps
    versions: [v1alpha1]
`
	if err := os.WriteFile(filepath.Join(dir, TargetConfigFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTargetConfig(dir)
	if err != nil {
		t.Fatalf("expected manifest-only config without goReferenceFiles/manifestDirs to be valid, got: %v", err)
	}
	if cfg.EffectiveRewriteStrategy() != RewriteStrategyManifestOnly {
		t.Fatalf("expected manifest-only, got %q", cfg.EffectiveRewriteStrategy())
	}
	resolved, err := ResolveSliceConfig(t.Context(), ResolveSliceConfigInput{
		PreviewID:     "pr-mo",
		Target:        cfg,
		SourceDir:     dir,
		RequestedMode: ModeGroup,
	})
	if err != nil {
		t.Fatalf("ResolveSliceConfig: %v", err)
	}
	wantManifestDir := filepath.Join(dir, "..", "manifests")
	if resolved.ManifestSourceDir != filepath.Clean(wantManifestDir) || resolved.RewriteStrategy != RewriteStrategyManifestOnly {
		t.Fatalf("unexpected resolved manifest source/strategy: dir=%q strategy=%q", resolved.ManifestSourceDir, resolved.RewriteStrategy)
	}
	bad := *cfg
	bad.RewriteStrategy = "bogus"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "rewriteStrategy") {
		t.Fatalf("expected invalid rewriteStrategy error, got: %v", err)
	}
}

func TestParseAllowedExtraResourcesFlagReadOnly(t *testing.T) {
	got, err := ParseAllowedExtraResourcesFlag("batch:jobs,storage.k8s.io:storageclasses:readonly,:nodes:READONLY,batch:cronjobs,storage.k8s.io:storageclasses:readonly")
	if err != nil {
		t.Fatalf("ParseAllowedExtraResourcesFlag: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 grouped rules, got %d: %+v", len(got), got)
	}
	if got[0].APIGroup != "batch" || got[0].ReadOnly || strings.Join(got[0].Resources, ",") != "jobs,cronjobs" {
		t.Fatalf("unexpected rule[0]: %+v", got[0])
	}
	if got[1].APIGroup != "storage.k8s.io" || !got[1].ReadOnly || strings.Join(got[1].Resources, ",") != "storageclasses" {
		t.Fatalf("unexpected rule[1]: %+v", got[1])
	}
	if got[2].APIGroup != "" || !got[2].ReadOnly || strings.Join(got[2].Resources, ",") != "nodes" {
		t.Fatalf("unexpected rule[2]: %+v", got[2])
	}

	for _, bad := range []string{"a:b:write", "a:b:c:d", "a:b:read only", "a::readonly", "single"} {
		if _, err := ParseAllowedExtraResourcesFlag(bad); err == nil {
			t.Fatalf("expected error for %q, got nil", bad)
		}
	}
}
