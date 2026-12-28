package manifest

import (
	"context"
	"fmt"
	"os/exec"
)

// BuildKustomize renders a Kustomize overlay directory using kustomize (or kubectl kustomize fallback).
func BuildKustomize(ctx context.Context, dir string) ([]byte, error) {
	if bin, err := exec.LookPath("kustomize"); err == nil {
		cmd := exec.CommandContext(ctx, bin, "build", dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("kustomize build %s failed: %w\n%s", dir, err, string(out))
		}
		return out, nil
	}
	if bin, err := exec.LookPath("kubectl"); err == nil {
		cmd := exec.CommandContext(ctx, bin, "kustomize", dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("kubectl kustomize %s failed: %w\n%s", dir, err, string(out))
		}
		return out, nil
	}
	return nil, fmt.Errorf("neither kustomize nor kubectl found in PATH to render %s", dir)
}
