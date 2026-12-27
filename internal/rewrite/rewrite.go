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
	BaselineDir    string
	OutputDir      string
	RewrittenFiles []string
}

var (
	groupNameMarkerRe = regexp.MustCompile(`(\+groupName=)(\S+)`)
	apiVersionRe      = regexp.MustCompile(`(apiVersion:\s*)([^\s#]+)`)
)

// Rewrite copies SourceDir into BaselineDir and OutputDir, runs controller-gen on BaselineDir,
// rewrites API group references in OutputDir, and regenerates deepcopy/CRD/RBAC/webhook manifests.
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

	targetGroup := config.TargetGroup(opts.PreviewID, opts.Target.BaseGroup)
	baseDashed := config.GroupDashed(opts.Target.BaseGroup)
	targetDashed := config.GroupDashed(targetGroup)

	if err := resetAndCopyDir(opts.SourceDir, opts.BaselineDir); err != nil {
		return nil, fmt.Errorf("copy baseline workspace: %w", err)
	}
	if err := resetAndCopyDir(opts.SourceDir, opts.OutputDir); err != nil {
		return nil, fmt.Errorf("copy output workspace: %w", err)
	}

	if err := runControllerGen(ctx, controllerGen, opts.BaselineDir); err != nil {
		return nil, fmt.Errorf("run controller-gen on baseline: %w", err)
	}

	var rewritten []string
	for _, rel := range opts.Target.GoReferenceFiles {
		path := filepath.Join(opts.OutputDir, rel)
		changed, err := rewriteGoFile(path, opts.Target.BaseGroup, targetGroup, baseDashed, targetDashed)
		if err != nil {
			return nil, fmt.Errorf("rewrite %s: %w", rel, err)
		}
		if changed {
			rewritten = append(rewritten, rel)
		}
	}

	sampleDir := filepath.Join(opts.OutputDir, "config", "samples")
	sampleFiles, err := rewriteSampleDir(sampleDir, opts.Target.BaseGroup, targetGroup, opts.Target.Version)
	if err != nil {
		return nil, fmt.Errorf("rewrite samples: %w", err)
	}
	rewritten = append(rewritten, sampleFiles...)

	oldCRD := filepath.Join(opts.OutputDir, "config", "crd", "bases", config.PreviewCRDFilename(opts.Target.BaseGroup, opts.Target.Plural))
	if err := os.Remove(oldCRD); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("remove old CRD %s: %w", oldCRD, err)
	}

	if err := runControllerGen(ctx, controllerGen, opts.OutputDir); err != nil {
		return nil, fmt.Errorf("run controller-gen on rewritten output: %w", err)
	}

	return &RewriteResult{
		PreviewID:      opts.PreviewID,
		BaseGroup:      opts.Target.BaseGroup,
		TargetGroup:    targetGroup,
		BaselineDir:    opts.BaselineDir,
		OutputDir:      opts.OutputDir,
		RewrittenFiles: rewritten,
	}, nil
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

func runControllerGen(ctx context.Context, bin, dir string) error {
	args := []string{
		`object`, `paths=./api/...`,
		`crd`, `paths=./api/...`, `output:crd:artifacts:config=config/crd/bases`,
		`rbac:roleName=app-operator-role`, `paths=./internal/...`, `output:rbac:artifacts:config=config/rbac`,
		`webhook`, `paths=./internal/...`, `output:webhook:artifacts:config=config/webhook`,
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("controller-gen failed in %s: %w\n%s", dir, err, string(out))
	}
	return nil
}

func rewriteGoFile(path, baseGroup, targetGroup, baseDashed, targetDashed string) (bool, error) {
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

	// 1. Rewrite schema.GroupVersion{Group: "<baseGroup>"} string literals via AST.
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "GroupVersion" {
			return true
		}
		for _, elt := range lit.Elts {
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
			if val.Value == `"`+baseGroup+`"` {
				addEdit(val.Pos(), val.End(), `"`+targetGroup+`"`)
			}
		}
		return true
	})

	// 2. Rewrite kubebuilder markers inside comments.
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			orig := c.Text
			updated := rewriteKubebuilderComment(orig, baseGroup, targetGroup, baseDashed, targetDashed)
			if updated != orig {
				addEdit(c.Pos(), c.End(), updated)
			}
		}
	}

	if len(edits) == 0 {
		return false, nil
	}

	// Apply edits in descending offset order to keep earlier offsets valid.
	for i := 0; i < len(edits); i++ {
		for j := i + 1; j < len(edits); j++ {
			if edits[j].start > edits[i].start {
				edits[i], edits[j] = edits[j], edits[i]
			}
		}
	}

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

func rewriteKubebuilderComment(text, baseGroup, targetGroup, baseDashed, targetDashed string) string {
	switch {
	case strings.Contains(text, "+groupName="):
		return groupNameMarkerRe.ReplaceAllStringFunc(text, func(m string) string {
			sub := groupNameMarkerRe.FindStringSubmatch(m)
			if len(sub) == 3 && sub[2] == baseGroup {
				return sub[1] + targetGroup
			}
			return m
		})
	case strings.Contains(text, "+kubebuilder:rbac:"):
		return strings.ReplaceAll(text, "groups="+baseGroup, "groups="+targetGroup)
	case strings.Contains(text, "+kubebuilder:webhook:"):
		updated := strings.ReplaceAll(text, baseGroup, targetGroup)
		updated = strings.ReplaceAll(updated, baseDashed, targetDashed)
		return updated
	default:
		return text
	}
}

func rewriteSampleDir(sampleDir, baseGroup, targetGroup, version string) ([]string, error) {
	entries, err := os.ReadDir(sampleDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	oldAV := baseGroup + "/" + version
	newAV := targetGroup + "/" + version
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
			if len(sub) == 3 && sub[2] == oldAV {
				return sub[1] + newAV
			}
			return m
		})
		if updated != string(data) {
			if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
				return nil, err
			}
			changed = append(changed, filepath.Join("config", "samples", e.Name()))
		}
	}
	return changed, nil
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
	defer in.Close()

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
