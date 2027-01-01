package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/build"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/report"
	"github.com/sh05/kube-apislice/internal/state"
)

func cmdRender(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	sf := registerSliceFlags(fs)
	out := fs.String("out", "", "Output directory for rendered manifests and audit reports")
	buildImage := fs.Bool("build", false, "Build container image from the (rewritten in group mode) source directory")
	pushImage := fs.Bool("push", false, "Push built container image to registry (requires --build)")
	kindCluster := fs.String("kind-cluster", "", "If set with --build, loads the built image into this kind cluster")
	dockerfile := fs.String("dockerfile", "", "Dockerfile path relative to source dir for --build (default Dockerfile)")
	mainPkg := fs.String("main-pkg", "", "Go main package path for --build (default ./cmd/main.go)")
	binaryRel := fs.String("binary-rel", "", "Output binary path relative to source dir for --build (default bin/manager)")
	platform := fs.String("platform", "", "Target image platform for --build (e.g. linux/amd64 or linux/arm64)")
	emitCR := fs.Bool("emit-cr", false, "Emit PreviewSlice CR and BundleConfigMap YAML for apislice-operator submission")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sf.id == "" || *out == "" {
		return fmt.Errorf("--id and --out are required")
	}
	defer withPlatformNamespace(*sf.platformNS)()
	prepOpts, img, err := sf.toPrepareOptions(fs, *out)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepOpts)
	if err != nil {
		return err
	}
	if *buildImage {
		if prep.RewriteStrategy == config.RewriteStrategyManifestOnly {
			return fmt.Errorf("--build is not supported with --rewrite-strategy=manifest-only (pass a pre-built --image)")
		}
		fmt.Printf("building image %s from %s (mode=%s)...\n", img, prep.BuildDir, prep.Mode)
		if err := build.BuildAndLoad(ctx, build.ImageOptions{
			WorkDir:     prep.BuildDir,
			MainPkg:     *mainPkg,
			BinaryRel:   *binaryRel,
			Dockerfile:  *dockerfile,
			Image:       img,
			Platform:    *platform,
			Push:        *pushImage,
			KindCluster: *kindCluster,
		}); err != nil {
			return err
		}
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
	if prep.DiffReport != nil {
		if err := writeJSON(filepath.Join(*out, "diff-audit.json"), prep.DiffReport); err != nil {
			return err
		}
	}
	if prep.ResidualReport != nil {
		if err := writeJSON(filepath.Join(*out, "residual-audit.json"), prep.ResidualReport); err != nil {
			return err
		}
	}
	if err := writeJSON(filepath.Join(*out, "preview-record.json"), prep.Record); err != nil {
		return err
	}
	if *emitCR {
		cm, ps, err := manifest.BuildPreviewSliceSubmissionWithOptions(prep.Bundle, prep.Record, prep.Target, prep.CertTTL, manifest.SubmissionOptions{
			APIProxy: prep.APIProxySpec,
		})
		if err != nil {
			return fmt.Errorf("build PreviewSlice submission: %w", err)
		}
		cmYAML, err := yaml.Marshal(cm)
		if err != nil {
			return fmt.Errorf("marshal BundleConfigMap: %w", err)
		}
		psYAML, err := yaml.Marshal(ps)
		if err != nil {
			return fmt.Errorf("marshal PreviewSlice CR: %w", err)
		}
		if err := os.WriteFile(filepath.Join(*out, "previewslice-bundle-cm.yaml"), cmYAML, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*out, "previewslice-cr.yaml"), psYAML, 0o644); err != nil {
			return err
		}
		combined := make([]byte, 0, len(cmYAML)+len(psYAML)+4)
		combined = append(combined, cmYAML...)
		combined = append(combined, []byte("---\n")...)
		combined = append(combined, psYAML...)
		if err := os.WriteFile(filepath.Join(*out, "previewslice.yaml"), combined, 0o644); err != nil {
			return err
		}
	}
	subs := 0
	if prep.DiffReport != nil {
		subs = prep.DiffReport.TotalSubstitutions
	}
	fmt.Printf("rendered apislice %s (mode=%s applySet=%s group=%s systemNS=%s tenantNS=%v crds=%d substitutions=%d manifests=%d reason=%q)\n",
		*sf.id, prep.Mode, prep.Record.ApplySetID, prep.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, len(prep.Record.CRDs), subs, len(prep.RenderedFiles), prep.ModeReason)
	return nil
}

