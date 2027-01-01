package rewrite

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/sh05/kube-apislice/internal/config"
)

// Options configures a rewrite + code generation run.
type Options struct {
	SourceDir         string
	BaselineDir       string
	OutputDir         string
	PreviewID         string
	Target            *config.TargetConfig
	ControllerGenPath string
}

// RewriteResult summarizes what Rewrite produced.
type RewriteResult struct {
	PreviewID      string
	BaseGroup      string
	TargetGroup    string
	GroupMap       config.GroupMap
	BaselineDir    string
	OutputDir      string
	RewrittenFiles []string
}

var (
	groupNameMarkerRe = regexp.MustCompile(`(\+groupName=)(\S+)`)
	rbacGroupsRe      = regexp.MustCompile(`groups=([^,\s]+)`)
	apiVersionRe      = regexp.MustCompile(`(apiVersion:\s*)([^\s#]+)`)
)

// Rewrite copies SourceDir into BaselineDir and OutputDir, runs controller-gen on BaselineDir,
// rewrites API group references in OutputDir (Go AST, markers, samples, Kustomize YAML), and
// regenerates deepcopy/CRD/RBAC/webhook manifests.
func Rewrite(ctx context.Context, opts Options) (*RewriteResult, error) {
	if opts.Target == nil {
		return nil, fmt.Errorf("target config is required")
	}
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	controllerGen, err := resolveControllerGen(opts.ControllerGenPath)
	if err != nil {
		return nil, err
	}

	gm := opts.Target.GroupMap(opts.PreviewID, config.ModeGroup)
	pairs := gm.PairsLongestFirst()
	targetGroup := gm.TargetGroupFor(opts.Target.BaseGroup)

	if err := resetAndCopyDir(opts.SourceDir, opts.BaselineDir); err != nil {
		return nil, fmt.Errorf("copy baseline workspace: %w", err)
	}
	if err := resetAndCopyDir(opts.SourceDir, opts.OutputDir); err != nil {
		return nil, fmt.Errorf("copy output workspace: %w", err)
	}

	if err := runControllerGen(ctx, controllerGen, opts.BaselineDir, opts.Target); err != nil {
		return nil, fmt.Errorf("run controller-gen on baseline: %w", err)
	}

	goFiles, err := expandGoReferenceFiles(opts.OutputDir, opts.Target.GoReferenceFiles)
	if err != nil {
		return nil, fmt.Errorf("expand goReferenceFiles: %w", err)
	}

	var rewritten []string
	for _, rel := range goFiles {
		path := filepath.Join(opts.OutputDir, rel)
		changed, err := rewriteGoFile(path, gm, pairs)
		if err != nil {
			return nil, fmt.Errorf("rewrite %s: %w", rel, err)
		}
		if changed {
			rewritten = append(rewritten, rel)
		}
	}

	sampleDir := filepath.Join(opts.OutputDir, opts.Target.SamplesDir())
	sampleFiles, err := rewriteSampleDir(sampleDir, opts.Target.SamplesDir(), pairs, opts.Target.AllVersions())
	if err != nil {
		return nil, fmt.Errorf("rewrite samples: %w", err)
	}
	rewritten = append(rewritten, sampleFiles...)

	kustomizeFiles, err := rewriteKustomizeYAML(opts.OutputDir, opts.Target, pairs)
	if err != nil {
		return nil, fmt.Errorf("rewrite kustomize manifests: %w", err)
	}
	rewritten = append(rewritten, kustomizeFiles...)

	if err := removeBaseCRDFiles(filepath.Join(opts.OutputDir, opts.Target.CRDBasesDir()), gm.BaseGroups()); err != nil {
		return nil, err
	}

	if err := runControllerGen(ctx, controllerGen, opts.OutputDir, opts.Target); err != nil {
		return nil, fmt.Errorf("run controller-gen on rewritten output: %w", err)
	}

	return &RewriteResult{
		PreviewID:      opts.PreviewID,
		BaseGroup:      opts.Target.BaseGroup,
		TargetGroup:    targetGroup,
		GroupMap:       gm,
		BaselineDir:    opts.BaselineDir,
		OutputDir:      opts.OutputDir,
		RewrittenFiles: rewritten,
	}, nil
}

