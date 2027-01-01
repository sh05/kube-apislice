package rewrite

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sh05/kube-apislice/internal/config"
)

// DiffFinding describes an unexpected difference between baseline and rewritten output.
type DiffFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Reason   string `json:"reason"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

// DiffAuditReport captures the result of inverse-normalization diff inspection.
type DiffAuditReport struct {
	BaseGroup          string        `json:"baseGroup"`
	TargetGroup        string        `json:"targetGroup"`
	TransformedFiles   []string      `json:"transformedFiles"`
	TotalSubstitutions int           `json:"totalSubstitutions"`
	Findings           []DiffFinding `json:"findings,omitempty"`
}

// Passed reports whether DiffAudit succeeded with zero unexpected diffs and at least one rewrite.
func (r *DiffAuditReport) Passed() bool {
	return len(r.Findings) == 0 && r.TotalSubstitutions > 0
}

// ResidualFinding describes an unconverted base API group reference.
type ResidualFinding struct {
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Field  string `json:"field,omitempty"`
	Detail string `json:"detail"`
}

// ResidualAuditReport captures the result of independent residual reference scanning.
type ResidualAuditReport struct {
	BaseGroup   string            `json:"baseGroup"`
	TargetGroup string            `json:"targetGroup"`
	Findings    []ResidualFinding `json:"findings,omitempty"`
}

// Passed reports whether ResidualAudit found zero leftover base group references.
func (r *ResidualAuditReport) Passed() bool {
	return len(r.Findings) == 0
}

// DiffAudit compares baselineDir and outputDir after inverse-normalizing targetGroup back to baseGroup.
// Any unexpected added/removed files, non-group byte differences, or zero substitutions fails loudly.
func DiffAudit(baselineDir, outputDir, baseGroup, targetGroup, crdBasesDir string) (*DiffAuditReport, error) {
	gm := config.NewGroupMapFromPairs([]config.GroupPair{{BaseGroup: baseGroup, TargetGroup: targetGroup}})
	return DiffAuditGroups(baselineDir, outputDir, gm, crdBasesDir)
}

// DiffAuditGroups compares baselineDir and outputDir after inverse-normalizing every group pair in gm.
func DiffAuditGroups(baselineDir, outputDir string, gm config.GroupMap, crdBasesDir string) (*DiffAuditReport, error) {
	if strings.TrimSpace(crdBasesDir) == "" {
		crdBasesDir = filepath.Join("config", "crd", "bases")
	} else {
		crdBasesDir = filepath.Clean(crdBasesDir)
	}
	pairs := gm.PairsLongestFirst()

	baseFiles, err := collectFiles(baselineDir)
	if err != nil {
		return nil, fmt.Errorf("walk baselineDir: %w", err)
	}
	outFiles, err := collectFiles(outputDir)
	if err != nil {
		return nil, fmt.Errorf("walk outputDir: %w", err)
	}

	report := &DiffAuditReport{
		BaseGroup:   gm.BaseGroupsCSV(),
		TargetGroup: gm.TargetGroupsCSV(),
	}

	seenOut := map[string]bool{}
	for _, rel := range baseFiles {
		mapped := rel
		for _, p := range pairs {
			baseCRDPrefix := crdBasesDir + string(filepath.Separator) + p.BaseGroup + "_"
			targetCRDPrefix := crdBasesDir + string(filepath.Separator) + p.TargetGroup + "_"
			if strings.HasPrefix(rel, baseCRDPrefix) {
				mapped = targetCRDPrefix + strings.TrimPrefix(rel, baseCRDPrefix)
				break
			}
		}
		outPath := filepath.Join(outputDir, mapped)
		outData, err := os.ReadFile(outPath)
		if err != nil {
			if os.IsNotExist(err) {
				report.Findings = append(report.Findings, DiffFinding{
					File:   rel,
					Reason: fmt.Sprintf("expected file missing in rewritten output (mapped to %s)", mapped),
				})
				continue
			}
			return nil, err
		}
		seenOut[mapped] = true

		baseData, err := os.ReadFile(filepath.Join(baselineDir, rel))
		if err != nil {
			return nil, err
		}

		outStr := string(outData)
		normalized := outStr
		dotCount := 0
		for _, p := range pairs {
			dotCount += strings.Count(normalized, p.TargetGroup)
			normalized = strings.ReplaceAll(normalized, p.TargetGroup, p.BaseGroup)
		}
		dashCount := 0
		for _, p := range pairs {
			td := config.GroupDashed(p.TargetGroup)
			bd := config.GroupDashed(p.BaseGroup)
			dashCount += strings.Count(normalized, td)
			normalized = strings.ReplaceAll(normalized, td, bd)
		}
		if dotCount+dashCount > 0 || mapped != rel {
			report.TransformedFiles = append(report.TransformedFiles, mapped)
			report.TotalSubstitutions += dotCount + dashCount
		}

		if normalized != string(baseData) {
			line, exp, act := firstDiffLine(string(baseData), normalized)
			report.Findings = append(report.Findings, DiffFinding{
				File:     mapped,
				Line:     line,
				Reason:   "unexpected difference after inverse-normalizing API group",
				Expected: exp,
				Actual:   act,
			})
		}
	}

	for _, rel := range outFiles {
		if !seenOut[rel] {
			report.Findings = append(report.Findings, DiffFinding{
				File:   rel,
				Reason: "unexpected extra file in rewritten output",
			})
		}
	}

	sort.Strings(report.TransformedFiles)
	if report.TotalSubstitutions == 0 && len(report.Findings) == 0 {
		report.Findings = append(report.Findings, DiffFinding{
			File:   ".",
			Reason: fmt.Sprintf("no API group substitutions found for %s -> %s", report.BaseGroup, report.TargetGroup),
		})
	}
	return report, nil
}

func deriveResidualGroupMap(target *config.TargetConfig, targetGroup string) config.GroupMap {
	if targetGroup == target.BaseGroup {
		return target.GroupMap("", config.ModeShard)
	}
	if strings.HasSuffix(targetGroup, "."+target.BaseGroup) {
		previewID := strings.TrimSuffix(targetGroup, "."+target.BaseGroup)
		return target.GroupMap(previewID, config.ModeGroup)
	}
	return config.NewGroupMapFromPairs([]config.GroupPair{{BaseGroup: target.BaseGroup, TargetGroup: targetGroup}})
}

// ResidualAuditOptions configures optional ResidualAudit scoping for manifest-only pipelines.
type ResidualAuditOptions struct {
	// RenderedOnly skips scanning outputDir on disk and audits renderedManifests strictly.
	RenderedOnly bool
	// PreserveWebhookPaths exempts webhook clientConfig.service.path (and matching `path: /...`
	// lines in rendered webhook YAML) so pre-built operators keep their hardcoded HTTP routes.
	PreserveWebhookPaths bool
}

// ResidualAudit independently checks that no unconverted baseGroup references remain in outputDir
// or renderedManifests (respecting target.SharedContractAllowlist).
func ResidualAudit(outputDir string, target *config.TargetConfig, targetGroup string, renderedManifests map[string][]byte) (*ResidualAuditReport, error) {
	return ResidualAuditWithOptions(outputDir, target, targetGroup, renderedManifests, ResidualAuditOptions{})
}

// ResidualAuditWithOptions runs ResidualAudit with optional RenderedOnly and PreserveWebhookPaths settings.
func ResidualAuditWithOptions(outputDir string, target *config.TargetConfig, targetGroup string, renderedManifests map[string][]byte, opts ResidualAuditOptions) (*ResidualAuditReport, error) {
	gm := deriveResidualGroupMap(target, targetGroup)
	pairs := gm.PairsLongestFirst()

	report := &ResidualAuditReport{
		BaseGroup:   gm.BaseGroupsCSV(),
		TargetGroup: gm.TargetGroupsCSV(),
	}

	if !opts.RenderedOnly {
		// 1. Structured YAML checks across all declared manifest directories.
		if err := checkStructuredDirs(outputDir, target, gm, pairs, opts, report); err != nil {
			return nil, fmt.Errorf("structured audit: %w", err)
		}

		// 2. Full line-by-line scan across outputDir (Go + YAML, excluding apislice.yaml / preview-target.yaml).
		files, err := collectFiles(outputDir)
		if err != nil {
			return nil, fmt.Errorf("walk outputDir: %w", err)
		}
		for _, rel := range files {
			if config.IsConfigFile(rel) || strings.HasSuffix(rel, "_test.go") {
				continue
			}
			if !strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, ".yaml") && !strings.HasSuffix(rel, ".yml") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(outputDir, rel))
			if err != nil {
				return nil, err
			}
			scanTextLines(rel, string(data), pairs, target.SharedContractAllowlist, false, report)
		}
	}

	// 3. Rendered manifests (both structured and full text scan).
	var manifestKeys []string
	for k := range renderedManifests {
		manifestKeys = append(manifestKeys, k)
	}
	sort.Strings(manifestKeys)
	for _, name := range manifestKeys {
		data := renderedManifests[name]
		displayName := "rendered:" + name
		checkStructuredBytes(displayName, data, target, gm, pairs, opts, report)
		skipWebhookPathLines := opts.PreserveWebhookPaths &&
			(name == "50-validatingwebhook.yaml" || name == "51-mutatingwebhook.yaml")
		scanTextLines(displayName, string(data), pairs, target.SharedContractAllowlist, skipWebhookPathLines, report)
	}

	return report, nil
}

func checkStructuredDirs(outputDir string, target *config.TargetConfig, gm config.GroupMap, pairs []config.GroupPair, opts ResidualAuditOptions, report *ResidualAuditReport) error {
	seen := map[string]bool{}
	for _, sub := range target.ManifestDirs {
		dir := filepath.Join(outputDir, filepath.Clean(sub))
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".yaml") && !strings.HasSuffix(d.Name(), ".yml") {
				return nil
			}
			rel, err := filepath.Rel(outputDir, path)
			if err != nil {
				return err
			}
			rel = filepath.Clean(rel)
			if seen[rel] {
				return nil
			}
			seen[rel] = true
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checkStructuredBytes(rel, data, target, gm, pairs, opts, report)
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func checkStructuredBytes(file string, data []byte, target *config.TargetConfig, gm config.GroupMap, pairs []config.GroupPair, opts ResidualAuditOptions, report *ResidualAuditReport) {
	docs, err := splitYAMLDocuments(data)
	if err != nil {
		return
	}
	kinds := target.AllKinds()
	for _, doc := range docs {
		var u unstructured.Unstructured
		if err := yaml.Unmarshal(doc, &u); err != nil {
			continue
		}
		kind := u.GetKind()
		switch kind {
		case "CustomResourceDefinition":
			var crd apiextensionsv1.CustomResourceDefinition
			if err := yaml.Unmarshal(doc, &crd); err == nil {
				if crd.Spec.Group != "" && !gm.HasTargetGroup(crd.Spec.Group) {
					report.Findings = append(report.Findings, ResidualFinding{
						File:   file,
						Field:  "spec.group",
						Detail: fmt.Sprintf("expected one of %v, got %q", gm.TargetGroups(), crd.Spec.Group),
					})
				}
				if crd.Spec.Names.Plural != "" && crd.Spec.Group != "" {
					expectedName := config.PreviewCRDName(crd.Spec.Names.Plural, crd.Spec.Group)
					if crd.Name != expectedName {
						report.Findings = append(report.Findings, ResidualFinding{
							File:   file,
							Field:  "metadata.name",
							Detail: fmt.Sprintf("expected %q, got %q", expectedName, crd.Name),
						})
					}
				} else if hasResidualForGroups(crd.Name, pairs) {
					report.Findings = append(report.Findings, ResidualFinding{
						File:   file,
						Field:  "metadata.name",
						Detail: fmt.Sprintf("residual base group in CRD patch name %q", crd.Name),
					})
				}
			}
		case "ClusterRole", "Role":
			var role rbacv1.ClusterRole
			if err := yaml.Unmarshal(doc, &role); err == nil {
				for i, rule := range role.Rules {
					for _, g := range rule.APIGroups {
						if gm.HasBaseGroup(g) {
							report.Findings = append(report.Findings, ResidualFinding{
								File:   file,
								Field:  fmt.Sprintf("rules[%d].apiGroups", i),
								Detail: fmt.Sprintf("residual base API group %q in RBAC rule", g),
							})
						}
					}
				}
			}
		case "ValidatingWebhookConfiguration":
			var vwc admissionregistrationv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal(doc, &vwc); err == nil {
				for i, wh := range vwc.Webhooks {
					checkWebhookResidual(file, i, wh.Name, wh.ClientConfig.Service, wh.Rules, gm, pairs, opts.PreserveWebhookPaths, report)
				}
			}
		case "MutatingWebhookConfiguration":
			var mwc admissionregistrationv1.MutatingWebhookConfiguration
			if err := yaml.Unmarshal(doc, &mwc); err == nil {
				for i, wh := range mwc.Webhooks {
					checkWebhookResidual(file, i, wh.Name, wh.ClientConfig.Service, wh.Rules, gm, pairs, opts.PreserveWebhookPaths, report)
				}
			}
		default:
			if kinds[u.GetKind()] && gm.HasBaseGroup(u.GroupVersionKind().Group) {
				report.Findings = append(report.Findings, ResidualFinding{
					File:   file,
					Field:  "apiVersion",
					Detail: fmt.Sprintf("residual base API version %q on %s/%s", u.GetAPIVersion(), u.GetKind(), u.GetName()),
				})
			}
		}
	}
}

func checkWebhookResidual(
	file string,
	idx int,
	name string,
	svc *admissionregistrationv1.ServiceReference,
	rules []admissionregistrationv1.RuleWithOperations,
	gm config.GroupMap,
	pairs []config.GroupPair,
	preserveWebhookPaths bool,
	report *ResidualAuditReport,
) {
	if hasResidualForGroups(name, pairs) {
		report.Findings = append(report.Findings, ResidualFinding{
			File:   file,
			Field:  fmt.Sprintf("webhooks[%d].name", idx),
			Detail: fmt.Sprintf("residual base group in webhook name %q", name),
		})
	}
	if !preserveWebhookPaths && svc != nil && svc.Path != nil {
		if hasResidualForGroups(*svc.Path, pairs) {
			report.Findings = append(report.Findings, ResidualFinding{
				File:   file,
				Field:  fmt.Sprintf("webhooks[%d].clientConfig.service.path", idx),
				Detail: fmt.Sprintf("residual base group in webhook path %q", *svc.Path),
			})
		}
	}
	for j, r := range rules {
		for _, g := range r.APIGroups {
			if gm.HasBaseGroup(g) {
				report.Findings = append(report.Findings, ResidualFinding{
					File:   file,
					Field:  fmt.Sprintf("webhooks[%d].rules[%d].apiGroups", idx, j),
					Detail: fmt.Sprintf("residual base API group %q in webhook rule", g),
				})
			}
		}
	}
}

func scanTextLines(file, content string, pairs []config.GroupPair, allowlist []config.AllowlistEntry, skipWebhookPathLines bool, report *ResidualAuditReport) {
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		if skipWebhookPathLines && strings.HasPrefix(strings.TrimSpace(line), "path: /") {
			continue
		}
		if isAllowlisted(line, allowlist) {
			continue
		}
		if hasResidualForGroups(line, pairs) {
			report.Findings = append(report.Findings, ResidualFinding{
				File:   file,
				Line:   idx + 1,
				Detail: strings.TrimSpace(line),
			})
		}
	}
}

func hasResidualForGroups(s string, pairs []config.GroupPair) bool {
	masked := s
	for i, p := range pairs {
		masked = strings.ReplaceAll(masked, p.TargetGroup, fmt.Sprintf("__PREVIEW_TARGET_GROUP_%d__", i))
		masked = strings.ReplaceAll(masked, config.GroupDashed(p.TargetGroup), fmt.Sprintf("__PREVIEW_TARGET_GROUP_DASHED_%d__", i))
	}
	for _, p := range pairs {
		if strings.Contains(masked, p.BaseGroup) || strings.Contains(masked, config.GroupDashed(p.BaseGroup)) {
			return true
		}
	}
	return false
}

func isAllowlisted(line string, allowlist []config.AllowlistEntry) bool {
	for _, entry := range allowlist {
		if entry.Pattern != "" && strings.Contains(line, entry.Pattern) {
			return true
		}
	}
	return false
}

func collectFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		base := filepath.Base(rel)
		if d.IsDir() && (base == ".git" || base == "bin") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func firstDiffLine(expected, actual string) (int, string, string) {
	expLines := strings.Split(expected, "\n")
	actLines := strings.Split(actual, "\n")
	maxLen := len(expLines)
	if len(actLines) > maxLen {
		maxLen = len(actLines)
	}
	for i := 0; i < maxLen; i++ {
		var e, a string
		if i < len(expLines) {
			e = expLines[i]
		}
		if i < len(actLines) {
			a = actLines[i]
		}
		if e != a {
			return i + 1, e, a
		}
	}
	return 1, "", ""
}

func splitYAMLDocuments(data []byte) ([][]byte, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	var docs [][]byte
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(obj) == 0 {
			continue
		}
		b, err := yaml.Marshal(obj)
		if err != nil {
			return nil, err
		}
		docs = append(docs, b)
	}
	return docs, nil
}
