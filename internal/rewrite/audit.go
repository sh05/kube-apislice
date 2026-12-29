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
	if strings.TrimSpace(crdBasesDir) == "" {
		crdBasesDir = filepath.Join("config", "crd", "bases")
	} else {
		crdBasesDir = filepath.Clean(crdBasesDir)
	}
	baseDashed := config.GroupDashed(baseGroup)
	targetDashed := config.GroupDashed(targetGroup)
	baseCRDPrefix := crdBasesDir + string(filepath.Separator) + baseGroup + "_"
	targetCRDPrefix := crdBasesDir + string(filepath.Separator) + targetGroup + "_"

	baseFiles, err := collectFiles(baselineDir)
	if err != nil {
		return nil, fmt.Errorf("walk baselineDir: %w", err)
	}
	outFiles, err := collectFiles(outputDir)
	if err != nil {
		return nil, fmt.Errorf("walk outputDir: %w", err)
	}

	report := &DiffAuditReport{
		BaseGroup:   baseGroup,
		TargetGroup: targetGroup,
	}

	seenOut := map[string]bool{}
	for _, rel := range baseFiles {
		mapped := rel
		if strings.HasPrefix(rel, baseCRDPrefix) {
			mapped = targetCRDPrefix + strings.TrimPrefix(rel, baseCRDPrefix)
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
		dotCount := strings.Count(outStr, targetGroup)
		dashCount := strings.Count(outStr, targetDashed)
		if dotCount+dashCount > 0 || mapped != rel {
			report.TransformedFiles = append(report.TransformedFiles, mapped)
			report.TotalSubstitutions += dotCount + dashCount
		}

		normalized := strings.ReplaceAll(outStr, targetGroup, baseGroup)
		normalized = strings.ReplaceAll(normalized, targetDashed, baseDashed)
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
			Reason: fmt.Sprintf("no API group substitutions found for %s -> %s", baseGroup, targetGroup),
		})
	}
	return report, nil
}

// ResidualAudit independently checks that no unconverted baseGroup references remain in outputDir
// or renderedManifests (respecting target.SharedContractAllowlist).
func ResidualAudit(outputDir string, target *config.TargetConfig, targetGroup string, renderedManifests map[string][]byte) (*ResidualAuditReport, error) {
	baseGroup := target.BaseGroup
	baseDashed := config.GroupDashed(baseGroup)
	targetDashed := config.GroupDashed(targetGroup)

	report := &ResidualAuditReport{
		BaseGroup:   baseGroup,
		TargetGroup: targetGroup,
	}

	// 1. Structured YAML checks across all declared manifest directories.
	if err := checkStructuredDirs(outputDir, target, targetGroup, targetDashed, baseGroup, baseDashed, report); err != nil {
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
		scanTextLines(rel, string(data), baseGroup, baseDashed, targetGroup, targetDashed, target.SharedContractAllowlist, report)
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
		checkStructuredBytes(displayName, data, target, targetGroup, targetDashed, baseGroup, baseDashed, report)
		scanTextLines(displayName, string(data), baseGroup, baseDashed, targetGroup, targetDashed, target.SharedContractAllowlist, report)
	}

	return report, nil
}