func expandGoReferenceFiles(root string, patterns []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, pat := range patterns {
		pat = filepath.ToSlash(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		if strings.HasSuffix(pat, "/...") {
			sub := strings.TrimSuffix(pat, "/...")
			sub = strings.TrimPrefix(sub, "./")
			dir := filepath.Join(root, filepath.FromSlash(sub))
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				continue
			}
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					if d.Name() == ".git" || d.Name() == "bin" {
						return filepath.SkipDir
					}
					return nil
				}
				name := d.Name()
				if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "zz_generated.deepcopy.go" {
					return nil
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				if !seen[rel] {
					seen[rel] = true
					out = append(out, rel)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			continue
		}
		rel := filepath.FromSlash(strings.TrimPrefix(pat, "./"))
		if !seen[rel] {
			seen[rel] = true
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out, nil
}

func removeBaseCRDFiles(crdBasesDir string, baseGroups []string) error {
	entries, err := os.ReadDir(crdBasesDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read CRD bases dir %s: %w", crdBasesDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		for _, bg := range baseGroups {
			if strings.HasPrefix(e.Name(), bg+"_") {
				p := filepath.Join(crdBasesDir, e.Name())
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove old CRD %s: %w", p, err)
				}
				break
			}
		}
	}
	return nil
}

func resolveControllerGen(configured string) (string, error) {
	if configured != "" {
		abs, err := filepath.Abs(configured)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(abs); err != nil {
			return "", fmt.Errorf("controller-gen not found at %s: %w", abs, err)
		}
		return abs, nil
	}
	if local, err := filepath.Abs(filepath.Join("bin", "controller-gen")); err == nil {
		if _, statErr := os.Stat(local); statErr == nil {
			return local, nil
		}
	}
	found, err := exec.LookPath("controller-gen")
	if err != nil {
		return "", fmt.Errorf("controller-gen not found (install into ./bin/controller-gen or pass --controller-gen): %w", err)
	}
	return found, nil
}

func runControllerGen(ctx context.Context, bin, dir string, target *config.TargetConfig) error {
	cg := target.EffectiveControllerGen()
	crdBasesDir := filepath.ToSlash(target.CRDBasesDir())
	rbacDir := filepath.ToSlash(filepath.Dir(target.RBACFile()))
	webhookDir := filepath.ToSlash(filepath.Dir(target.WebhookFile()))

	// Stage 1: deepcopy generation so subsequent CRD/RBAC/webhook stages see fresh generated methods.
	objCmd := exec.CommandContext(ctx, bin, "object", "paths="+cg.APIPaths)
	objCmd.Dir = dir
	if out, err := objCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("controller-gen object failed in %s: %w\n%s", dir, err, string(out))
	}

	// Stage 2: CRD, RBAC, and webhook generation.
	args := []string{
		"crd", "paths=" + cg.APIPaths, "output:crd:artifacts:config=" + crdBasesDir,
		"rbac:roleName=" + cg.RBACRoleName, "paths=" + cg.InternalPaths, "output:rbac:artifacts:config=" + rbacDir,
		"webhook", "paths=" + cg.InternalPaths, "output:webhook:artifacts:config=" + webhookDir,
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("controller-gen failed in %s: %w\n%s", dir, err, string(out))
	}
	return nil
}

func rewriteGoFile(path string, gm config.GroupMap, pairs []config.GroupPair) (bool, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return false, fmt.Errorf("invalid Go syntax before rewrite: %w", err)
	}

	type edit struct {
		start int
		end   int
		text  string
	}
	var edits []edit
	addEdit := func(startPos, endPos token.Pos, text string) {
		s := fset.Position(startPos).Offset
		e := fset.Position(endPos).Offset
		edits = append(edits, edit{start: s, end: e, text: text})
	}
	matchGroupLit := func(raw string) (string, bool) {
		for _, p := range pairs {
			if raw == `"`+p.BaseGroup+`"` || raw == "`"+p.BaseGroup+"`" {
				return p.TargetGroup, true
			}
		}
		return "", false
	}

	// 1. Rewrite schema.GroupVersion{,Kind,Resource} / GroupResource {Group: "<baseGroup>"} and const/var GroupName/Group/APIGroup literals via AST.
	targetLitTypes := map[string]bool{
		"GroupVersion":         true,
		"GroupVersionKind":     true,
		"GroupResource":        true,
		"GroupVersionResource": true,
	}
	targetVarNames := map[string]bool{
		"GroupName": true,
		"Group":     true,
		"APIGroup":  true,
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			sel, ok := node.Type.(*ast.SelectorExpr)
			if !ok || !targetLitTypes[sel.Sel.Name] {
				return true
			}
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || key.Name != "Group" {
					continue
				}
				val, ok := kv.Value.(*ast.BasicLit)
				if !ok || val.Kind != token.STRING {
					continue
				}
				if tg, matched := matchGroupLit(val.Value); matched {
					addEdit(val.Pos(), val.End(), `"`+tg+`"`)
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if !targetVarNames[name.Name] || i >= len(node.Values) {
					continue
				}
				val, ok := node.Values[i].(*ast.BasicLit)
				if !ok || val.Kind != token.STRING {
					continue
				}
				if tg, matched := matchGroupLit(val.Value); matched {
					addEdit(val.Pos(), val.End(), `"`+tg+`"`)
				}
			}
		}
		return true
	})

	// 2. Rewrite kubebuilder markers inside comments.
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			orig := c.Text
			updated := rewriteKubebuilderComment(orig, gm, pairs)
			if updated != orig {
				addEdit(c.Pos(), c.End(), updated)
			}
		}
	}

	if len(edits) == 0 {
		return false, nil
	}

	// Apply edits in descending offset order to keep earlier offsets valid.
	sort.Slice(edits, func(i, j int) bool {
		return edits[i].start > edits[j].start
	})

	out := string(src)
	for _, ed := range edits {
		out = out[:ed.start] + ed.text + out[ed.end:]
	}

	// Verify rewritten Go file still parses cleanly.
	checkFset := token.NewFileSet()
	if _, err := parser.ParseFile(checkFset, path, out, parser.ParseComments); err != nil {
		return false, fmt.Errorf("invalid Go syntax after rewrite: %w", err)
	}

	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func rewriteKubebuilderComment(text string, gm config.GroupMap, pairs []config.GroupPair) string {
	switch {
	case strings.Contains(text, "+groupName="):
		return groupNameMarkerRe.ReplaceAllStringFunc(text, func(m string) string {
			sub := groupNameMarkerRe.FindStringSubmatch(m)
			if len(sub) == 3 && gm.HasBaseGroup(sub[2]) {
				return sub[1] + gm.TargetGroupFor(sub[2])
			}
			return m
		})
	case strings.Contains(text, "+kubebuilder:rbac:"):
		return rbacGroupsRe.ReplaceAllStringFunc(text, func(m string) string {
			sub := rbacGroupsRe.FindStringSubmatch(m)
			if len(sub) != 2 {
				return m
			}
			parts := strings.Split(sub[1], ";")
			changed := false
			for i, p := range parts {
				if gm.HasBaseGroup(p) {
					parts[i] = gm.TargetGroupFor(p)
					changed = true
				}
			}
			if !changed {
				return m
			}
			return "groups=" + strings.Join(parts, ";")
		})
	case strings.Contains(text, "+kubebuilder:webhook:"):
		updated := replaceMultiAvoidingTargets(text, pairs, false)
		updated = replaceMultiAvoidingTargets(updated, pairs, true)
		return updated
	default:
		return text
	}
}

