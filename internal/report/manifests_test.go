package report

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/manifest"
)

func TestGCCronJobAndWorkflowManifests(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// Validate deploy/platform/gc-cronjob.yaml.
	rawCJ, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "platform", "gc-cronjob.yaml"))
	if err != nil {
		t.Fatalf("read gc-cronjob.yaml: %v", err)
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rawCJ), 4096)
	foundCronJob := false
	foundSA := false
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode gc-cronjob.yaml: %v", err)
		}
		if m["kind"] == "ServiceAccount" {
			foundSA = true
		}
		if m["kind"] == "CronJob" {
			foundCronJob = true
			b, _ := yaml.Marshal(m)
			var cj batchv1.CronJob
			if err := yaml.Unmarshal(b, &cj); err != nil {
				t.Fatalf("unmarshal CronJob: %v", err)
			}
			podSpec := cj.Spec.JobTemplate.Spec.Template.Spec
			if podSpec.ServiceAccountName != "apislice-platform" {
				t.Fatalf("expected SA apislice-platform, got %q", podSpec.ServiceAccountName)
			}
			if podSpec.SecurityContext == nil || podSpec.SecurityContext.RunAsNonRoot == nil || !*podSpec.SecurityContext.RunAsNonRoot {
				t.Fatalf("CronJob must runAsNonRoot")
			}
			if len(podSpec.Containers) == 0 || podSpec.Containers[0].SecurityContext == nil ||
				podSpec.Containers[0].SecurityContext.ReadOnlyRootFilesystem == nil || !*podSpec.Containers[0].SecurityContext.ReadOnlyRootFilesystem {
				t.Fatalf("CronJob container must set readOnlyRootFilesystem=true")
			}
		}
	}
	if !foundSA || !foundCronJob {
		t.Fatalf("gc-cronjob.yaml missing expected objects: sa=%v cronjob=%v", foundSA, foundCronJob)
	}

	// Validate .github/workflows/apislice-preview.yaml parses cleanly and declares workflow_call.
	rawWF, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "apislice-preview.yaml"))
	if err != nil {
		t.Fatalf("read apislice-preview.yaml: %v", err)
	}
	var wf map[string]any
	if err := yaml.Unmarshal(rawWF, &wf); err != nil {
		t.Fatalf("parse apislice-preview.yaml: %v", err)
	}
	var onSection map[string]any
	if m, ok := wf["on"].(map[string]any); ok {
		onSection = m
	} else if m, ok := wf["true"].(map[string]any); ok {
		// YAML 1.1 parsers (including sigs.k8s.io/yaml) coerce bare key `on:` to boolean true.
		onSection = m
	} else {
		t.Fatalf("workflow missing 'on' map: %#v", wf)
	}
	if _, ok := onSection["workflow_call"]; !ok {
		t.Fatalf("workflow missing 'on.workflow_call'")
	}

	// Validate ci.yaml and release.yaml parse cleanly.
	for _, name := range []string{"ci.yaml", "release.yaml"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		if _, ok := doc["jobs"].(map[string]any); !ok {
			t.Fatalf("%s missing jobs map", name)
		}
	}
}

