package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sh05/kube-apislice/internal/build"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/guardrail"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/rewrite"
	"github.com/sh05/kube-apislice/internal/state"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "render":
		err = cmdRender(ctx, os.Args[2:])
	case "apply":
		err = cmdApply(ctx, os.Args[2:])
	case "wait":
		err = cmdWait(ctx, os.Args[2:])
	case "delete":
		err = cmdDelete(ctx, os.Args[2:])
	case "status":
		err = cmdStatus(ctx, os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: apislice <command> [flags]

commands:
  render  Rewrite API group, run diff/residual/guardrail checks, write KEP-3659 ApplySet manifests offline
  apply   Rewrite, audit, validate, build/load image, apply multi-tenant slice, and prune removed members
  wait    Wait until CRD, controller rollout, webhook endpoints, and tenant DryRun probe are ready
  delete  Two-phase teardown (CRs + controller-created runtime NSs -> ApplySet members -> parent)
  status  Show ApplySet ID, system/tenant/runtime namespaces, CR count, pod health, and verification scope`)
}

type preparedSlice struct {
	Target         *config.TargetConfig
	RewriteResult  *rewrite.RewriteResult
	DiffReport     *rewrite.DiffAuditReport
	ResidualReport *rewrite.ResidualAuditReport
	Bundle         *manifest.Bundle
	RenderedFiles  map[string][]byte
	Record         *state.PreviewRecord
}

func parseTenants(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return append([]string(nil), config.DefaultTenantNamespaces...)
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func prepareSlice(ctx context.Context, id, sourceDir, workRoot, image, controllerGen string, tenants []string) (*preparedSlice, error) {
	if err := config.ValidatePreviewID(id); err != nil {
		return nil, err
	}
	target, err := config.LoadTargetConfig(sourceDir)
	if err != nil {
		return nil, err
	}
	baselineDir := filepath.Join(workRoot, "baseline")
	outputDir := filepath.Join(workRoot, "rewritten")
	rwRes, err := rewrite.Rewrite(ctx, rewrite.Options{
		SourceDir:         sourceDir,
		BaselineDir:       baselineDir,
		OutputDir:         outputDir,
		PreviewID:         id,
		Target:            target,
		ControllerGenPath: controllerGen,
	})
	if err != nil {
		return nil, fmt.Errorf("rewrite: %w", err)
	}

	diffReport, err := rewrite.DiffAudit(baselineDir, outputDir, target.BaseGroup, rwRes.TargetGroup, target.Plural)
	if err != nil {
		return nil, fmt.Errorf("diff audit error: %w", err)
	}
	if !diffReport.Passed() {
		raw, _ := json.MarshalIndent(diffReport, "", "  ")
		return nil, fmt.Errorf("diff audit failed:\n%s", string(raw))
	}

	systemNS := config.SystemNamespace(id)
	tlsBundle, err := certs.GenerateWebhookTLS(config.WebhookServiceName, systemNS)
	if err != nil {
		return nil, fmt.Errorf("generate webhook TLS: %w", err)
	}

	bundle, err := manifest.BuildBundle(manifest.BuildOptions{
		PreviewID:        id,
		OutputDir:        outputDir,
		Target:           target,
		Image:            image,
		TLS:              tlsBundle,
		TenantNamespaces: tenants,
	})
	if err != nil {
		return nil, fmt.Errorf("build bundle: %w", err)
	}

	if err := guardrail.ValidateBundle(bundle, target.BaseGroup, rwRes.TargetGroup, id, target.Plural); err != nil {
		return nil, err
	}

	rendered, err := bundle.RenderYAMLFiles()
	if err != nil {
		return nil, fmt.Errorf("render manifests: %w", err)
	}

	residualReport, err := rewrite.ResidualAudit(outputDir, target, rwRes.TargetGroup, rendered)
	if err != nil {
		return nil, fmt.Errorf("residual audit error: %w", err)
	}
	if !residualReport.Passed() {
		raw, _ := json.MarshalIndent(residualReport, "", "  ")
		return nil, fmt.Errorf("residual audit failed:\n%s", string(raw))
	}

	rec := &state.PreviewRecord{
		PreviewID:         id,
		ApplySetID:        bundle.ApplySetID,
		BaseGroup:         target.BaseGroup,
		TargetGroup:       rwRes.TargetGroup,
		Version:           target.Version,
		Kind:              target.Kind,
		Plural:            target.Plural,
		SystemNamespace:   bundle.SystemNSName,
		TenantNamespaces:  bundle.TenantNSNames,
		NamespacePrefix:   bundle.NamespacePrefix,
		Image:             image,
		Phase:             state.PhaseApplying,
		Members:           bundle.MemberRefs(),
		OwnedResources:    state.NewOwnedResources(id, rwRes.TargetGroup, target.Plural, bundle.TenantNSNames),
		VerificationScope: state.NewVerificationScope(target.BaseGroup, rwRes.TargetGroup, target.Version, target.Kind),
	}

	return &preparedSlice{
		Target:         target,
		RewriteResult:  rwRes,
		DiffReport:     diffReport,
		ResidualReport: residualReport,
		Bundle:         bundle,
		RenderedFiles:  rendered,
		Record:         rec,
	}, nil
}

func cmdRender(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	source := fs.String("source", "examples/app-operator", "Source operator directory")
	out := fs.String("out", "", "Output directory for rendered manifests and audit reports")
	image := fs.String("image", "", "Container image tag for the slice operator")
	tenants := fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" || *out == "" {
		return fmt.Errorf("--id and --out are required")
	}
	if *image == "" {
		*image = "example.local/app-operator:" + *id
	}

	prep, err := prepareSlice(ctx, *id, *source, *out, *image, *controllerGen, parseTenants(*tenants))
	if err != nil {
		return err
	}

	manifestDir := filepath.Join(*out, "manifests")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return err
	}
	for name, data := range prep.RenderedFiles {
		if err := os.WriteFile(filepath.Join(manifestDir, name), data, 0o644); err != nil {
			return err
		}
	}
	if err := writeJSON(filepath.Join(*out, "diff-audit.json"), prep.DiffReport); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(*out, "residual-audit.json"), prep.ResidualReport); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(*out, "preview-record.json"), prep.Record); err != nil {
		return err
	}
	fmt.Printf("rendered apislice %s (applySet=%s group=%s systemNS=%s tenantNS=%v substitutions=%d manifests=%d)\n",
		*id, prep.Record.ApplySetID, prep.RewriteResult.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, prep.DiffReport.TotalSubstitutions, len(prep.RenderedFiles))
	return nil
}

func cmdApply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	source := fs.String("source", "examples/app-operator", "Source operator directory")
	image := fs.String("image", "", "Container image tag for the slice operator")
	tenants := fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names")
	kindCluster := fs.String("kind-cluster", "", "If set, loads the built image into this kind cluster")
	skipBuild := fs.Bool("skip-build", false, "Skip building and loading the container image")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	workDir := fs.String("work-dir", "", "Optional directory for intermediate rewrite artifacts (defaults to temp dir)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" {
		return fmt.Errorf("--id is required")
	}
	if *image == "" {
		*image = "example.local/app-operator:" + *id
	}

	ws := *workDir
	if ws == "" {
		tmp, err := os.MkdirTemp("", "apislice-"+*id+"-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		ws = tmp
	}

	prep, err := prepareSlice(ctx, *id, *source, ws, *image, *controllerGen, parseTenants(*tenants))
	if err != nil {
		return err
	}

	if !*skipBuild {
		fmt.Printf("building image %s from rewritten workspace...\n", *image)
		if err := build.BuildAndLoad(ctx, build.ImageOptions{
			WorkDir:     prep.RewriteResult.OutputDir,
			Image:       *image,
			KindCluster: *kindCluster,
		}); err != nil {
			return err
		}
	}

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	if err := kube.Apply(ctx, clients, prep.Bundle, prep.Record); err != nil {
		return err
	}
	fmt.Printf("applied apislice %s (applySet=%s group=%s systemNS=%s tenantNS=%v image=%s)\n",
		*id, prep.Record.ApplySetID, prep.Record.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, *image)
	return nil
}

func cmdWait(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	timeout := fs.Duration("timeout", 120*time.Second, "Maximum wait duration")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit PreviewRecord as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	rec, err := state.Load(ctx, clients.Kube, *id)
	if err != nil {
		return err
	}
	if err := kube.Wait(ctx, clients, rec, *timeout); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(rec)
	}
	fmt.Printf("apislice %s is %s (applySet=%s group=%s systemNS=%s tenantNS=%v)\n",
		rec.PreviewID, rec.Phase, rec.ApplySetID, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces)
	printScope(rec.VerificationScope)
	return nil
}

func cmdDelete(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	timeout := fs.Duration("timeout", 90*time.Second, "Maximum wait duration for CR / runtime namespace / CRD / namespace teardown")
	keepRecord := fs.Bool("keep-record", false, "Keep PreviewRecord / ApplySet parent ConfigMap after deletion")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit result / stall diagnostics as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	rec, delErr := kube.Delete(ctx, clients, kube.DeleteOptions{
		PreviewID:  *id,
		Timeout:    *timeout,
		KeepRecord: *keepRecord,
	})
	if delErr != nil {
		var stallErr *kube.StallError
		if *jsonOut && errors.As(delErr, &stallErr) {
			_ = printJSON(rec)
		}
		return delErr
	}
	if *jsonOut {
		return printJSON(map[string]any{
			"previewID": *id,
			"deleted":   true,
		})
	}
	fmt.Printf("deleted apislice %s cleanly (group=%s systemNS=%s tenantNS=%v)\n",
		rec.PreviewID, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces)
	return nil
}

type statusOutput struct {
	Record                   *state.PreviewRecord  `json:"record"`
	LiveCRCount              int                   `json:"liveCRCount"`
	ManagedRuntimeNamespaces []string              `json:"managedRuntimeNamespaces,omitempty"`
	ControllerPods           []state.PodHealthInfo `json:"controllerPods,omitempty"`
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit status as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	rec, err := state.Load(ctx, clients.Kube, *id)
	if err != nil {
		return err
	}

	gvr := schema.GroupVersionResource{Group: rec.TargetGroup, Version: rec.Version, Resource: rec.Plural}
	crCount := 0
	if list, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{}); err == nil {
		crCount = len(list.Items)
	} else if !apierrors.IsNotFound(err) {
		return err
	}

	runtimeNSs, err := kube.ManagedRuntimeNamespaces(ctx, clients, *id)
	if err != nil {
		return err
	}

	var podInfos []state.PodHealthInfo
	if pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=" + config.OperatorDeploymentName,
	}); err == nil {
		for _, p := range pods.Items {
			ready := false
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					ready = true
				}
			}
			podInfos = append(podInfos, state.PodHealthInfo{
				Namespace: p.Namespace,
				Name:      p.Name,
				Phase:     string(p.Status.Phase),
				Ready:     ready,
			})
		}
	}

	out := statusOutput{
		Record:                   rec,
		LiveCRCount:              crCount,
		ManagedRuntimeNamespaces: runtimeNSs,
		ControllerPods:           podInfos,
	}
	if *jsonOut {
		return printJSON(out)
	}
	fmt.Printf("apislice: %s\napplySetID: %s\nphase: %s\ngroup: %s\nsystemNS: %s\ntenantNS: %v\nmanagedRuntimeNS: %v\nimage: %s\nliveCRs: %d\n",
		rec.PreviewID, rec.ApplySetID, rec.Phase, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces, runtimeNSs, rec.Image, crCount)
	printScope(rec.VerificationScope)
	if rec.StallDiagnostics != nil {
		fmt.Printf("stallDiagnostics: phase=%s reason=%s remainingCRs=%d remainingRuntimeNS=%v\n",
			rec.StallDiagnostics.StalledPhase, rec.StallDiagnostics.Reason, len(rec.StallDiagnostics.RemainingCRs), rec.StallDiagnostics.RemainingManagedNamespaces)
	}
	return nil
}

func printScope(scope state.VerificationScope) {
	fmt.Println("verifiedAgainstStaging:")
	for _, s := range scope.VerifiedAgainstStaging {
		fmt.Printf("  - %s\n", s)
	}
	fmt.Println("outOfScope:")
	for _, s := range scope.OutOfScope {
		fmt.Printf("  - %s\n", s)
	}
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}
