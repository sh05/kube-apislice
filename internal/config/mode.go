package config

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// ResolveMode chooses between ModeGroup and ModeShard.
// Explicit ModeGroup/ModeShard are returned directly.
// ModeAuto inspects API/CRD paths against baseSourceDir or baseRef; if no diff baseline is given,
// it defaults safely to ModeGroup.
func ResolveMode(ctx context.Context, requested SliceMode, sourceDir, baseSourceDir, baseRef string, target *TargetConfig) (SliceMode, string, []string, error) {
	if requested == "" {
		requested = ModeAuto
	}
	switch requested {
	case ModeGroup:
		return ModeGroup, "explicit --mode=group", nil, nil
	case ModeShard:
		return ModeShard, "explicit --mode=shard", nil, nil
	case ModeAuto:
	default:
		return "", "", nil, fmt.Errorf("invalid mode %q", requested)
	}

	diffPaths := []string{"api/", "config/crd/"}
	if target != nil {
		diffPaths = target.EffectiveAPIDiffPaths()
	}

	if strings.TrimSpace(baseSourceDir) != "" {
		changed, err := diffDirsForPaths(baseSourceDir, sourceDir, diffPaths)
		if err != nil {
			return "", "", nil, fmt.Errorf("compare API paths against --base-source %s: %w", baseSourceDir, err)
		}
		if len(changed) > 0 {
			return ModeGroup, fmt.Sprintf("auto: detected %d API/CRD change(s) vs base-source", len(changed)), changed, nil
		}
		return ModeShard, "auto: no API/CRD changes detected vs base-source; using lightweight shard mode", nil, nil
	}

	if strings.TrimSpace(baseRef) != "" {
		changed, err := gitDiffPaths(ctx, sourceDir, baseRef, diffPaths)
		if err != nil {
			return "", "", nil, fmt.Errorf("compare API paths against --base-ref %s: %w", baseRef, err)
		}
		if len(changed) > 0 {
			return ModeGroup, fmt.Sprintf("auto: detected %d API/CRD change(s) vs %s", len(changed), baseRef), changed, nil
		}
		return ModeShard, fmt.Sprintf("auto: no API/CRD changes detected vs %s; using lightweight shard mode", baseRef), nil, nil
	}

	return ModeGroup, "auto: no --base-source or --base-ref provided; defaulting safely to group mode", nil, nil
}

func diffDirsForPaths(baseDir, curDir string, relPaths []string) ([]string, error) {
	baseMap, err := snapshotPaths(baseDir, relPaths)
	if err != nil {
		return nil, err
	}
	curMap, err := snapshotPaths(curDir, relPaths)
	if err != nil {
		return nil, err
	}

	allKeys := map[string]bool{}
	for k := range baseMap {
		allKeys[k] = true
	}
	for k := range curMap {
		allKeys[k] = true
	}

	var changed []string
	for k := range allKeys {
		b, bOK := baseMap[k]
		c, cOK := curMap[k]
		if !bOK || !cOK || !bytes.Equal(b, c) {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	return changed, nil
}

func snapshotPaths(root string, relPaths []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, rp := range relPaths {
		clean := filepath.Clean(strings.TrimSuffix(rp, "/"))
		target := filepath.Join(root, clean)
		info, err := os.Stat(target)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			data, err := os.ReadFile(target)
			if err != nil {
				return nil, err
			}
			out[filepath.ToSlash(clean)] = data
			continue
		}
		err = filepath.WalkDir(target, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "bin" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = data
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func gitDiffPaths(ctx context.Context, dir, baseRef string, relPaths []string) ([]string, error) {
	seen := map[string]bool{}
	addLines := func(raw []byte) {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				seen[line] = true
			}
		}
	}

	diffArgs := append([]string{"diff", "--name-only", baseRef, "--"}, relPaths...)
	diffCmd := exec.CommandContext(ctx, "git", diffArgs...)
	diffCmd.Dir = dir
	diffOut, err := diffCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git %v failed: %w\n%s", diffArgs, err, string(diffOut))
	}
	addLines(diffOut)

	untrackedArgs := append([]string{"ls-files", "--others", "--exclude-standard", "--"}, relPaths...)
	untrackedCmd := exec.CommandContext(ctx, "git", untrackedArgs...)
	untrackedCmd.Dir = dir
	untrackedOut, err := untrackedCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git %v failed: %w\n%s", untrackedArgs, err, string(untrackedOut))
	}
	addLines(untrackedOut)

	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