func TestOperatorManifests(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// Validate PreviewSlice CRD.
	rawCRD, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "operator", "crd", "platform.apislice.sh05.dev_previewslices.yaml"))
	if err != nil {
		t.Fatalf("read PreviewSlice CRD: %v", err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(rawCRD, &crd); err != nil {
		t.Fatalf("unmarshal PreviewSlice CRD: %v", err)
	}
	if crd.Name != "previewslices.platform.apislice.sh05.dev" || crd.Spec.Group != "platform.apislice.sh05.dev" || crd.Spec.Scope != apiextensionsv1.NamespaceScoped {
		t.Fatalf("unexpected PreviewSlice CRD metadata: name=%s group=%s scope=%s", crd.Name, crd.Spec.Group, crd.Spec.Scope)
	}

	// Validate deploy/operator/manager.yaml.
	rawMgr, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "operator", "manager.yaml"))
	if err != nil {
		t.Fatalf("read manager.yaml: %v", err)
	}
	mgrDec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rawMgr), 4096)
	var foundMgrSA, foundMgrCR, foundMgrDep bool
	for {
		var m map[string]any
		err := mgrDec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode manager.yaml: %v", err)
		}
		switch m["kind"] {
		case "ServiceAccount":
			foundMgrSA = true
		case "ClusterRole":
			foundMgrCR = true
		case "Deployment":
			foundMgrDep = true
			b, _ := yaml.Marshal(m)
			var dep appsv1.Deployment
			if err := yaml.Unmarshal(b, &dep); err != nil {
				t.Fatalf("unmarshal operator Deployment: %v", err)
			}
			ps := dep.Spec.Template.Spec
			if ps.ServiceAccountName != "apislice-platform" {
				t.Fatalf("operator Deployment must use SA apislice-platform, got %q", ps.ServiceAccountName)
			}
			if ps.SecurityContext == nil || ps.SecurityContext.RunAsNonRoot == nil || !*ps.SecurityContext.RunAsNonRoot {
				t.Fatalf("operator Deployment must set runAsNonRoot=true")
			}
			if len(ps.Containers) == 0 || ps.Containers[0].SecurityContext == nil ||
				ps.Containers[0].SecurityContext.ReadOnlyRootFilesystem == nil || !*ps.Containers[0].SecurityContext.ReadOnlyRootFilesystem {
				t.Fatalf("operator container must set readOnlyRootFilesystem=true")
			}
		}
	}
	if !foundMgrSA || !foundMgrCR || !foundMgrDep {
		t.Fatalf("manager.yaml missing expected objects: sa=%v cr=%v dep=%v", foundMgrSA, foundMgrCR, foundMgrDep)
	}
	if !strings.Contains(string(rawMgr), `"events.k8s.io"`) || !strings.Contains(string(rawMgr), `"networking.k8s.io"`) {
		t.Fatalf("manager.yaml ClusterRole must grant events.k8s.io and networking.k8s.io access")
	}

	// Validate deploy/operator/ci-submitter-rbac.yaml is strictly namespace-scoped to previewslices & configmaps.
	rawCI, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "operator", "ci-submitter-rbac.yaml"))
	if err != nil {
		t.Fatalf("read ci-submitter-rbac.yaml: %v", err)
	}
	ciDec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rawCI), 4096)
	var foundRole, foundBinding bool
	for {
		var m map[string]any
		err := ciDec.Decode(&m)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode ci-submitter-rbac.yaml: %v", err)
		}
		switch m["kind"] {
		case "ClusterRole", "ClusterRoleBinding":
			t.Fatalf("ci-submitter-rbac.yaml must not contain cluster-scoped %s", m["kind"])
		case "Role":
			foundRole = true
			b, _ := yaml.Marshal(m)
			var role rbacv1.Role
			if err := yaml.Unmarshal(b, &role); err != nil {
				t.Fatalf("unmarshal ci-submitter Role: %v", err)
			}
			if role.Namespace != "apislice-system" {
				t.Fatalf("ci-submitter Role must be in apislice-system, got %q", role.Namespace)
			}
			for _, rule := range role.Rules {
				for _, res := range rule.Resources {
					if res != "previewslices" && res != "configmaps" {
						t.Fatalf("ci-submitter Role grants unexpected resource %q", res)
					}
				}
			}
		case "RoleBinding":
			foundBinding = true
		}
	}
	if !foundRole || !foundBinding {
		t.Fatalf("ci-submitter-rbac.yaml missing expected objects: role=%v binding=%v", foundRole, foundBinding)
	}
}

