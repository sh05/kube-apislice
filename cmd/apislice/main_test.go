package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sh05/kube-apislice/internal/doctor"
	"github.com/sh05/kube-apislice/internal/version"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out), runErr
}

func TestCmdVersionJSON(t *testing.T) {
	out, err := captureStdout(t, func() error {
		return cmdVersion([]string{"--json"})
	})
	if err != nil {
		t.Fatalf("cmdVersion --json failed: %v", err)
	}
	var info version.Info
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("unmarshal version JSON %q: %v", out, err)
	}
	if info.Version == "" || info.GoVersion == "" {
		t.Fatalf("unexpected version info: %+v", info)
	}
}

func TestCmdRenderShardEmitCR(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	_, err = captureStdout(t, func() error {
		return cmdRender(context.Background(), []string{
			"--id", "pr-cli",
			"--mode", "shard",
			"--source", srcDir,
			"--tenant-namespaces", "team-alpha",
			"--emit-cr",
			"--out", outDir,
		})
	})
	if err != nil {
		t.Fatalf("cmdRender --emit-cr failed: %v", err)
	}
	for _, name := range []string{
		"preview-record.json",
		"previewslice-bundle-cm.yaml",
		"previewslice-cr.yaml",
		"previewslice.yaml",
	} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("expected non-empty output file %s, err=%v", name, err)
		}
	}
}

func TestCmdDoctorOfflineJSON(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdDoctor(context.Background(), []string{
			"--source", srcDir,
			"--json",
		})
	})
	if err != nil {
		t.Fatalf("cmdDoctor --json failed: %v\nout=%s", err, out)
	}
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal doctor JSON %q: %v", out, err)
	}
	if !rep.OK {
		t.Fatalf("expected doctor OK=true, got %+v", rep)
	}
}

func TestCmdFlagValidation(t *testing.T) {
	ctx := context.Background()
	if err := cmdRender(ctx, []string{}); err == nil || !strings.Contains(err.Error(), "--id") {
		t.Fatalf("expected missing --id/--out error, got %v", err)
	}
	if err := cmdStatus(ctx, []string{"--id", "pr-a", "--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on status, got %v", err)
	}
	if err := cmdList(ctx, []string{"--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on list, got %v", err)
	}
	if err := cmdDoctor(ctx, []string{"--json", "--markdown"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutual exclusion error on doctor, got %v", err)
	}
}

func TestCmdInitAndCompletion(t *testing.T) {
	srcDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "app-operator"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return cmdInit([]string{"--source", srcDir, "--out", "-"})
	})
	if err != nil {
		t.Fatalf("cmdInit --out - failed: %v", err)
	}
	if !strings.Contains(out, "baseGroup: workloads.example.io") || !strings.Contains(out, "schemas/apislice.schema.json") {
		t.Fatalf("unexpected cmdInit output:\n%s", out)
	}

	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := captureStdout(t, func() error {
			return cmdCompletion([]string{shell})
		})
		if err != nil || !strings.Contains(script, "doctor") || !strings.Contains(script, "completion") {
			t.Fatalf("cmdCompletion %s failed: err=%v out=%s", shell, err, script)
		}
	}
	if err := cmdCompletion([]string{"powershell"}); err == nil {
		t.Fatal("expected unsupported shell error")
	}
}
