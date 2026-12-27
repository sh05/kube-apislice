package build

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ImageOptions configures building and optionally loading a Go operator container image.
type ImageOptions struct {
	WorkDir     string
	MainPkg     string
	BinaryRel   string
	Dockerfile  string
	Image       string
	KindCluster string
}

// DetectDockerArch returns the Go GOARCH corresponding to the local Docker daemon architecture.
func DetectDockerArch(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "info", "--format", "{{.Architecture}}")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("detect docker architecture: %w", err)
	}
	arch := strings.TrimSpace(string(out))
	switch arch {
	case "aarch64", "arm64":
		return "arm64", nil
	case "x86_64", "amd64":
		return "amd64", nil
	default:
		return "", fmt.Errorf("unsupported docker architecture %q", arch)
	}
}

// BuildAndLoad compiles a static Linux binary, builds the Docker image, and optionally loads it into kind.
func BuildAndLoad(ctx context.Context, opts ImageOptions) error {
	if opts.MainPkg == "" {
		opts.MainPkg = "./cmd/main.go"
	}
	if opts.BinaryRel == "" {
		opts.BinaryRel = filepath.Join("bin", "manager")
	}
	if opts.Dockerfile == "" {
		opts.Dockerfile = "Dockerfile"
	}

	arch, err := DetectDockerArch(ctx)
	if err != nil {
		return err
	}

	binPath := filepath.Join(opts.WorkDir, opts.BinaryRel)
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		return err
	}

	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", opts.BinaryRel, opts.MainPkg)
	buildCmd.Dir = opts.WorkDir
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build failed in %s: %w\n%s", opts.WorkDir, err, string(out))
	}

	dockerCmd := exec.CommandContext(ctx, "docker", "build", "-f", opts.Dockerfile, "-t", opts.Image, ".")
	dockerCmd.Dir = opts.WorkDir
	if out, err := dockerCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker build %s failed: %w\n%s", opts.Image, err, string(out))
	}

	if opts.KindCluster != "" {
		loadCmd := exec.CommandContext(ctx, "kind", "load", "docker-image", opts.Image, "--name", opts.KindCluster)
		if out, err := loadCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("kind load %s into %s failed: %w\n%s", opts.Image, opts.KindCluster, err, string(out))
		}
	}
	return nil
}