func checkStructuredDirs(outputDir string, target *config.TargetConfig, targetGroup, targetDashed, baseGroup, baseDashed string, report *ResidualAuditReport) error {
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
			checkStructuredBytes(rel, data, target, targetGroup, targetDashed, baseGroup, baseDashed, report)
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func checkStructuredBytes(file string, data []byte, target *config.TargetConfig, targetGroup, targetDashed, baseGroup, baseDashed string, report *ResidualAuditReport) {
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
				if crd.Spec.Group != "" && crd.Spec.Group != targetGroup {
					report.Findings = append(report.Findings, ResidualFinding{
						File:   file,
						Field:  "spec.group",
						Detail: fmt.Sprintf("expected %q, got %q", targetGroup, crd.Spec.Group),
					})
				}
				if crd.Spec.Names.Plural != "" {
					expectedName := config.PreviewCRDName(crd.Spec.Names.Plural, targetGroup)
					if crd.Name != expectedName {
						report.Findings = append(report.Findings, ResidualFinding{
							File:   file,
							Field:  "metadata.name",
							Detail: fmt.Sprintf("expected %q, got %q", expectedName, crd.Name),
						})
					}
				} else if hasResidual(crd.Name, baseGroup, baseDashed, targetGroup, targetDashed) {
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
						if g == baseGroup {
							report.Findings = append(report.Findings, ResidualFinding{
								File:   file,
								Field:  fmt.Sprintf("rules[%d].apiGroups", i),
								Detail: fmt.Sprintf("residual base API group %q in RBAC rule", baseGroup),
							})
						}
					}
				}
			}
		case "ValidatingWebhookConfiguration":
			var vwc admissionregistrationv1.ValidatingWebhookConfiguration
			if err := yaml.Unmarshal(doc, &vwc); err == nil {
				for i, wh := range vwc.Webhooks {
					checkWebhookResidual(file, i, wh.Name, wh.ClientConfig.Service, wh.Rules, baseGroup, baseDashed, targetGroup, targetDashed, report)
				}
			}
		case "MutatingWebhookConfiguration":
			var mwc admissionregistrationv1.MutatingWebhookConfiguration
			if err := yaml.Unmarshal(doc, &mwc); err == nil {
				for i, wh := range mwc.Webhooks {
					checkWebhookResidual(file, i, wh.Name, wh.ClientConfig.Service, wh.Rules, baseGroup, baseDashed, targetGroup, targetDashed, report)
				}
			}
		default:
			if kinds[u.GetKind()] && u.GroupVersionKind().Group == baseGroup {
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
	baseGroup, baseDashed, targetGroup, targetDashed string,
	report *ResidualAuditReport,
) {
	if hasResidual(name, baseGroup, baseDashed, targetGroup, targetDashed) {
		report.Findings = append(report.Findings, ResidualFinding{
			File:   file,
			Field:  fmt.Sprintf("webhooks[%d].name", idx),
			Detail: fmt.Sprintf("residual base group in webhook name %q", name),
		})
	}
	if svc != nil && svc.Path != nil {
		if hasResidual(*svc.Path, baseGroup, baseDashed, targetGroup, targetDashed) {
			report.Findings = append(report.Findings, ResidualFinding{
				File:   file,
				Field:  fmt.Sprintf("webhooks[%d].clientConfig.service.path", idx),
				Detail: fmt.Sprintf("residual base group in webhook path %q", *svc.Path),
			})
		}
	}
	for j, r := range rules {
		for _, g := range r.APIGroups {
			if g == baseGroup {
				report.Findings = append(report.Findings, ResidualFinding{
					File:   file,
					Field:  fmt.Sprintf("webhooks[%d].rules[%d].apiGroups", idx, j),
					Detail: fmt.Sprintf("residual base API group %q in webhook rule", baseGroup),
				})
			}
		}
	}
}

func scanTextLines(file, content, baseGroup, baseDashed, targetGroup, targetDashed string, allowlist []config.AllowlistEntry, report *ResidualAuditReport) {
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		if isAllowlisted(line, allowlist) {
			continue
		}
		if hasResidual(line, baseGroup, baseDashed, targetGroup, targetDashed) {
			report.Findings = append(report.Findings, ResidualFinding{
				File:   file,
				Line:   idx + 1,
				Detail: strings.TrimSpace(line),
			})
		}
	}
}

func hasResidual(s, baseGroup, baseDashed, targetGroup, targetDashed string) bool {
	masked := strings.ReplaceAll(s, targetGroup, "__PREVIEW_TARGET_GROUP__")
	masked = strings.ReplaceAll(masked, targetDashed, "__PREVIEW_TARGET_GROUP_DASHED__")
	return strings.Contains(masked, baseGroup) || strings.Contains(masked, baseDashed)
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
