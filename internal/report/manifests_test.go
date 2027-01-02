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
			t.Fatalf("gc-cronjob.yaml must not duplicate ServiceAccount (defined in deploy/base/serviceaccount.yaml)")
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
			if !strings.HasSuffix(podSpec.Containers[0].Image, ":v0.1.0") {
				t.Fatalf("expected pinned :v0.1.0 image in gc-cronjob.yaml, got %q", podSpec.Containers[0].Image)
			}
		}
	}
	if !foundCronJob {
		t.Fatalf("gc-cronjob.yaml missing CronJob")
	}
	if !strings.Contains(string(rawCJ), "APISLICE_NAMESPACE") {
		t.Fatalf("gc-cronjob.yaml missing APISLICE_NAMESPACE env")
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
	var foundMgrCR, foundMgrDep bool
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
			t.Fatalf("manager.yaml must not duplicate ServiceAccount (defined in deploy/base/serviceaccount.yaml)")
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
			if !strings.HasSuffix(ps.Containers[0].Image, ":v0.1.0") {
				t.Fatalf("expected pinned :v0.1.0 image in manager.yaml, got %q", ps.Containers[0].Image)
			}
		}
	}
	if !foundMgrCR || !foundMgrDep {
		t.Fatalf("manager.yaml missing expected objects: cr=%v dep=%v", foundMgrCR, foundMgrDep)
	}
	for _, want := range []string{`"events.k8s.io"`, `"networking.k8s.io"`, "APISLICE_NAMESPACE", "--proxy-image=ghcr.io/sh05/kube-apislice:v0.1.0", "--max-concurrent-reconciles=4", "--namespace=apislice-system"} {
		if !strings.Contains(string(rawMgr), want) {
			t.Fatalf("manager.yaml missing %s", want)
		}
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
	previewRawForRenovate, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "apislice-preview.yaml"))
	if err != nil {
		t.Fatalf("read apislice-preview.yaml: %v", err)
	}
	fileContents := map[string]string{
		"Makefile":                              string(makefileRaw),
		".github/workflows/ci.yaml":             string(ciRaw),
		".github/workflows/apislice-preview.yaml": string(previewRawForRenovate),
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
			matchedAny := false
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
						matchedAny = true
					}
				}
			}
			if !matchedAny {
				t.Fatalf("customManagers[%d] did not match any checked live target file: %v", i, cm.ManagerFilePatterns)
			}
		}
	}

	// Validate all workflow YAML files parse cleanly and declare top-level permissions: {}.
	for _, name := range []string{"security.yaml", "ci.yaml", "release.yaml", "apislice-preview.yaml", "pages.yaml"} {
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

	// Validate community documentation, CODEOWNERS, and PR template exist and are non-empty.
	for _, rel := range []string{
		filepath.Join(".github", "CODEOWNERS"),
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

	// Validate deploy (combined), deploy/{base,operator,platform,staging} Kustomize bundles render cleanly.
	for _, dir := range []string{"", "base", "operator", "platform", "staging"} {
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
			"--set", "imagePullSecrets[0].name=ghcr-creds",
			"--set", "operator.leaderElect=true",
			"--set", "operator.maxActiveSlices=5",
			"--set", "operator.maxConcurrentReconciles=6",
			"--set", "operator.allowedExtraResources[0]=batch:jobs",
			"--set", "operator.allowedExtraResources[1]=storage.k8s.io:storageclasses:readonly",
			"--set", "operator.allowedProxyImages[0]=ghcr.io/my-org/",
			"--set-string", "operator.podAnnotations.example\\.io/scrape=true",
			"--set", "operator.extraEnv[0].name=LOG_LEVEL",
			"--set", "operator.extraEnv[0].value=debug",
			"--set", "operator.nodeSelector.kubernetes\\.io/os=linux",
			"--set", "operator.tolerations[0].key=dedicated",
			"--set", "operator.tolerations[0].operator=Equal",
			"--set", "operator.tolerations[0].value=ci",
			"--set", "operator.tolerations[0].effect=NoSchedule",
			"--set", "operator.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].key=pool",
			"--set", "operator.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].operator=In",
			"--set", "operator.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].values[0]=staging",
			"--set", "gcCronJob.nodeSelector.kubernetes\\.io/os=linux",
			"--set", "operator.serviceMonitor.enabled=true",
			"--set", "operator.prometheusRule.enabled=true",
			"--set", "operator.podDisruptionBudget.enabled=true",
			"--set", "operator.networkPolicy.enabled=true")
		out, err := tmplCmd.CombinedOutput()
		if err != nil || len(bytes.TrimSpace(out)) == 0 {
			t.Fatalf("helm template failed: err=%v\n%s", err, string(out))
		}
		tmplStr := string(out)
		for _, want := range []string{"ghcr-creds", "LOG_LEVEL", "nodeSelector:", "tolerations:", "affinity:", "example.io/scrape", "APISLICE_NAMESPACE", "apislice-state-guard", "--max-concurrent-reconciles=6", "--allowed-extra-resources=batch:jobs,storage.k8s.io:storageclasses:readonly", "--allowed-proxy-images=ghcr.io/my-org/", "--leader-elect=true", "--max-active-slices=5", "kind: ServiceMonitor", "kind: PrometheusRule", "APISliceQuotaRejections", "apislice_operator_quota_rejections_total", "kind: PodDisruptionBudget", "kind: NetworkPolicy", `"events.k8s.io"`, `"networking.k8s.io"`, "< 14400", `"*/*"`, `"statefulsets"`, `"certificates"`} {
			if !strings.Contains(tmplStr, want) {
				t.Fatalf("helm template missing %q", want)
			}
		}
		if strings.Contains(tmplStr, "kind: Namespace\n") {
			t.Fatalf("default helm template must not render kind: Namespace (createNamespace defaults to false)")
		}
		nsCmd := exec.CommandContext(context.Background(), helmBin, "template", "kube-apislice", chartDir, "--namespace", "custom-apislice")
		nsOut, nsErr := nsCmd.CombinedOutput()
		if nsErr != nil {
			t.Fatalf("helm template --namespace custom-apislice failed: %v\n%s", nsErr, string(nsOut))
		}
		nsStr := string(nsOut)
		if !strings.Contains(nsStr, "namespace: custom-apislice") || strings.Contains(nsStr, "namespace: apislice-system") {
			t.Fatalf("expected Release.Namespace custom-apislice honored across chart templates")
		}
		if strings.Count(nsStr, `value: "custom-apislice"`) < 2 {
			t.Fatalf("expected APISLICE_NAMESPACE env set to \"custom-apislice\" on both operator and gcCronJob")
		}
		pdbCmd := exec.CommandContext(context.Background(), helmBin, "template", "kube-apislice", chartDir,
			"--set", "operator.podDisruptionBudget.enabled=true",
			"--set", "operator.podDisruptionBudget.maxUnavailable=1")
		pdbOut, pdbErr := pdbCmd.CombinedOutput()
		if pdbErr != nil || !strings.Contains(string(pdbOut), "maxUnavailable: 1") {
			t.Fatalf("expected maxUnavailable: 1 in PDB template: err=%v\n%s", pdbErr, string(pdbOut))
		}

		// Verify values.schema.json rejects unknown fields.
		badCmd := exec.CommandContext(context.Background(), helmBin, "template", "kube-apislice", chartDir,
			"--set", "operator.unknownField=true")
		if badOut, badErr := badCmd.CombinedOutput(); badErr == nil {
			t.Fatalf("expected helm template to reject unknown field via values.schema.json, output:\n%s", string(badOut))
		}
	}

	// Validate release.yaml packages & pushes Helm chart, checks prereleases, and builds .tar.gz archives.
	for _, needle := range []string{"helm package", "helm push", "oci://ghcr.io/", ".tar.gz", "is_prerelease", "prerelease:"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate deploy/base/vaps.yaml is the single canonical source for all 5 platform VAPs.
	baseVAPRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "base", "vaps.yaml"))
	if err != nil {
		t.Fatalf("read deploy/base/vaps.yaml: %v", err)
	}
	baseVAPStr := string(baseVAPRaw)
	for _, vap := range []string{"apislice-routing-label-guard", "apislice-namespace-fencing", "apislice-workload-fencing", "apislice-platform-gc-guard", "apislice-state-guard"} {
		if !strings.Contains(baseVAPStr, vap) {
			t.Fatalf("deploy/base/vaps.yaml missing VAP %q", vap)
		}
	}
	platRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "staging", "platform-namespace.yaml"))
	if err != nil {
		t.Fatalf("read platform-namespace.yaml: %v", err)
	}
	if strings.Contains(string(platRaw), "kind: ValidatingAdmissionPolicy") {
		t.Fatalf("deploy/staging/platform-namespace.yaml must not duplicate VAP definitions from deploy/base/vaps.yaml")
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

	// Validate apislice-preview.yaml supports external callers, use-operator, cert-issuer, and security/event options.
	previewRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "apislice-preview.yaml"))
	if err != nil {
		t.Fatalf("read apislice-preview.yaml: %v", err)
	}
	previewStr := string(previewRaw)
	for _, needle := range []string{"use-operator", "cert-issuer", "apislice-version", "enforce-psa-restricted", "network-policy", "include-events", "push-image", "--from-previewslice", "platform-namespace", "api-proxy", "proxy-image", "proxy-port", "proxy-rewrite-namespaces", "--ignore-not-found=true"} {
		if !strings.Contains(previewStr, needle) {
			t.Fatalf("apislice-preview.yaml missing %q", needle)
		}
	}
	if strings.Contains(previewStr, "make tools build") {
		t.Fatalf("apislice-preview.yaml must not rely on caller repo Makefile (make tools build)")
	}
	if strings.Contains(previewStr, "@latest") {
		t.Fatalf("apislice-preview.yaml must not reference unpinned @latest dependencies (Scorecard PinnedDependenciesID)")
	}

	// Validate production Dockerfiles use digest-pinned distroless nonroot (bundles root CA certs).
	for _, relDF := range []string{
		filepath.Join("deploy", "platform", "Dockerfile.apislice"),
		filepath.Join("deploy", "operator", "Dockerfile.operator"),
	} {
		rawDF, err := os.ReadFile(filepath.Join(repoRoot, relDF))
		if err != nil {
			t.Fatalf("read %s: %v", relDF, err)
		}
		dfStr := string(rawDF)
		if !strings.Contains(dfStr, "FROM gcr.io/distroless/static-debian12:nonroot@sha256:") {
			t.Fatalf("%s must use digest-pinned gcr.io/distroless/static-debian12:nonroot", relDF)
		}
		if !strings.Contains(dfStr, "USER 65532:65532") {
			t.Fatalf("%s must run as USER 65532:65532", relDF)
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
	for _, wfName := range []string{"ci.yaml", "security.yaml", "release.yaml", "apislice-preview.yaml", "pages.yaml"} {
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

	// Validate release.yaml delegates Krew/Homebrew rendering to scripts/render_release_packages.py and lowercases GHCR repo paths.
	for _, needle := range []string{"steps.meta.outputs.repo_lower", "scripts/render_release_packages.py", "files: dist/*"} {
		if !strings.Contains(releaseStr, needle) {
			t.Fatalf("release.yaml missing %q", needle)
		}
	}

	// Validate Grafana dashboard JSON parses cleanly and contains Quota panels.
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
	if dashDoc.Title == "" || len(dashDoc.Panels) < 6 {
		t.Fatalf("grafana-dashboard.json must have non-empty title and >= 6 panels, got %d", len(dashDoc.Panels))
	}
	dashStr := string(dashRaw)
	for _, want := range []string{"apislice_operator_active_slices", "apislice_operator_quota_rejections_total"} {
		if !strings.Contains(dashStr, want) {
			t.Fatalf("grafana-dashboard.json missing metric %q", want)
		}
	}
}

func TestRenderReleasePackagesScript(t *testing.T) {
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(repoRoot, "scripts", "render_release_packages.py")
	tmpDir := t.TempDir()

	digests := map[string]string{
		"linux-amd64":  strings.Repeat("a", 64),
		"linux-arm64":  strings.Repeat("b", 64),
		"darwin-amd64": strings.Repeat("c", 64),
		"darwin-arm64": strings.Repeat("d", 64),
	}
	var checksums bytes.Buffer
	for plat, d := range digests {
		checksums.WriteString(d + "  apislice-v0.2.0-" + plat + ".tar.gz\n")
	}
	sumFile := filepath.Join(tmpDir, "checksums.txt")
	if err := os.WriteFile(sumFile, checksums.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmpDir, "out")
	cmd := exec.CommandContext(context.Background(), pyBin, scriptPath, "v0.2.0", "0.2.0", sumFile, outDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("render_release_packages.py failed: %v\n%s", err, string(out))
	}

	krewBytes, err := os.ReadFile(filepath.Join(outDir, "apislice.krew.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var krewDoc map[string]any
	if err := yaml.Unmarshal(krewBytes, &krewDoc); err != nil {
		t.Fatalf("rendered Krew manifest is invalid YAML: %v", err)
	}
	brewBytes, err := os.ReadFile(filepath.Join(outDir, "apislice.rb"))
	if err != nil {
		t.Fatal(err)
	}
	krewStr, brewStr := string(krewBytes), string(brewBytes)
	const placeholder = "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
	if strings.Contains(krewStr, placeholder) || strings.Contains(brewStr, placeholder) {
		t.Fatalf("rendered release manifests still contain placeholder %s", placeholder)
	}
	for plat, d := range digests {
		if !strings.Contains(krewStr, d) {
			t.Fatalf("rendered Krew manifest missing sha256 for %s", plat)
		}
		if !strings.Contains(brewStr, d) {
			t.Fatalf("rendered Homebrew formula missing sha256 for %s", plat)
		}
	}

	// Negative case: missing platform checksum must exit non-zero.
	badSumFile := filepath.Join(tmpDir, "checksums-missing.txt")
	if err := os.WriteFile(badSumFile, []byte(strings.Repeat("a", 64)+"  apislice-v0.2.0-linux-amd64.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badCmd := exec.CommandContext(context.Background(), pyBin, scriptPath, "v0.2.0", "0.2.0", badSumFile, filepath.Join(tmpDir, "bad-out"))
	if badOut, badErr := badCmd.CombinedOutput(); badErr == nil {
		t.Fatalf("expected render_release_packages.py to fail on missing platform checksums, output:\n%s", string(badOut))
	}
}

func TestBilingualDocsParityAndCIHygiene(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Every standalone EN doc must have a non-empty *.ja.md counterpart with bidirectional links.
	docPairs := [][2]string{
		{"README.md", "README.ja.md"},
		{filepath.Join("docs", "onboarding.md"), filepath.Join("docs", "onboarding.ja.md")},
		{filepath.Join("docs", "threat-model.md"), filepath.Join("docs", "threat-model.ja.md")},
		{filepath.Join("docs", "codebase-guide.md"), filepath.Join("docs", "codebase-guide.ja.md")},
		{"SECURITY.md", "SECURITY.ja.md"},
		{"CONTRIBUTING.md", "CONTRIBUTING.ja.md"},
		{"CODE_OF_CONDUCT.md", "CODE_OF_CONDUCT.ja.md"},
	}
	for _, pair := range docPairs {
		enBytes, err := os.ReadFile(filepath.Join(repoRoot, pair[0]))
		if err != nil || len(bytes.TrimSpace(enBytes)) == 0 {
			t.Fatalf("missing or empty EN doc %s: err=%v", pair[0], err)
		}
		jaBytes, err := os.ReadFile(filepath.Join(repoRoot, pair[1]))
		if err != nil || len(bytes.TrimSpace(jaBytes)) == 0 {
			t.Fatalf("missing or empty JA doc %s: err=%v", pair[1], err)
		}
		enBase := filepath.Base(pair[0])
		jaBase := filepath.Base(pair[1])
		if !strings.Contains(string(enBytes), jaBase) {
			t.Fatalf("%s missing link to Japanese counterpart %s", pair[0], jaBase)
		}
		if !strings.Contains(string(jaBytes), enBase) {
			t.Fatalf("%s missing link to English counterpart %s", pair[1], enBase)
		}
	}

	// Verify all relative Markdown links inside docs/codebase-guide*.md resolve to real files/dirs.
	guideLinkRe := regexp.MustCompile(`\]\(([^)#\s]+)`)
	for _, rel := range []string{filepath.Join("docs", "codebase-guide.md"), filepath.Join("docs", "codebase-guide.ja.md")} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		matches := guideLinkRe.FindAllStringSubmatch(string(raw), -1)
		if len(matches) == 0 {
			t.Fatalf("%s expected relative repository links", rel)
		}
		for _, m := range matches {
			link := m[1]
			if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "#") {
				continue
			}
			target := filepath.Join(repoRoot, "docs", filepath.FromSlash(link))
			if _, err := os.Stat(target); err != nil {
				t.Fatalf("%s has broken relative link %q (resolved %s): %v", rel, link, target, err)
			}
		}
	}

	// 2. Threat model EN & JA invariants: 5 VAPs, T13, allowedProxyImages, ClusterIssuer, VAP self-evaluation exemption.
	vaps := []string{"apislice-routing-label-guard", "apislice-namespace-fencing", "apislice-workload-fencing", "apislice-platform-gc-guard", "apislice-state-guard"}
	for _, tc := range []struct {
		rel      string
		exemptKW string
	}{
		{filepath.Join("docs", "threat-model.md"), "self-evaluation"},
		{filepath.Join("docs", "threat-model.ja.md"), "自己評価"},
	} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, tc.rel))
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		for _, vap := range vaps {
			if !strings.Contains(s, vap) {
				t.Fatalf("%s missing VAP %q", tc.rel, vap)
			}
		}
		for _, want := range []string{"T13", "--allowed-proxy-images", "ClusterIssuer", "validatingadmissionpolicies", tc.exemptKW} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s missing %q", tc.rel, want)
			}
		}
	}

	// 3. SECURITY EN & JA must reflect 5 VAPs in deploy/base/vaps.yaml (not stale "Four platform" / "4 種").
	for _, rel := range []string{"SECURITY.md", "SECURITY.ja.md"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		for _, want := range []string{"apislice-state-guard", "deploy/base/vaps.yaml"} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s missing %q", rel, want)
			}
		}
		if strings.Contains(s, "Four platform") || strings.Contains(s, "4 種の VAP") {
			t.Fatalf("%s contains stale 4-VAP wording", rel)
		}
	}

	// 4. CI must pin golangci-lint (no version: latest) and lint e2e; Makefile test must not run go mod tidy.
	ciRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ciStr := string(ciRaw)
	if strings.Contains(ciStr, "version: latest") {
		t.Fatal("ci.yaml must pin golangci-lint version instead of 'version: latest'")
	}
	if !strings.Contains(ciStr, "--build-tags=e2e") {
		t.Fatal("ci.yaml must run golangci-lint with --build-tags=e2e")
	}
	mkRaw, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	mkStr := string(mkRaw)
	if idx := strings.Index(mkStr, "\ntest:"); idx >= 0 {
		rest := mkStr[idx+1:]
		if end := strings.Index(rest, "\n\n"); end >= 0 {
			rest = rest[:end]
		}
		if strings.Contains(rest, "go mod tidy") {
			t.Fatal("Makefile test target must not run go mod tidy (use dedicated tidy target)")
		}
	}
}