func TestOSSSecurityAndRenovateConfigs(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// Validate .github/renovate.json structure and customManagers regexes against live files.
	rawRenovate, err := os.ReadFile(filepath.Join(repoRoot, ".github", "renovate.json"))
	if err != nil {
		t.Fatalf("read renovate.json: %v", err)
	}
	var renovateCfg struct {
		Schema                 string `json:"$schema"`
		OSVVulnerabilityAlerts bool   `json:"osvVulnerabilityAlerts"`
		MinimumReleaseAge      string `json:"minimumReleaseAge"`
		PackageRules           []any  `json:"packageRules"`
		CustomManagers         []struct {
			CustomType          string   `json:"customType"`
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(rawRenovate, &renovateCfg); err != nil {
		t.Fatalf("parse renovate.json: %v", err)
	}
	if renovateCfg.Schema == "" {
		t.Fatalf("renovate.json missing $schema")
	}
	if !renovateCfg.OSVVulnerabilityAlerts {
		t.Fatalf("renovate.json must enable osvVulnerabilityAlerts")
	}
	if strings.TrimSpace(renovateCfg.MinimumReleaseAge) == "" {
		t.Fatalf("renovate.json must set minimumReleaseAge")
	}
	if len(renovateCfg.PackageRules) == 0 {
		t.Fatalf("renovate.json must define packageRules")
	}
	if len(renovateCfg.CustomManagers) < 2 {
		t.Fatalf("renovate.json expected at least 2 customManagers, got %d", len(renovateCfg.CustomManagers))
	}

	makefileRaw, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	ciRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yaml"))
	if err != nil {
		t.Fatalf("read ci.yaml: %v", err)
	}
	fileContents := map[string]string{
		"Makefile":                   string(makefileRaw),
		".github/workflows/ci.yaml": string(ciRaw),
	}
	for i, cm := range renovateCfg.CustomManagers {
		if len(cm.MatchStrings) == 0 || len(cm.ManagerFilePatterns) == 0 {
			t.Fatalf("customManagers[%d] missing managerFilePatterns or matchStrings", i)
		}
		for _, rawPattern := range cm.MatchStrings {
			// Go's RE2 syntax uses (?P<name>...) while Renovate uses (?<name>...).
			goPattern := strings.ReplaceAll(rawPattern, "(?<", "(?P<")
			re, err := regexp.Compile(goPattern)
			if err != nil {
				t.Fatalf("customManagers[%d] invalid regex %q: %v", i, rawPattern, err)
			}
			matchedTarget := false
			for _, fpat := range cm.ManagerFilePatterns {
				fpatClean := strings.Trim(fpat, "/")
				fre, err := regexp.Compile(fpatClean)
				if err != nil {
					t.Fatalf("customManagers[%d] invalid file pattern %q: %v", i, fpat, err)
				}
				for relPath, content := range fileContents {
					if fre.MatchString(relPath) {
						if !re.MatchString(content) {
							t.Fatalf("customManagers[%d] regex %q did not match live %s", i, rawPattern, relPath)
						}
						matchedTarget = true
					}
				}
			}
			if !matchedTarget {
				t.Fatalf("customManagers[%d] did not match any checked live target file: %v", i, cm.ManagerFilePatterns)
			}
		}
	}

	// Validate all workflow YAML files parse cleanly and declare top-level permissions: {}.
	for _, name := range []string{"security.yaml", "ci.yaml", "release.yaml", "apislice-preview.yaml"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		permsRaw, ok := doc["permissions"]
		if !ok {
			t.Fatalf("%s missing top-level permissions: {}", name)
		}
		perms, ok := permsRaw.(map[string]any)
		if !ok || len(perms) != 0 {
			t.Fatalf("%s top-level permissions must be empty map {}, got %#v", name, permsRaw)
		}
		if name == "security.yaml" {
			jobs, ok := doc["jobs"].(map[string]any)
			if !ok {
				t.Fatalf("security.yaml missing jobs map")
			}
			for _, wantJob := range []string{"govulncheck", "trivy", "codeql", "scorecard"} {
				if _, exists := jobs[wantJob]; !exists {
					t.Fatalf("security.yaml missing job %q", wantJob)
				}
			}
		}
	}

	// Validate ci.yaml avoids curl|bash and verifies checksums.
	ciStr := string(ciRaw)
	if strings.Contains(ciStr, "install_kustomize.sh") || strings.Contains(ciStr, "| bash") {
		t.Fatalf("ci.yaml must not pipe remote install scripts to bash")
	}
	if !strings.Contains(ciStr, "sha256sum --check") {
		t.Fatalf("ci.yaml must verify downloaded kustomize archive with sha256sum --check")
	}

	// Validate release.yaml includes checksums, Trivy scan, and SLSA attestations.
	releaseRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "release.yaml"))
	if err != nil {
		t.Fatalf("read release.yaml: %v", err)
	}
	releaseStr := string(releaseRaw)
	for _, needle := range []string{"checksums.txt", "aquasecurity/trivy-action", "actions/attest@"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate SECURITY.md exists and documents Private Vulnerability Reporting.
	secRaw, err := os.ReadFile(filepath.Join(repoRoot, "SECURITY.md"))
	if err != nil {
		t.Fatalf("read SECURITY.md: %v", err)
	}
	if !strings.Contains(string(secRaw), "https://github.com/sh05/kube-apislice/security/advisories/new") {
		t.Fatalf("SECURITY.md missing linked Private Vulnerability Reporting advisory URL")
	}

	// Validate .golangci.yml uses v2 schema.
	lintRaw, err := os.ReadFile(filepath.Join(repoRoot, ".golangci.yml"))
	if err != nil {
		t.Fatalf("read .golangci.yml: %v", err)
	}
	var lintCfg map[string]any
	if err := yaml.Unmarshal(lintRaw, &lintCfg); err != nil {
		t.Fatalf("parse .golangci.yml: %v", err)
	}
	if v, _ := lintCfg["version"].(string); v != "2" {
		t.Fatalf(".golangci.yml must set version: \"2\", got %#v", lintCfg["version"])
	}

	// Validate GitHub Issue Form templates.
	for _, tmpl := range []string{"config.yml", "bug_report.yml", "feature_request.yml"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "ISSUE_TEMPLATE", tmpl))
		if err != nil {
			t.Fatalf("read ISSUE_TEMPLATE/%s: %v", tmpl, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse ISSUE_TEMPLATE/%s: %v", tmpl, err)
		}
		if tmpl == "config.yml" {
			blank, ok := doc["blank_issues_enabled"].(bool)
			if !ok || blank {
				t.Fatalf("ISSUE_TEMPLATE/config.yml must set blank_issues_enabled: false, got %#v", doc["blank_issues_enabled"])
			}
		}
	}

	// Validate community documentation and PR template exist and are non-empty.
	for _, rel := range []string{
		filepath.Join(".github", "PULL_REQUEST_TEMPLATE.md"),
		"CONTRIBUTING.md",
		"CODE_OF_CONDUCT.md",
		"README.md",
		"README.ja.md",
		filepath.Join("docs", "onboarding.md"),
	} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if len(strings.TrimSpace(string(raw))) == 0 {
			t.Fatalf("%s must not be empty", rel)
		}
	}

	// Validate .github/release.yml and multi-arch settings in release.yaml.
	relCfgRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "release.yml"))
	if err != nil {
		t.Fatalf("read .github/release.yml: %v", err)
	}
	var relCfg map[string]any
	if err := yaml.Unmarshal(relCfgRaw, &relCfg); err != nil {
		t.Fatalf("parse .github/release.yml: %v", err)
	}
	if _, ok := relCfg["changelog"].(map[string]any); !ok {
		t.Fatalf(".github/release.yml missing changelog map")
	}
	for _, needle := range []string{"linux/amd64,linux/arm64", "generate_release_notes: true"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate schemas/apislice.schema.json parses and defines core properties.
	schemaRaw, err := os.ReadFile(filepath.Join(repoRoot, "schemas", "apislice.schema.json"))
	if err != nil {
		t.Fatalf("read schemas/apislice.schema.json: %v", err)
	}
	var schemaDoc struct {
		Schema     string         `json:"$schema"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(schemaRaw, &schemaDoc); err != nil {
		t.Fatalf("parse apislice.schema.json: %v", err)
	}
	if schemaDoc.Schema == "" || schemaDoc.Properties["baseGroup"] == nil || schemaDoc.Properties["crds"] == nil {
		t.Fatalf("apislice.schema.json missing expected $schema or core properties")
	}

	// Validate deploy/{operator,platform,staging} Kustomize bundles render cleanly.
	for _, dir := range []string{"operator", "platform", "staging"} {
		full := filepath.Join(repoRoot, "deploy", dir)
		out, err := manifest.BuildKustomize(context.Background(), full)
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			t.Fatalf("kustomize build failed for deploy/%s: err=%v len=%d", dir, err, len(out))
		}
	}

	// Validate release.yaml also builds macOS darwin CLI binaries.
	if !strings.Contains(releaseStr, "apislice-darwin-") {
		t.Fatalf("release.yaml missing macOS darwin binary build (apislice-darwin-)")
	}

	// Validate Helm chart CRD matches deploy/operator/crd byte-for-byte.
	srcCRD, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "operator", "crd", "platform.apislice.sh05.dev_previewslices.yaml"))
	if err != nil {
		t.Fatalf("read source PreviewSlice CRD: %v", err)
	}
	chartCRD, err := os.ReadFile(filepath.Join(repoRoot, "charts", "kube-apislice", "crds", "platform.apislice.sh05.dev_previewslices.yaml"))
	if err != nil {
		t.Fatalf("read chart PreviewSlice CRD: %v", err)
	}
	if !bytes.Equal(srcCRD, chartCRD) {
		t.Fatalf("Helm chart PreviewSlice CRD drifted from deploy/operator/crd")
	}

	// Validate Helm chart lint and template rendering when helm is installed.
	if helmBin, err := exec.LookPath("helm"); err == nil {
		chartDir := filepath.Join(repoRoot, "charts", "kube-apislice")
		lintCmd := exec.CommandContext(context.Background(), helmBin, "lint", chartDir)
		if out, err := lintCmd.CombinedOutput(); err != nil {
			t.Fatalf("helm lint failed: %v\n%s", err, string(out))
		}
		tmplCmd := exec.CommandContext(context.Background(), helmBin, "template", "kube-apislice", chartDir,
			"--set", "operator.leaderElect=true",
			"--set", "operator.maxActiveSlices=5",
			"--set", "operator.serviceMonitor.enabled=true",
			"--set", "operator.prometheusRule.enabled=true",
			"--set", "operator.podDisruptionBudget.enabled=true",
			"--set", "operator.networkPolicy.enabled=true")
		out, err := tmplCmd.CombinedOutput()
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			t.Fatalf("helm template failed: err=%v\n%s", err, string(out))
		}
		tmplStr := string(out)
		for _, want := range []string{"--leader-elect=true", "--max-active-slices=5", "kind: ServiceMonitor", "kind: PrometheusRule", "kind: PodDisruptionBudget", "kind: NetworkPolicy", `"events.k8s.io"`, `"networking.k8s.io"`} {
			if !strings.Contains(tmplStr, want) {
				t.Fatalf("helm template missing %q", want)
			}
		}

		// Verify values.schema.json rejects unknown fields.
		badCmd := exec.CommandContext(context.Background(), helmBin, "template", "kube-apislice", chartDir,
			"--set", "operator.unknownField=true")
		if badOut, badErr := badCmd.CombinedOutput(); badErr == nil {
			t.Fatalf("expected helm template to reject unknown field via values.schema.json, output:\n%s", string(badOut))
		}
	}

	// Validate release.yaml packages & pushes Helm chart to GHCR OCI and builds .tar.gz archives.
	for _, needle := range []string{"helm package", "helm push", "oci://ghcr.io/", ".tar.gz"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate docs/threat-model.md covers key security boundaries and non-goals.
	tmRaw, err := os.ReadFile(filepath.Join(repoRoot, "docs", "threat-model.md"))
	if err != nil {
		t.Fatalf("read docs/threat-model.md: %v", err)
	}
	tmStr := string(tmRaw)
	for _, needle := range []string{"Trust Boundaries", "apislice-namespace-fencing", "apislice-platform-gc-guard", "Non-Goals"} {
		if !strings.Contains(tmStr, needle) {
			t.Fatalf("docs/threat-model.md missing %q", needle)
		}
	}

	// Validate Krew plugin manifest template.
	krewRaw, err := os.ReadFile(filepath.Join(repoRoot, "packaging", "krew", "apislice.yaml"))
	if err != nil {
		t.Fatalf("read packaging/krew/apislice.yaml: %v", err)
	}
	var krewDoc struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Platforms []any `json:"platforms"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(krewRaw, &krewDoc); err != nil {
		t.Fatalf("parse packaging/krew/apislice.yaml: %v", err)
	}
	if krewDoc.Kind != "Plugin" || krewDoc.Metadata.Name != "apislice" || len(krewDoc.Spec.Platforms) != 4 {
		t.Fatalf("unexpected Krew manifest: kind=%q name=%q platforms=%d", krewDoc.Kind, krewDoc.Metadata.Name, len(krewDoc.Spec.Platforms))
	}

	// Validate Homebrew Formula template.
	brewRaw, err := os.ReadFile(filepath.Join(repoRoot, "packaging", "homebrew", "apislice.rb"))
	if err != nil {
		t.Fatalf("read packaging/homebrew/apislice.rb: %v", err)
	}
	brewStr := string(brewRaw)
	for _, needle := range []string{"class Apislice < Formula", "generate_completions_from_executable"} {
		if !strings.Contains(brewStr, needle) {
			t.Fatalf("packaging/homebrew/apislice.rb missing %q", needle)
		}
	}

	// Validate apislice-preview.yaml supports use-operator and cert-issuer.
	previewRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "apislice-preview.yaml"))
	if err != nil {
		t.Fatalf("read apislice-preview.yaml: %v", err)
	}
	previewStr := string(previewRaw)
	for _, needle := range []string{"use-operator", "cert-issuer"} {
		if !strings.Contains(previewStr, needle) {
			t.Fatalf("apislice-preview.yaml missing %q", needle)
		}
	}

	// Validate ci.yaml installs Helm and security.yaml passes .trivyignore.yaml and limit-severities-for-sarif.
	if !strings.Contains(ciStr, "azure/setup-helm@") {
		t.Fatalf("ci.yaml missing azure/setup-helm@")
	}
	secWFRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "security.yaml"))
	if err != nil {
		t.Fatalf("read security.yaml: %v", err)
	}
	if !strings.Contains(string(secWFRaw), `trivyignores: ".trivyignore.yaml"`) {
		t.Fatalf("security.yaml missing trivyignores: \".trivyignore.yaml\"")
	}
	if !strings.Contains(string(secWFRaw), "limit-severities-for-sarif: true") {
		t.Fatalf("security.yaml missing limit-severities-for-sarif: true")
	}
	if !strings.Contains(string(secWFRaw), "repo-checkout: false") || !strings.Contains(string(secWFRaw), "cache: false") {
		t.Fatalf("security.yaml must set repo-checkout: false and cache: false to avoid govulncheck cache restore warnings")
	}

	// Validate every `uses:` entry across all workflows is pinned by a 40-char commit SHA.
	shaPinRe := regexp.MustCompile(`@[0-9a-f]{40}(\s|$)`)
	for _, wfName := range []string{"ci.yaml", "security.yaml", "release.yaml", "apislice-preview.yaml"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", wfName))
		if err != nil {
			t.Fatalf("read %s: %v", wfName, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "uses:") && !shaPinRe.MatchString(trimmed) {
				t.Fatalf("%s:%d action reference is not pinned by 40-char SHA: %s", wfName, i+1, trimmed)
			}
		}
	}

	// Validate release.yaml generates populated Krew and Homebrew manifests.
	for _, needle := range []string{"dist/apislice.krew.yaml", "dist/apislice.rb"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate Grafana dashboard JSON parses cleanly and contains panels.
	dashRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "monitoring", "grafana-dashboard.json"))
	if err != nil {
		t.Fatalf("read grafana-dashboard.json: %v", err)
	}
	var dashDoc struct {
		Title  string `json:"title"`
		Panels []any  `json:"panels"`
	}
	if err := json.Unmarshal(dashRaw, &dashDoc); err != nil {
		t.Fatalf("parse grafana-dashboard.json: %v", err)
	}
	if dashDoc.Title == "" || len(dashDoc.Panels) == 0 {
		t.Fatalf("grafana-dashboard.json must have non-empty title and panels")
	}
}
