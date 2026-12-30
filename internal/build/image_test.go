package build

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildAndLoadValidation(t *testing.T) {
	ctx := context.Background()

	// Invalid platform string fails fast before invoking go/docker.
	for _, bad := range []string{"linux", "linux/", "amd64"} {
		err := BuildAndLoad(ctx, ImageOptions{
			WorkDir:  t.TempDir(),
			Image:    "example.local/test:v1",
			Platform: bad,
		})
		if err == nil || !strings.Contains(err.Error(), "invalid platform") {
			t.Fatalf("platform %q: expected invalid platform error, got %v", bad, err)
		}
	}

	// Default MainPkg/BinaryRel/Dockerfile are applied and failure surfaces go build error cleanly.
	err := BuildAndLoad(ctx, ImageOptions{
		WorkDir:  filepath.Join(t.TempDir(), "empty-op"),
		Image:    "example.local/test:v1",
		Platform: "linux/amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "go build failed") {
		t.Fatalf("expected go build failure on empty WorkDir, got %v", err)
	}
}