func TestWebsiteAssetsAndPagesWorkflow(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	requiredFiles := []struct {
		rel      string
		nonEmpty bool
	}{
		{"website/index.html", true},
		{"website/styles.css", true},
		{"website/app.js", true},
		{"website/favicon.svg", true},
		{"website/CNAME", true},
		{"website/.nojekyll", false},
		{"website/robots.txt", true},
		{"website/sitemap.xml", true},
	}
	for _, f := range requiredFiles {
		info, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(f.rel)))
		if err != nil {
			t.Fatalf("expected %s to exist: %v", f.rel, err)
		}
		if f.nonEmpty && info.Size() == 0 {
			t.Fatalf("expected %s to be non-empty", f.rel)
		}
	}

	cnameRaw, err := os.ReadFile(filepath.Join(repoRoot, "website", "CNAME"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(cnameRaw)); got != "apislice.sh05.dev" {
		t.Fatalf("expected website/CNAME to be apislice.sh05.dev, got %q", got)
	}

	htmlRaw, err := os.ReadFile(filepath.Join(repoRoot, "website", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlRaw)
	for _, ref := range []string{"styles.css", "app.js", "favicon.svg", "https://apislice.sh05.dev/", "12 E2E proofs", "17 composable subcommands", "transform-cr", "docs/codebase-guide.md"} {
		if !strings.Contains(html, ref) {
			t.Fatalf("website/index.html missing reference %q", ref)
		}
	}
	for _, forbidden := range []string{"fonts.googleapis.com", "unpkg.com", "jsdelivr.net", "cdnjs.cloudflare.com"} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("website/index.html must not depend on external CDN %q", forbidden)
		}
	}

	idRe := regexp.MustCompile(`\bid="([^"]+)"`)
	ids := map[string]bool{}
	for _, m := range idRe.FindAllStringSubmatch(html, -1) {
		ids[m[1]] = true
	}
	anchorRe := regexp.MustCompile(`\bhref="#([^"]+)"`)
	for _, m := range anchorRe.FindAllStringSubmatch(html, -1) {
		if !ids[m[1]] {
			t.Fatalf("website/index.html has broken anchor href=\"#%s\"", m[1])
		}
	}

	jsRaw, err := os.ReadFile(filepath.Join(repoRoot, "website", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(jsRaw)
	enStart := strings.Index(js, "    en: {")
	jaStart := strings.Index(js, "    ja: {")
	dictEnd := strings.Index(js, "  };\n\n  var ARCH_DIAGRAM_STATE")
	if enStart < 0 || jaStart <= enStart || dictEnd <= jaStart {
		t.Fatal("failed to locate TRANSLATIONS en/ja blocks in website/app.js")
	}
	keyRe := regexp.MustCompile(`(?m)^      ([a-z0-9_]+):`)
	extractKeys := func(block string) map[string]bool {
		out := map[string]bool{}
		for _, m := range keyRe.FindAllStringSubmatch(block, -1) {
			out[m[1]] = true
		}
		return out
	}
	enKeys := extractKeys(js[enStart:jaStart])
	jaKeys := extractKeys(js[jaStart:dictEnd])
	if len(enKeys) == 0 {
		t.Fatal("expected non-empty translation key map in website/app.js")
	}
	for k := range enKeys {
		if !jaKeys[k] {
			t.Fatalf("website/app.js key %q exists in en but is missing in ja", k)
		}
	}
	for k := range jaKeys {
		if !enKeys[k] {
			t.Fatalf("website/app.js key %q exists in ja but is missing in en", k)
		}
	}

	i18nAttrRe := regexp.MustCompile(`\bdata-i18n(?:-(?:html|placeholder))?="([^"]+)"`)
	for _, m := range i18nAttrRe.FindAllStringSubmatch(html, -1) {
		k := m[1]
		if !enKeys[k] {
			t.Fatalf("website/index.html references i18n key %q missing from en translations", k)
		}
		if !jaKeys[k] {
			t.Fatalf("website/index.html references i18n key %q missing from ja translations", k)
		}
	}

	// Verify data-doc-en/ja and data-path-en/ja pairs are always matched.
	docPairRe := regexp.MustCompile(`<a\b[^>]*\bdata-doc-en="[^"]*"[^>]*>`)
	for _, tag := range docPairRe.FindAllString(html, -1) {
		if !strings.Contains(tag, `data-doc-ja="`) {
			t.Fatalf("website/index.html link with data-doc-en is missing data-doc-ja: %s", tag)
		}
	}
	pathPairRe := regexp.MustCompile(`<span\b[^>]*\bdata-path-en="[^"]*"[^>]*>`)
	for _, tag := range pathPairRe.FindAllString(html, -1) {
		if !strings.Contains(tag, `data-path-ja="`) {
			t.Fatalf("website/index.html span with data-path-en is missing data-path-ja: %s", tag)
		}
	}

	// Verify every document.getElementById("...") reference exists in website/index.html.
	getElemRe := regexp.MustCompile(`document\.getElementById\("([^"]+)"\)`)
	for _, m := range getElemRe.FindAllStringSubmatch(js, -1) {
		if !ids[m[1]] {
			t.Fatalf("website/app.js calls document.getElementById(%q) which does not exist in website/index.html", m[1])
		}
	}

	// Verify ARCH_DIAGRAM_STATE translation keys exist in both en and ja dictionaries.
	archStart := strings.Index(js, "var ARCH_DIAGRAM_STATE = {")
	archEnd := strings.Index(js, "\n  var currentLang")
	if archStart < 0 || archEnd <= archStart {
		t.Fatal("failed to locate ARCH_DIAGRAM_STATE block in website/app.js")
	}
	archBlock := js[archStart:archEnd]
	archKeyRe := regexp.MustCompile(`(?:titleKey|descKey|badgeKey|isolationKey):\s*"([^"]+)"`)
	for _, m := range archKeyRe.FindAllStringSubmatch(archBlock, -1) {
		k := m[1]
		if !enKeys[k] || !jaKeys[k] {
			t.Fatalf("ARCH_DIAGRAM_STATE references missing translation key %q", k)
		}
	}
	bulletsRe := regexp.MustCompile(`bullets:\s*\[([^\]]+)\]`)
	quotedRe := regexp.MustCompile(`"([^"]+)"`)
	for _, bm := range bulletsRe.FindAllStringSubmatch(archBlock, -1) {
		for _, qm := range quotedRe.FindAllStringSubmatch(bm[1], -1) {
			k := qm[1]
			if !enKeys[k] || !jaKeys[k] {
				t.Fatalf("ARCH_DIAGRAM_STATE bullets references missing translation key %q", k)
			}
		}
	}

	// Verify CSS design invariants (anchored scroll offset, no gradient-clipped text clichés).
	cssRaw, err := os.ReadFile(filepath.Join(repoRoot, "website", "styles.css"))
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssRaw)
	if !strings.Contains(css, "scroll-margin-top") {
		t.Fatal("website/styles.css must define scroll-margin-top for anchored sections")
	}
	if strings.Contains(css, "background-clip: text") {
		t.Fatal("website/styles.css must not use background-clip: text gradient headlines")
	}

	pagesRaw, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "pages.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	pages := string(pagesRaw)
	for _, want := range []string{"persist-credentials: false", "path: website", "github-pages"} {
		if !strings.Contains(pages, want) {
			t.Fatalf(".github/workflows/pages.yaml missing %q", want)
		}
	}
}