func cmdDiff(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	sf := registerSliceFlags(fs)
	jsonOut := fs.Bool("json", false, "Emit diff plan as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit diff plan as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	if *sf.id == "" {
		return fmt.Errorf("--id is required")
	}
	tmp, err := os.MkdirTemp("", "apislice-diff-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	prepOpts, img, err := sf.toPrepareOptions(fs, tmp)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepOpts)
	if err != nil {
		return err
	}
	subs := 0
	if prep.DiffReport != nil {
		subs = prep.DiffReport.TotalSubstitutions
	}
	tlsMode := "self-signed"
	issuerStr := ""
	if prepOpts.CertIssuer != nil {
		tlsMode = "cert-manager"
		issuerStr = prepOpts.CertIssuer.String()
	}
	plan := report.DiffPlan{
		PreviewID:            *sf.id,
		Mode:                 prep.Mode,
		ModeReason:           prep.ModeReason,
		ChangedAPIFiles:      prep.ChangedFiles,
		BaseGroup:            prep.Target.BaseGroup,
		TargetGroup:          prep.TargetGroup,
		ApplySetID:           prep.Record.ApplySetID,
		SystemNamespace:      prep.Record.SystemNamespace,
		TenantNamespaces:     prep.Record.TenantNamespaces,
		Image:                img,
		TLSMode:              tlsMode,
		CertIssuer:           issuerStr,
		CertTTL:              prep.CertTTL.String(),
		Substitutions:        subs,
		ManifestCount:        len(prep.RenderedFiles),
		EnforcePSARestricted: prep.Bundle.SystemNamespace != nil && prep.Bundle.SystemNamespace.Labels[config.LabelPSAEnforce] == "restricted",
		NetworkPolicy:        prep.Bundle.NetworkPolicy != nil,
		APIProxy:             prep.Record.APIProxy,
		CRDs:                 prep.Record.CRDs,
		Members:              prep.Record.Members,
		GuardrailPassed:      true,
	}
	if *jsonOut {
		return printJSON(plan)
	}
	if *markdownOut {
		fmt.Print(report.FormatDiffMarkdown(plan))
		return nil
	}
	proxyState := "disabled"
	if plan.APIProxy != nil && plan.APIProxy.Enabled {
		proxyState = fmt.Sprintf("enabled(%s:%d,rewriteNS=%v)", plan.APIProxy.Image, plan.APIProxy.Port, plan.APIProxy.RewriteNamespaces)
	}
	fmt.Printf("apislice diff %s: mode=%s group=%s tls=%s apiProxy=%s applySet=%s systemNS=%s tenantNS=%v substitutions=%d manifests=%d members=%d guardrails=PASS\n",
		plan.PreviewID, plan.Mode, plan.TargetGroup, plan.TLSMode, proxyState, plan.ApplySetID, plan.SystemNamespace, plan.TenantNamespaces, plan.Substitutions, plan.ManifestCount, len(plan.Members))
	return nil
}

func cmdApply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	sf := registerSliceFlags(fs)
	kindCluster := fs.String("kind-cluster", "", "If set, loads the built image into this kind cluster")
	skipBuild := fs.Bool("skip-build", false, "Skip building and loading the container image")
	pushImage := fs.Bool("push", false, "Push built container image to registry")
	dockerfile := fs.String("dockerfile", "", "Dockerfile path relative to source dir (default Dockerfile)")
	mainPkg := fs.String("main-pkg", "", "Go main package path (default ./cmd/main.go)")
	binaryRel := fs.String("binary-rel", "", "Output binary path relative to source dir (default bin/manager)")
	platform := fs.String("platform", "", "Target image platform (e.g. linux/amd64 or linux/arm64)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	workDir := fs.String("work-dir", "", "Optional directory for intermediate rewrite artifacts (defaults to temp dir)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sf.id == "" {
		return fmt.Errorf("--id is required")
	}
	ws := *workDir
	if ws == "" {
		tmp, err := os.MkdirTemp("", "apislice-"+*sf.id+"-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		ws = tmp
	}
	prepOpts, img, err := sf.toPrepareOptions(fs, ws)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepOpts)
	if err != nil {
		return err
	}
	defer withPlatformNamespace(*sf.platformNS)()
	if !*skipBuild && prep.RewriteStrategy != config.RewriteStrategyManifestOnly {
		fmt.Printf("building image %s from %s (mode=%s)...\n", img, prep.BuildDir, prep.Mode)
		if err := build.BuildAndLoad(ctx, build.ImageOptions{
			WorkDir:     prep.BuildDir,
			MainPkg:     *mainPkg,
			BinaryRel:   *binaryRel,
			Dockerfile:  *dockerfile,
			Image:       img,
			Platform:    *platform,
			Push:        *pushImage,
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
	fmt.Printf("applied apislice %s (mode=%s applySet=%s group=%s systemNS=%s tenantNS=%v crds=%d image=%s reason=%q)\n",
		*sf.id, prep.Mode, prep.Record.ApplySetID, prep.Record.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, len(prep.Record.CRDs), img, prep.ModeReason)
	return nil
}

func cmdWait(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	fromPreviewSlice := fs.Bool("from-previewslice", false, "Poll PreviewSlice CR status.phase instead of loading PreviewRecord ConfigMap")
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
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	var rec *state.PreviewRecord
	if *fromPreviewSlice {
		rec, err = waitForPreviewSlice(ctx, clients, *id, *timeout)
		if err != nil {
			return err
		}
	} else {
		rec, err = state.Load(ctx, clients.Kube, *id)
		if err != nil {
			if apierrors.IsForbidden(err) {
				rec, err = waitForPreviewSlice(ctx, clients, *id, *timeout)
				if err != nil {
					return err
				}
			} else {
				return err
			}
		} else if err := kube.Wait(ctx, clients, rec, *timeout); err != nil {
			return err
		}
	}
	if *jsonOut {
		return printJSON(rec)
	}
	fmt.Printf("apislice %s is %s (mode=%s applySet=%s group=%s systemNS=%s tenantNS=%v)\n",
		rec.PreviewID, rec.Phase, rec.EffectiveMode(), rec.ApplySetID, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces)
	printScope(rec.VerificationScope)
	return nil
}

func waitForPreviewSlice(ctx context.Context, clients *kube.Clients, previewID string, timeout time.Duration) (*state.PreviewRecord, error) {
	psGVR := schema.GroupVersionResource{
		Group:    platformv1alpha1.GroupVersion.Group,
		Version:  platformv1alpha1.GroupVersion.Version,
		Resource: "previewslices",
	}
	deadline := time.Now().Add(timeout)
	lastPhase := ""
	lastMessage := ""
	for {
		obj, err := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, previewID, metav1.GetOptions{})
		if err == nil {
			var ps platformv1alpha1.PreviewSlice
			if convErr := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ps); convErr != nil {
				return nil, fmt.Errorf("convert PreviewSlice %s/%s: %w", config.PlatformNamespace, previewID, convErr)
			}
			lastPhase = ps.Status.Phase
			lastMessage = ps.Status.Message
			if lastPhase == string(state.PhaseReady) {
				return statusFromPreviewSlice(&ps).Record, nil
			}
			if lastPhase == string(state.PhaseFailed) {
				return nil, fmt.Errorf("PreviewSlice %s/%s failed: %s", config.PlatformNamespace, previewID, lastMessage)
			}
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get PreviewSlice %s/%s: %w", config.PlatformNamespace, previewID, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for PreviewSlice %s/%s Ready (last phase=%q message=%q)", config.PlatformNamespace, previewID, lastPhase, lastMessage)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func cmdDelete(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	timeout := fs.Duration("timeout", 90*time.Second, "Maximum wait duration for CR / runtime namespace / CRD / namespace teardown")
	keepRecord := fs.Bool("keep-record", false, "Keep PreviewRecord / ApplySet parent ConfigMap after deletion")
	direct := fs.Bool("direct", false, "Bypass PreviewSlice CR delegation and invoke direct teardown even in operator mode")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit result / stall diagnostics as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	if !*direct && !*keepRecord {
		psGVR := schema.GroupVersionResource{
			Group:    platformv1alpha1.GroupVersion.Group,
			Version:  platformv1alpha1.GroupVersion.Version,
			Resource: "previewslices",
		}
		if psObj, getErr := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, *id, metav1.GetOptions{}); getErr == nil {
			if delErr := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Delete(ctx, *id, metav1.DeleteOptions{}); delErr != nil && !apierrors.IsNotFound(delErr) {
				return fmt.Errorf("delete PreviewSlice %s/%s: %w", config.PlatformNamespace, *id, delErr)
			}
			deadline := time.Now().Add(*timeout)
			lastPhase := ""
			lastReason := ""
			for {
				cur, pollErr := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, *id, metav1.GetOptions{})
				if apierrors.IsNotFound(pollErr) {
					if *jsonOut {
						return printJSON(map[string]any{
							"previewID":             *id,
							"deleted":               true,
							"delegatedToOperator":   true,
						})
					}
					mode, _, _ := unstructured.NestedString(psObj.Object, "spec", "mode")
					fmt.Printf("deleted PreviewSlice %s/%s via apislice-operator (mode=%s)\n", config.PlatformNamespace, *id, mode)
					return nil
				}
				if pollErr != nil {
					return fmt.Errorf("wait for PreviewSlice %s/%s deletion: %w", config.PlatformNamespace, *id, pollErr)
				}
				lastPhase, _, _ = unstructured.NestedString(cur.Object, "status", "phase")
				lastReason, _, _ = unstructured.NestedString(cur.Object, "status", "stallReason")
				if time.Now().After(deadline) {
					if rec, loadErr := state.Load(ctx, clients.Kube, *id); loadErr == nil && *jsonOut {
						_ = printJSON(rec)
					}
					return fmt.Errorf("timed out waiting for PreviewSlice %s/%s deletion (last phase=%q stallReason=%q)", config.PlatformNamespace, *id, lastPhase, lastReason)
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
		} else if !apierrors.IsNotFound(getErr) && !meta.IsNoMatchError(getErr) {
			return fmt.Errorf("check PreviewSlice %s/%s: %w", config.PlatformNamespace, *id, getErr)
		}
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
			"mode":      rec.EffectiveMode(),
			"deleted":   true,
		})
	}
	fmt.Printf("deleted apislice %s cleanly (mode=%s group=%s systemNS=%s tenantNS=%v)\n",
		rec.PreviewID, rec.EffectiveMode(), rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces)
	return nil
}