func rewriteSampleDir(sampleDir, relSampleDir string, pairs []config.GroupPair, versions []string) ([]string, error) {
	entries, err := os.ReadDir(sampleDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	verSet := map[string]bool{}
	for _, v := range versions {
		verSet[v] = true
	}
	var changed []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		p := filepath.Join(sampleDir, e.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		updated := apiVersionRe.ReplaceAllStringFunc(string(data), func(m string) string {
			sub := apiVersionRe.FindStringSubmatch(m)
			if len(sub) != 3 {
				return m
			}
			for _, pair := range pairs {
				prefix := pair.BaseGroup + "/"
				if strings.HasPrefix(sub[2], prefix) {
					ver := strings.TrimPrefix(sub[2], prefix)
					if len(verSet) == 0 || verSet[ver] {
						return sub[1] + pair.TargetGroup + "/" + ver
					}
				}
			}
			return m
		})
		if updated != string(data) {
			if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
				return nil, err
			}
			changed = append(changed, filepath.Join(relSampleDir, e.Name()))
		}
	}
	return changed, nil
}

func rewriteKustomizeYAML(outputDir string, target *config.TargetConfig, pairs []config.GroupPair) ([]string, error) {
	skipFiles := map[string]bool{
		filepath.Clean(target.RBACFile()):    true,
		filepath.Clean(target.WebhookFile()): true,
	}
	skipDirs := []string{
		filepath.Clean(target.CRDBasesDir()),
		filepath.Clean(target.SamplesDir()),
	}
	isSkippedDir := func(rel string) bool {
		clean := filepath.Clean(rel)
		for _, sd := range skipDirs {
			if clean == sd || strings.HasPrefix(clean, sd+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}

	seen := map[string]bool{}
	var changed []string
	for _, md := range target.ManifestDirs {
		absDir := filepath.Join(outputDir, filepath.Clean(md))
		if _, err := os.Stat(absDir); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(absDir, func(path string, d fs.DirEntry, err error) error {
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
			if seen[rel] || skipFiles[rel] || isSkippedDir(rel) {
				return nil
			}
			seen[rel] = true
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			orig := string(data)
			updated := replaceMultiAvoidingTargets(orig, pairs, false)
			updated = replaceMultiAvoidingTargets(updated, pairs, true)
			if updated != orig {
				if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
					return err
				}
				changed = append(changed, rel)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(changed)
	return changed, nil
}

func replaceMultiAvoidingTargets(s string, pairs []config.GroupPair, dashed bool) string {
	if len(pairs) == 0 {
		return s
	}
	type item struct {
		base        string
		target      string
		placeholder string
	}
	items := make([]item, len(pairs))
	for i, p := range pairs {
		b, t := p.BaseGroup, p.TargetGroup
		if dashed {
			b = config.GroupDashed(b)
			t = config.GroupDashed(t)
		}
		items[i] = item{
			base:        b,
			target:      t,
			placeholder: fmt.Sprintf("\x00__APISLICE_TGT_%d__\x00", i),
		}
	}
	out := s
	for _, it := range items {
		if it.target != "" {
			out = strings.ReplaceAll(out, it.target, it.placeholder)
		}
	}
	for _, it := range items {
		if it.base != "" {
			out = strings.ReplaceAll(out, it.base, it.placeholder)
		}
	}
	for _, it := range items {
		if it.target != "" {
			out = strings.ReplaceAll(out, it.placeholder, it.target)
		}
	}
	return out
}

func resetAndCopyDir(src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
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
		targetPath := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(targetPath, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, targetPath, info.Mode())
	})
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
