package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/apiproxy"
	"github.com/sh05/kube-apislice/internal/build"
	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/doctor"
	"github.com/sh05/kube-apislice/internal/guardrail"
	"github.com/sh05/kube-apislice/internal/initcfg"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/report"
	"github.com/sh05/kube-apislice/internal/rewrite"
	"github.com/sh05/kube-apislice/internal/state"
	"github.com/sh05/kube-apislice/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var err error
	switch os.Args[1] {
	case "render":
		err = cmdRender(ctx, os.Args[2:])
	case "diff":
		err = cmdDiff(ctx, os.Args[2:])
	case "apply":
		err = cmdApply(ctx, os.Args[2:])
	case "wait":
		err = cmdWait(ctx, os.Args[2:])
	case "delete":
		err = cmdDelete(ctx, os.Args[2:])
	case "status":
		err = cmdStatus(ctx, os.Args[2:])
	case "list":
		err = cmdList(ctx, os.Args[2:])
	case "gc":
		err = cmdGC(ctx, os.Args[2:])
	case "extend":
		err = cmdExtend(ctx, os.Args[2:])
	case "logs":
		err = cmdLogs(ctx, os.Args[2:])
	case "doctor":
		err = cmdDoctor(ctx, os.Args[2:])
	case "init":
		err = cmdInit(os.Args[2:])
	case "apiproxy":
		err = cmdAPIProxy(ctx, os.Args[2:])
	case "inject-proxy":
		err = cmdInjectProxy(os.Args[2:])
	case "completion":
		err = cmdCompletion(os.Args[2:])
	case "version", "-v", "--version":
		err = cmdVersion(os.Args[2:])
	case "-h", "--help", "help":
		stop()
		usage()
		return
	default:
		stop()
		usage()
		os.Exit(2)
	}
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func withPlatformNamespace(ns string) func() {
	prev := config.PlatformNamespace
	config.PlatformNamespace = config.ResolvePlatformNamespace(ns)
	return func() {
		config.PlatformNamespace = prev
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: apislice <command> [flags]

commands:
  render  Resolve mode, optionally rewrite API group, audit, validate, and write KEP-3659 ApplySet manifests offline
  diff    Run offline dry-run plan showing mode, API group, TLS mode, substitutions, and ApplySet members
  apply   Resolve mode, build/load image, apply multi-tenant slice, and prune removed members
  wait    Wait until CRD(s), controller rollout, webhook endpoints, and tenant DryRun probes are ready
  delete  Two-phase teardown (owned CRs + runtime NSs -> webhooks -> workload -> CRDs [group only] -> namespaces -> parent)
  status  Show mode, ApplySet ID, system/tenant/runtime namespaces, CR count, pod health, and verification scope
  list    List all managed slices in the platform namespace with mode, phase, age, TTL, and certificate expiry
  gc      Reclaim expired or DeleteStalled slices via ordered two-phase teardown
  extend  Extend an active slice's TTL (syncs PreviewSlice.spec.ttl if present)
  logs    Stream logs from a slice's controller pod(s) in its system namespace
  doctor       Verify local prerequisites and (with --kubeconfig) cluster readiness
  init         Scaffold apislice.yaml from an existing Kubebuilder / Operator SDK repo
  apiproxy     Run the loopback Kubernetes API label-sharding/namespace-prefixing reverse proxy sidecar
  inject-proxy Inject apiproxy (--mode=main) and webhook objectSelector exclusion into staging manifests
  completion   Generate shell completion script (bash, zsh, or fish)
  version      Print build version, commit, date, and Go runtime version`)
}

type preparedSlice struct {
	Target         *config.TargetConfig
	Mode           config.SliceMode
	ModeReason     string
	ChangedFiles   []string
	TargetGroup    string
	BuildDir       string
	RewriteResult  *rewrite.RewriteResult
	DiffReport     *rewrite.DiffAuditReport
	ResidualReport *rewrite.ResidualAuditReport
	Bundle         *manifest.Bundle
	RenderedFiles  map[string][]byte
	Record         *state.PreviewRecord
	CertTTL        time.Duration
	APIProxySpec   *config.APIProxyConfig
}

func validateProxyPortFlag(port int) (int32, error) {
	if port != 0 && (port < 1024 || port > 65534) {
		return 0, fmt.Errorf("invalid --proxy-port %d (must be within 1024..65534)", port)
	}
	return int32(port), nil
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

type prepareOptions struct {
	ID                   string
	SourceDir            string
	BaseSourceDir        string
	BaseRef              string
	Mode                 config.SliceMode
	WorkRoot             string
	Image                string
	ControllerGen        string
	Tenants              []string
	TTL                  string
	CertTTL              time.Duration
	CertIssuer           *config.CertIssuerRef
	EnforcePSARestricted      bool
	NetworkPolicy             bool
	APIProxyEnabled           *bool
	APIProxyImage             string
	APIProxyPort              int32
	APIProxyRewriteNamespaces *bool
	PlatformNamespace         string
}

func prepareSlice(ctx context.Context, opts prepareOptions) (*preparedSlice, error) {
	target, err := config.LoadTargetConfig(opts.SourceDir)
	if err != nil {
		return nil, err
	}
	resolved, err := config.ResolveSliceConfig(ctx, config.ResolveSliceConfigInput{
		PreviewID:                 opts.ID,
		Target:                    target,
		SourceDir:                 opts.SourceDir,
		BaseSourceDir:             opts.BaseSourceDir,
		BaseRef:                   opts.BaseRef,
		RequestedMode:             opts.Mode,
		TTL:                       opts.TTL,
		CertTTL:                   opts.CertTTL,
		CertIssuer:                opts.CertIssuer,
		EnforcePSARestricted:      opts.EnforcePSARestricted,
		NetworkPolicy:             opts.NetworkPolicy,
		APIProxyEnabled:           opts.APIProxyEnabled,
		APIProxyImage:             opts.APIProxyImage,
		APIProxyPort:              opts.APIProxyPort,
		APIProxyRewriteNamespaces: opts.APIProxyRewriteNamespaces,
		PlatformNamespace:         opts.PlatformNamespace,
	})
	if err != nil {
		return nil, err
	}
	mode := resolved.Mode
	modeReason := resolved.ModeReason
	changedFiles := resolved.ChangedFiles

	var (
		rwRes          *rewrite.RewriteResult
		diffReport     *rewrite.DiffAuditReport
		residualReport *rewrite.ResidualAuditReport
		bundleInputDir string
		targetGroup    string
	)

	if mode == config.ModeGroup {
		baselineDir := filepath.Join(opts.WorkRoot, "baseline")
		outputDir := filepath.Join(opts.WorkRoot, "rewritten")
		rwRes, err = rewrite.Rewrite(ctx, rewrite.Options{
			SourceDir:         opts.SourceDir,
			BaselineDir:       baselineDir,
			OutputDir:         outputDir,
			PreviewID:         opts.ID,
			Target:            target,
			ControllerGenPath: opts.ControllerGen,
		})
		if err != nil {
			return nil, fmt.Errorf("rewrite: %w", err)
		}
		diffReport, err = rewrite.DiffAudit(baselineDir, outputDir, target.BaseGroup, rwRes.TargetGroup, target.CRDBasesDir())
		if err != nil {
			return nil, fmt.Errorf("diff audit error: %w", err)
		}
		if !diffReport.Passed() {
			raw, _ := json.MarshalIndent(diffReport, "", "  ")
			return nil, fmt.Errorf("diff audit failed:\n%s", string(raw))
		}
		bundleInputDir = outputDir
		targetGroup = rwRes.TargetGroup
	} else {
		bundleInputDir = opts.SourceDir
		targetGroup = target.BaseGroup
	}

	opCfg := target.EffectiveOperator()
	systemNS := resolved.SystemNamespace
	certTTL := certs.EffectiveCertTTL(resolved.CertTTL, resolved.SliceTTL)
	var (
		tlsBundle    *certs.Bundle
		certNotAfter time.Time
	)
	if resolved.CertIssuer == nil {
		var err error
		tlsBundle, err = certs.GenerateWebhookTLSWithTTL(opCfg.WebhookServiceName, systemNS, certTTL)
		if err != nil {
			return nil, fmt.Errorf("generate webhook TLS: %w", err)
		}
		certNotAfter = tlsBundle.NotAfter
	}

	enforcePSA := resolved.EnforcePSARestricted
	networkPolicy := resolved.NetworkPolicy
	injectProxy := resolved.InjectAPIProxy
	apiProxySpec := &config.APIProxyConfig{
		Enabled:           injectProxy,
		Image:             resolved.ExplicitAPIProxyImage,
		Port:              resolved.APIProxy.Port,
		RewriteNamespaces: resolved.APIProxy.RewriteNamespaces,
	}

	var proxyTLS *certs.Bundle
	if injectProxy {
		var err error
		proxyTLS, err = certs.GenerateLocalhostTLSWithTTL(systemNS, certTTL)
		if err != nil {
			return nil, fmt.Errorf("generate apiproxy localhost TLS: %w", err)
		}
	}

	bundle, err := manifest.BuildBundleContext(ctx, manifest.BuildOptions{
		PreviewID:                 opts.ID,
		Mode:                      mode,
		OutputDir:                 bundleInputDir,
		Target:                    target,
		Image:                     opts.Image,
		TLS:                       tlsBundle,
		ProxyTLS:                  proxyTLS,
		CertIssuer:                resolved.CertIssuer,
		CertTTL:                   certTTL,
		TenantNamespaces:          opts.Tenants,
		EnforcePSARestricted:      enforcePSA,
		NetworkPolicyEnabled:      networkPolicy,
		APIProxyEnabled:           injectProxy,
		APIProxyImage:             resolved.APIProxy.Image,
		APIProxyPort:              resolved.APIProxy.Port,
		APIProxyRewriteNamespaces: resolved.APIProxy.RewriteNamespaces,
		PlatformNamespace:         resolved.PlatformNamespace,
	})
	if err != nil {
		return nil, fmt.Errorf("build bundle: %w", err)
	}

	if err := guardrail.ValidateBundle(bundle, guardrail.ValidateOptions{
		BaseGroup:             target.BaseGroup,
		TargetGroup:           targetGroup,
		PreviewID:             opts.ID,
		Plurals:               target.AllPlurals(),
		Mode:                  mode,
		ServiceAccountName:    opCfg.ServiceAccountName,
		DeploymentName:        opCfg.DeploymentName,
		WebhookServiceName:    opCfg.WebhookServiceName,
		WebhookTLSSecretName:  opCfg.WebhookTLSSecretName,
		CertManagerEnabled:    resolved.CertIssuer != nil,
		EnforcePSARestricted:  enforcePSA,
		NetworkPolicyEnabled:  networkPolicy,
		APIProxyEnabled:       injectProxy,
		ExtraAllowedResources: target.ExtraAllowedResources,
	}); err != nil {
		return nil, err
	}

	rendered, err := bundle.RenderYAMLFiles()
	if err != nil {
		return nil, fmt.Errorf("render manifests: %w", err)
	}

	if mode == config.ModeGroup {
		residualReport, err = rewrite.ResidualAudit(bundleInputDir, target, targetGroup, rendered)
		if err != nil {
			return nil, fmt.Errorf("residual audit error: %w", err)
		}
		if !residualReport.Passed() {
			raw, _ := json.MarshalIndent(residualReport, "", "  ")
			return nil, fmt.Errorf("residual audit failed:\n%s", string(raw))
		}
	}

	crdRecords := state.NewCRDRecords(target, targetGroup)
	primary := target.PrimaryCRD()
	owned := manifest.OwnedResourcesFromBundle(bundle, opCfg, resolved.CertIssuer)
	var apiProxyRec *config.APIProxyConfig
	if injectProxy {
		apiProxyRec = &config.APIProxyConfig{
			Enabled:           true,
			Image:             resolved.APIProxy.Image,
			Port:              resolved.APIProxy.Port,
			RewriteNamespaces: resolved.APIProxy.RewriteNamespaces,
		}
	}

	rec := &state.PreviewRecord{
		PreviewID:         opts.ID,
		Mode:              mode,
		ModeReason:        modeReason,
		ApplySetID:        bundle.ApplySetID,
		BaseGroup:         target.BaseGroup,
		TargetGroup:       targetGroup,
		Version:           primary.EffectiveStorageVersion(),
		Kind:              primary.Kind,
		Plural:            primary.Plural,
		CRDs:              crdRecords,
		SystemNamespace:   bundle.SystemNSName,
		TenantNamespaces:  bundle.TenantNSNames,
		NamespacePrefix:   bundle.NamespacePrefix,
		Image:             opts.Image,
		Phase:             state.PhaseApplying,
		TTL:               opts.TTL,
		CertExpiresAt:     certNotAfter,
		CertIssuerRef:     resolved.CertIssuer,
		APIProxy:          apiProxyRec,
		Members:           bundle.MemberRefs(),
		OwnedResources:    owned,
		VerificationScope: state.NewVerificationScope(mode, target.BaseGroup, targetGroup, crdRecords),
	}

	return &preparedSlice{
		Target:         target,
		Mode:           mode,
		ModeReason:     modeReason,
		ChangedFiles:   changedFiles,
		TargetGroup:    targetGroup,
		BuildDir:       bundleInputDir,
		RewriteResult:  rwRes,
		DiffReport:     diffReport,
		ResidualReport: residualReport,
		Bundle:         bundle,
		RenderedFiles:  rendered,
		Record:         rec,
		CertTTL:        certTTL,
		APIProxySpec:   apiProxySpec,
	}, nil
}

func cmdRender(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	source := fs.String("source", ".", "Source operator directory")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	baseSource := fs.String("base-source", "", "Optional baseline operator directory for --mode=auto diff detection")
	baseRef := fs.String("base-ref", "", "Optional git ref (e.g. origin/main) for --mode=auto diff detection")
	modeFlag := fs.String("mode", "", "Slice mode: auto, group, or shard (defaults to apislice.yaml defaultMode, or group)")
	ttl := fs.String("ttl", "", "Optional TTL duration stored in PreviewRecord (e.g. 24h)")
	certTTL := fs.Duration("cert-ttl", 0, "Optional TLS certificate lifetime (0 auto-sizes from --ttl with 6h buffer, min 24h)")
	certIssuerFlag := fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer (e.g. ClusterIssuer/my-ca or my-ca); omits self-signed TLS Secret")
	enforcePSA := fs.Bool("enforce-psa-restricted", false, "Attach pod-security.kubernetes.io/{enforce,warn,audit}=restricted labels to slice namespaces")
	networkPolicy := fs.Bool("network-policy", false, "Synthesize apislice-system-isolation NetworkPolicy in as-<id>-system")
	apiProxyFlag := fs.Bool("api-proxy", false, "Inject apislice-apiproxy native sidecar in shard mode (or group mode with --proxy-rewrite-namespaces)")
	proxyImage := fs.String("proxy-image", "", "Override container image providing `apislice apiproxy` sidecar")
	proxyPort := fs.Int("proxy-port", 0, "Override loopback HTTPS port for apiproxy (default 16443)")
	proxyRewriteNS := fs.Bool("proxy-rewrite-namespaces", false, "Rewrite POST /api/v1/namespaces through apiproxy to prepend as-<id>- and attach routing labels")
	out := fs.String("out", "", "Output directory for rendered manifests and audit reports")
	image := fs.String("image", "", "Container image tag for the slice operator")
	buildImage := fs.Bool("build", false, "Build container image from the (rewritten in group mode) source directory")
	pushImage := fs.Bool("push", false, "Push built container image to registry (requires --build)")
	kindCluster := fs.String("kind-cluster", "", "If set with --build, loads the built image into this kind cluster")
	dockerfile := fs.String("dockerfile", "", "Dockerfile path relative to source dir for --build (default Dockerfile)")
	mainPkg := fs.String("main-pkg", "", "Go main package path for --build (default ./cmd/main.go)")
	binaryRel := fs.String("binary-rel", "", "Output binary path relative to source dir for --build (default bin/manager)")
	platform := fs.String("platform", "", "Target image platform for --build (e.g. linux/amd64 or linux/arm64)")
	tenants := fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	emitCR := fs.Bool("emit-cr", false, "Emit PreviewSlice CR and BundleConfigMap YAML for apislice-operator submission")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" || *out == "" {
		return fmt.Errorf("--id and --out are required")
	}
	var mode config.SliceMode
	if strings.TrimSpace(*modeFlag) != "" {
		var err error
		mode, err = config.ParseSliceMode(*modeFlag)
		if err != nil {
			return err
		}
	}
	certIssuer, err := config.ParseCertIssuerFlag(*certIssuerFlag)
	if err != nil {
		return err
	}
	if *image == "" {
		*image = "example.local/app-operator:" + *id
	}

	var apiProxySet, proxyRewriteSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "api-proxy":
			apiProxySet = true
		case "proxy-rewrite-namespaces":
			proxyRewriteSet = true
		}
	})
	var apiProxyPtr, proxyRewritePtr *bool
	if apiProxySet {
		apiProxyPtr = apiProxyFlag
	}
	if proxyRewriteSet {
		proxyRewritePtr = proxyRewriteNS
	}

	validatedProxyPort, err := validateProxyPortFlag(*proxyPort)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepareOptions{
		ID:                        *id,
		SourceDir:                 *source,
		BaseSourceDir:             *baseSource,
		BaseRef:                   *baseRef,
		Mode:                      mode,
		WorkRoot:                  *out,
		Image:                     *image,
		ControllerGen:             *controllerGen,
		Tenants:                   parseTenants(*tenants),
		TTL:                       *ttl,
		CertTTL:                   *certTTL,
		CertIssuer:                certIssuer,
		EnforcePSARestricted:      *enforcePSA,
		NetworkPolicy:             *networkPolicy,
		APIProxyEnabled:           apiProxyPtr,
		APIProxyImage:             *proxyImage,
		APIProxyPort:              validatedProxyPort,
		APIProxyRewriteNamespaces: proxyRewritePtr,
		PlatformNamespace:         *platformNS,
	})
	if err != nil {
		return err
	}
	if *buildImage {
		fmt.Printf("building image %s from %s (mode=%s)...\n", *image, prep.BuildDir, prep.Mode)
		if err := build.BuildAndLoad(ctx, build.ImageOptions{
			WorkDir:     prep.BuildDir,
			MainPkg:     *mainPkg,
			BinaryRel:   *binaryRel,
			Dockerfile:  *dockerfile,
			Image:       *image,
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
		*id, prep.Mode, prep.Record.ApplySetID, prep.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, len(prep.Record.CRDs), subs, len(prep.RenderedFiles), prep.ModeReason)
	return nil
}

func cmdDiff(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	source := fs.String("source", ".", "Source operator directory")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	baseSource := fs.String("base-source", "", "Optional baseline operator directory for --mode=auto diff detection")
	baseRef := fs.String("base-ref", "", "Optional git ref (e.g. origin/main) for --mode=auto diff detection")
	modeFlag := fs.String("mode", "", "Slice mode: auto, group, or shard (defaults to apislice.yaml defaultMode, or group)")
	ttl := fs.String("ttl", "", "Optional TTL duration stored in PreviewRecord (e.g. 24h)")
	certTTL := fs.Duration("cert-ttl", 0, "Optional TLS certificate lifetime (0 auto-sizes from --ttl with 6h buffer, min 24h)")
	certIssuerFlag := fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer (e.g. ClusterIssuer/my-ca or my-ca); omits self-signed TLS Secret")
	enforcePSA := fs.Bool("enforce-psa-restricted", false, "Attach pod-security.kubernetes.io/{enforce,warn,audit}=restricted labels to slice namespaces")
	networkPolicy := fs.Bool("network-policy", false, "Synthesize apislice-system-isolation NetworkPolicy in as-<id>-system")
	apiProxyFlag := fs.Bool("api-proxy", false, "Inject apislice-apiproxy native sidecar in shard mode (or group mode with --proxy-rewrite-namespaces)")
	proxyImage := fs.String("proxy-image", "", "Override container image providing `apislice apiproxy` sidecar")
	proxyPort := fs.Int("proxy-port", 0, "Override loopback HTTPS port for apiproxy (default 16443)")
	proxyRewriteNS := fs.Bool("proxy-rewrite-namespaces", false, "Rewrite POST /api/v1/namespaces through apiproxy to prepend as-<id>- and attach routing labels")
	image := fs.String("image", "", "Container image tag for the slice operator")
	tenants := fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	jsonOut := fs.Bool("json", false, "Emit diff plan as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit diff plan as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	if *id == "" {
		return fmt.Errorf("--id is required")
	}
	var mode config.SliceMode
	if strings.TrimSpace(*modeFlag) != "" {
		var err error
		mode, err = config.ParseSliceMode(*modeFlag)
		if err != nil {
			return err
		}
	}
	certIssuer, err := config.ParseCertIssuerFlag(*certIssuerFlag)
	if err != nil {
		return err
	}
	if *image == "" {
		*image = "example.local/app-operator:" + *id
	}

	tmp, err := os.MkdirTemp("", "apislice-diff-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	var apiProxySet, proxyRewriteSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "api-proxy":
			apiProxySet = true
		case "proxy-rewrite-namespaces":
			proxyRewriteSet = true
		}
	})
	var apiProxyPtr, proxyRewritePtr *bool
	if apiProxySet {
		apiProxyPtr = apiProxyFlag
	}
	if proxyRewriteSet {
		proxyRewritePtr = proxyRewriteNS
	}

	validatedProxyPort, err := validateProxyPortFlag(*proxyPort)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepareOptions{
		ID:                        *id,
		SourceDir:                 *source,
		BaseSourceDir:             *baseSource,
		BaseRef:                   *baseRef,
		Mode:                      mode,
		WorkRoot:                  tmp,
		Image:                     *image,
		ControllerGen:             *controllerGen,
		Tenants:                   parseTenants(*tenants),
		TTL:                       *ttl,
		CertTTL:                   *certTTL,
		CertIssuer:                certIssuer,
		EnforcePSARestricted:      *enforcePSA,
		NetworkPolicy:             *networkPolicy,
		APIProxyEnabled:           apiProxyPtr,
		APIProxyImage:             *proxyImage,
		APIProxyPort:              validatedProxyPort,
		APIProxyRewriteNamespaces: proxyRewritePtr,
		PlatformNamespace:         *platformNS,
	})
	if err != nil {
		return err
	}

	subs := 0
	if prep.DiffReport != nil {
		subs = prep.DiffReport.TotalSubstitutions
	}
	tlsMode := "self-signed"
	issuerStr := ""
	if certIssuer != nil {
		tlsMode = "cert-manager"
		issuerStr = certIssuer.String()
	}
	plan := report.DiffPlan{
		PreviewID:            *id,
		Mode:                 prep.Mode,
		ModeReason:           prep.ModeReason,
		ChangedAPIFiles:      prep.ChangedFiles,
		BaseGroup:            prep.Target.BaseGroup,
		TargetGroup:          prep.TargetGroup,
		ApplySetID:           prep.Record.ApplySetID,
		SystemNamespace:      prep.Record.SystemNamespace,
		TenantNamespaces:     prep.Record.TenantNamespaces,
		Image:                *image,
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
	id := fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)")
	source := fs.String("source", ".", "Source operator directory")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	baseSource := fs.String("base-source", "", "Optional baseline operator directory for --mode=auto diff detection")
	baseRef := fs.String("base-ref", "", "Optional git ref (e.g. origin/main) for --mode=auto diff detection")
	modeFlag := fs.String("mode", "", "Slice mode: auto, group, or shard (defaults to apislice.yaml defaultMode, or group)")
	ttl := fs.String("ttl", "", "Optional TTL duration stored in PreviewRecord (e.g. 24h)")
	certTTL := fs.Duration("cert-ttl", 0, "Optional TLS certificate lifetime (0 auto-sizes from --ttl with 6h buffer, min 24h)")
	certIssuerFlag := fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer (e.g. ClusterIssuer/my-ca or my-ca); omits self-signed TLS Secret")
	enforcePSA := fs.Bool("enforce-psa-restricted", false, "Attach pod-security.kubernetes.io/{enforce,warn,audit}=restricted labels to slice namespaces")
	networkPolicy := fs.Bool("network-policy", false, "Synthesize apislice-system-isolation NetworkPolicy in as-<id>-system")
	apiProxyFlag := fs.Bool("api-proxy", false, "Inject apislice-apiproxy native sidecar in shard mode (or group mode with --proxy-rewrite-namespaces)")
	proxyImage := fs.String("proxy-image", "", "Override container image providing `apislice apiproxy` sidecar")
	proxyPort := fs.Int("proxy-port", 0, "Override loopback HTTPS port for apiproxy (default 16443)")
	proxyRewriteNS := fs.Bool("proxy-rewrite-namespaces", false, "Rewrite POST /api/v1/namespaces through apiproxy to prepend as-<id>- and attach routing labels")
	image := fs.String("image", "", "Container image tag for the slice operator")
	tenants := fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names")
	kindCluster := fs.String("kind-cluster", "", "If set, loads the built image into this kind cluster")
	skipBuild := fs.Bool("skip-build", false, "Skip building and loading the container image")
	pushImage := fs.Bool("push", false, "Push built container image to registry")
	dockerfile := fs.String("dockerfile", "", "Dockerfile path relative to source dir (default Dockerfile)")
	mainPkg := fs.String("main-pkg", "", "Go main package path (default ./cmd/main.go)")
	binaryRel := fs.String("binary-rel", "", "Output binary path relative to source dir (default bin/manager)")
	platform := fs.String("platform", "", "Target image platform (e.g. linux/amd64 or linux/arm64)")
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
	var mode config.SliceMode
	if strings.TrimSpace(*modeFlag) != "" {
		var err error
		mode, err = config.ParseSliceMode(*modeFlag)
		if err != nil {
			return err
		}
	}
	certIssuer, err := config.ParseCertIssuerFlag(*certIssuerFlag)
	if err != nil {
		return err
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
		defer func() { _ = os.RemoveAll(tmp) }()
		ws = tmp
	}

	var apiProxySet, proxyRewriteSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "api-proxy":
			apiProxySet = true
		case "proxy-rewrite-namespaces":
			proxyRewriteSet = true
		}
	})
	var apiProxyPtr, proxyRewritePtr *bool
	if apiProxySet {
		apiProxyPtr = apiProxyFlag
	}
	if proxyRewriteSet {
		proxyRewritePtr = proxyRewriteNS
	}

	validatedProxyPort, err := validateProxyPortFlag(*proxyPort)
	if err != nil {
		return err
	}
	prep, err := prepareSlice(ctx, prepareOptions{
		ID:                        *id,
		SourceDir:                 *source,
		BaseSourceDir:             *baseSource,
		BaseRef:                   *baseRef,
		Mode:                      mode,
		WorkRoot:                  ws,
		Image:                     *image,
		ControllerGen:             *controllerGen,
		Tenants:                   parseTenants(*tenants),
		TTL:                       *ttl,
		CertTTL:                   *certTTL,
		CertIssuer:                certIssuer,
		EnforcePSARestricted:      *enforcePSA,
		NetworkPolicy:             *networkPolicy,
		APIProxyEnabled:           apiProxyPtr,
		APIProxyImage:             *proxyImage,
		APIProxyPort:              validatedProxyPort,
		APIProxyRewriteNamespaces: proxyRewritePtr,
		PlatformNamespace:         *platformNS,
	})
	if err != nil {
		return err
	}
	defer withPlatformNamespace(*platformNS)()

	if !*skipBuild {
		fmt.Printf("building image %s from %s (mode=%s)...\n", *image, prep.BuildDir, prep.Mode)
		if err := build.BuildAndLoad(ctx, build.ImageOptions{
			WorkDir:     prep.BuildDir,
			MainPkg:     *mainPkg,
			BinaryRel:   *binaryRel,
			Dockerfile:  *dockerfile,
			Image:       *image,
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
		*id, prep.Mode, prep.Record.ApplySetID, prep.Record.TargetGroup, prep.Record.SystemNamespace, prep.Record.TenantNamespaces, len(prep.Record.CRDs), *image, prep.ModeReason)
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

func statusFromPreviewSlice(ps *platformv1alpha1.PreviewSlice) report.StatusReport {
	mode := config.ModeGroup
	if ps.Spec.Mode == string(config.ModeShard) {
		mode = config.ModeShard
	}
	targetGroup := ps.Status.TargetGroup
	if targetGroup == "" {
		targetGroup = ps.Spec.TargetGroup
	}
	crds := make([]state.CRDRecord, 0, len(ps.Spec.CRDs))
	for _, c := range ps.Spec.CRDs {
		crds = append(crds, state.CRDRecord{
			Name:              config.PreviewCRDName(c.Plural, targetGroup),
			Kind:              c.Kind,
			Plural:            c.Plural,
			Versions:          append([]string(nil), c.Versions...),
			StorageVersion:    c.StorageVersion,
			ConversionEnabled: c.ConversionEnabled,
		})
	}
	var certExp time.Time
	if ps.Status.CertExpiresAt != nil {
		certExp = ps.Status.CertExpiresAt.Time
	}
	var certIssuer *config.CertIssuerRef
	if ps.Spec.CertIssuerRef != nil {
		norm := (&config.CertIssuerRef{
			Name:  ps.Spec.CertIssuerRef.Name,
			Kind:  ps.Spec.CertIssuerRef.Kind,
			Group: ps.Spec.CertIssuerRef.Group,
		}).Normalized()
		certIssuer = &norm
	}
	var apiProxyRec *config.APIProxyConfig
	if ps.Spec.APIProxy != nil && ps.Spec.APIProxy.Enabled && (mode == config.ModeShard || ps.Spec.APIProxy.RewriteNamespaces) {
		port := ps.Spec.APIProxy.Port
		if port <= 0 {
			port = config.DefaultProxyPort
		}
		apiProxyRec = &config.APIProxyConfig{
			Enabled:           true,
			Image:             ps.Spec.APIProxy.Image,
			Port:              port,
			RewriteNamespaces: ps.Spec.APIProxy.RewriteNamespaces,
		}
	}
	var stall *state.StallDiagnostics
	if ps.Status.StallReason != "" {
		stall = &state.StallDiagnostics{
			StalledPhase:               state.PhaseWaitingCRDeletion,
			Reason:                     ps.Status.StallReason,
			RemainingManagedNamespaces: append([]string(nil), ps.Status.ManagedRuntimeNamespaces...),
		}
	}
	rec := &state.PreviewRecord{
		PreviewID:         ps.Spec.PreviewID,
		Mode:              mode,
		ModeReason:        "loaded from PreviewSlice CR",
		ApplySetID:        ps.Status.ApplySetID,
		BaseGroup:         ps.Spec.BaseGroup,
		TargetGroup:       targetGroup,
		SystemNamespace:   ps.Status.SystemNamespace,
		TenantNamespaces:  append([]string(nil), ps.Status.TenantNamespaces...),
		Image:             ps.Spec.Image,
		Phase:             state.Phase(ps.Status.Phase),
		TTL:               ps.Spec.TTL,
		CertExpiresAt:     certExp,
		CertIssuerRef:     certIssuer,
		APIProxy:          apiProxyRec,
		CRDs:              crds,
		VerificationScope: state.NewVerificationScope(mode, ps.Spec.BaseGroup, targetGroup, crds),
		StallDiagnostics:  stall,
	}
	return report.StatusReport{
		Record:                   rec,
		LiveCRCount:              ps.Status.LiveCRCount,
		ManagedRuntimeNamespaces: append([]string(nil), ps.Status.ManagedRuntimeNamespaces...),
	}
}

func loadStatusFromPreviewSlice(ctx context.Context, clients *kube.Clients, previewID string) (report.StatusReport, error) {
	psGVR := schema.GroupVersionResource{
		Group:    platformv1alpha1.GroupVersion.Group,
		Version:  platformv1alpha1.GroupVersion.Version,
		Resource: "previewslices",
	}
	obj, err := clients.Dynamic.Resource(psGVR).Namespace(config.PlatformNamespace).Get(ctx, previewID, metav1.GetOptions{})
	if err != nil {
		return report.StatusReport{}, err
	}
	var ps platformv1alpha1.PreviewSlice
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ps); err != nil {
		return report.StatusReport{}, fmt.Errorf("convert PreviewSlice %s/%s: %w", config.PlatformNamespace, previewID, err)
	}
	return statusFromPreviewSlice(&ps), nil
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit status as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit status as Markdown with sticky marker")
	showEvents := fs.Bool("events", false, "Include recent events.k8s.io/v1 Events for this slice from the platform namespace")
	fromPreviewSlice := fs.Bool("from-previewslice", false, "Read status strictly from the PreviewSlice CR (no cluster-scoped RBAC required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}

	var out report.StatusReport
	if *fromPreviewSlice {
		out, err = loadStatusFromPreviewSlice(ctx, clients, *id)
		if err != nil {
			return err
		}
		if *showEvents {
			if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
				out.RecentEvents = evs
			} else if apierrors.IsForbidden(evErr) {
				fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
			} else {
				return evErr
			}
		}
	} else {
		rec, loadErr := state.Load(ctx, clients.Kube, *id)
		if loadErr != nil {
			if apierrors.IsForbidden(loadErr) {
				out, err = loadStatusFromPreviewSlice(ctx, clients, *id)
				if err != nil {
					return loadErr
				}
				if *showEvents {
					if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
						out.RecentEvents = evs
					} else if apierrors.IsForbidden(evErr) {
						fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
					} else {
						return evErr
					}
				}
			} else {
				return loadErr
			}
		} else {
			listOpts := metav1.ListOptions{}
			if rec.EffectiveMode() == config.ModeShard {
				listOpts.LabelSelector = config.LabelPreviewID + "=" + rec.PreviewID
			}
			crCount := 0
			crForbidden := false
			countsByCRD := map[string]int{}
			for _, crdRec := range rec.EffectiveCRDs() {
				gvr := schema.GroupVersionResource{Group: rec.TargetGroup, Version: crdRec.StorageVersion, Resource: crdRec.Plural}
				if list, err := clients.Dynamic.Resource(gvr).Namespace(metav1.NamespaceAll).List(ctx, listOpts); err == nil {
					countsByCRD[crdRec.Plural] = len(list.Items)
					crCount += len(list.Items)
				} else if apierrors.IsForbidden(err) {
					crForbidden = true
					fmt.Fprintf(os.Stderr, "warning: forbidden listing %s; omitting count\n", crdRec.Plural)
				} else if !apierrors.IsNotFound(err) {
					return err
				}
			}

			var runtimeNSs []string
			nsForbidden := false
			if nsList, nsErr := kube.ManagedRuntimeNamespaces(ctx, clients, *id); nsErr == nil {
				runtimeNSs = nsList
			} else if apierrors.IsForbidden(nsErr) {
				nsForbidden = true
				fmt.Fprintf(os.Stderr, "warning: forbidden listing managed runtime namespaces; omitting\n")
			} else {
				return nsErr
			}
			if crForbidden || nsForbidden {
				if psOut, psErr := loadStatusFromPreviewSlice(ctx, clients, *id); psErr == nil {
					if crForbidden {
						crCount = psOut.LiveCRCount
					}
					if nsForbidden {
						runtimeNSs = psOut.ManagedRuntimeNamespaces
					}
					if rec.StallDiagnostics == nil && psOut.Record != nil {
						rec.StallDiagnostics = psOut.Record.StallDiagnostics
					}
				}
			}

			depLabel := rec.OwnedResources.Deployment
			if depLabel == "" {
				depLabel = config.OperatorDeploymentName
			}
			var podInfos []state.PodHealthInfo
			if pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
				LabelSelector: "app.kubernetes.io/name=" + depLabel,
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

			var recentEvents []state.SliceEventInfo
			if *showEvents {
				if evs, evErr := kube.RecentSliceEvents(ctx, clients, *id, 10); evErr == nil {
					recentEvents = evs
				} else if apierrors.IsForbidden(evErr) {
					fmt.Fprintf(os.Stderr, "warning: forbidden reading events in %s; omitting events\n", config.PlatformNamespace)
				} else {
					return evErr
				}
			}

			out = report.StatusReport{
				Record:                   rec,
				LiveCRCount:              crCount,
				LiveCRCountsByCRD:        countsByCRD,
				ManagedRuntimeNamespaces: runtimeNSs,
				ControllerPods:           podInfos,
				RecentEvents:             recentEvents,
			}
		}
	}

	rec := out.Record
	crCount := out.LiveCRCount
	countsByCRD := out.LiveCRCountsByCRD
	runtimeNSs := out.ManagedRuntimeNamespaces
	recentEvents := out.RecentEvents
	if *jsonOut {
		return printJSON(out)
	}
	if *markdownOut {
		fmt.Print(report.FormatStatusMarkdown(out))
		return nil
	}
	tlsMode := "self-signed"
	if rec.CertIssuerRef != nil {
		tlsMode = fmt.Sprintf("cert-manager (%s)", rec.CertIssuerRef.String())
	}
	proxyState := "disabled"
	if rec.APIProxy != nil && rec.APIProxy.Enabled {
		proxyState = fmt.Sprintf("enabled (image=%s port=%d rewriteNS=%v)", rec.APIProxy.Image, rec.APIProxy.Port, rec.APIProxy.RewriteNamespaces)
	}
	fmt.Printf("apislice: %s\nmode: %s\napplySetID: %s\nphase: %s\ngroup: %s\nsystemNS: %s\ntenantNS: %v\nmanagedRuntimeNS: %v\nimage: %s\ntlsMode: %s\napiProxy: %s\nliveCRs: %d (%v)\n",
		rec.PreviewID, rec.EffectiveMode(), rec.ApplySetID, rec.Phase, rec.TargetGroup, rec.SystemNamespace, rec.TenantNamespaces, runtimeNSs, rec.Image, tlsMode, proxyState, crCount, countsByCRD)
	printScope(rec.VerificationScope)
	if rec.StallDiagnostics != nil {
		fmt.Printf("stallDiagnostics: phase=%s reason=%s remainingCRs=%d remainingRuntimeNS=%v\n",
			rec.StallDiagnostics.StalledPhase, rec.StallDiagnostics.Reason, len(rec.StallDiagnostics.RemainingCRs), rec.StallDiagnostics.RemainingManagedNamespaces)
	}
	if len(recentEvents) > 0 {
		fmt.Println("recentEvents:")
		for _, ev := range recentEvents {
			fmt.Printf("  - %s %s/%s: %s\n", ev.Timestamp.Format(time.RFC3339), ev.Type, ev.Reason, ev.Note)
		}
	}
	return nil
}

func cmdList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit slice list as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit slice list as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	recs, err := state.List(ctx, clients.Kube)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	items := make([]report.SliceSummaryItem, 0, len(recs))
	for _, rec := range recs {
		ref := rec.UpdatedAt
		if ref.IsZero() {
			ref = rec.CreatedAt
		}
		age := now.Sub(ref)
		if age < 0 {
			age = 0
		}
		certExp := ""
		if !rec.CertExpiresAt.IsZero() {
			certExp = rec.CertExpiresAt.UTC().Format(time.RFC3339)
		}
		certIssuer := ""
		if rec.CertIssuerRef != nil {
			certIssuer = rec.CertIssuerRef.String()
		}
		items = append(items, report.SliceSummaryItem{
			PreviewID:     rec.PreviewID,
			Mode:          string(rec.EffectiveMode()),
			Phase:         rec.Phase,
			Age:           age.Truncate(time.Second).String(),
			TTL:           rec.TTL,
			CertExpiresAt: certExp,
			CertIssuer:    certIssuer,
			TargetGroup:   rec.TargetGroup,
			SystemNS:      rec.SystemNamespace,
		})
	}
	if *jsonOut {
		return printJSON(items)
	}
	if *markdownOut {
		fmt.Print(report.FormatListMarkdown(items))
		return nil
	}
	if len(items) == 0 {
		fmt.Println("no managed slices found")
		return nil
	}
	for _, it := range items {
		fmt.Printf("%s\tmode=%s\tphase=%s\tage=%s\tttl=%s\tgroup=%s\tsystemNS=%s\n",
			it.PreviewID, it.Mode, it.Phase, it.Age, it.TTL, it.TargetGroup, it.SystemNS)
	}
	return nil
}

func cmdGC(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	ttl := fs.Duration("ttl", 24*time.Hour, "Default TTL before reclaiming inactive slices")
	stalledTTL := fs.Duration("stalled-ttl", 0, "Minimum age before retrying DeleteStalled slices (0 retries immediately)")
	includeStalled := fs.Bool("include-stalled", true, "Retry teardown for DeleteStalled slices")
	dryRun := fs.Bool("dry-run", false, "Report candidates without deleting resources")
	timeout := fs.Duration("timeout", 90*time.Second, "Per-slice delete timeout")
	failOnStalled := fs.Bool("fail-on-stalled", false, "Exit non-zero if any slice remains DeleteStalled")
	metricsFile := fs.String("metrics-file", "", "Optional path to write Prometheus exposition metrics atomically")
	webhookURL := fs.String("webhook-url", "", "Optional HTTP webhook URL alerted when GC observes stalled or failed slices")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit GC report as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit GC report as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	rep, err := kube.RunGC(ctx, clients, kube.GCOptions{
		TTL:                  *ttl,
		StalledTTL:           *stalledTTL,
		IncludeDeleteStalled: *includeStalled,
		DryRun:               *dryRun,
		DeleteTimeout:        *timeout,
		MetricsFile:          *metricsFile,
		WebhookURL:           *webhookURL,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		if err := printJSON(rep); err != nil {
			return err
		}
	} else if *markdownOut {
		fmt.Print(report.FormatGCMarkdown(rep))
	} else {
		fmt.Printf("apislice gc (dryRun=%v ttl=%s): total=%d candidates=%d deleted=%d delegated=%d stalled=%d failed=%d skipped=%d\n",
			rep.DryRun, rep.DefaultTTL, rep.Total, rep.Candidates, rep.DeletedCount, rep.DelegatedCount, rep.StalledCount, rep.FailedCount, rep.SkippedCount)
		for _, it := range rep.Items {
			fmt.Printf("  - %s (mode=%s phase=%s age=%s ttl=%s): %s (%s)\n",
				it.PreviewID, it.Mode, it.Phase, it.Age, it.EffectiveTTL, it.Action, it.Reason)
		}
	}
	if rep.FailedCount > 0 {
		return fmt.Errorf("gc encountered %d failed slice deletion(s)", rep.FailedCount)
	}
	if *failOnStalled && rep.StalledCount > 0 {
		return fmt.Errorf("gc encountered %d DeleteStalled slice(s)", rep.StalledCount)
	}
	return nil
}

func cmdExtend(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("extend", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	ttl := fs.Duration("ttl", 0, "New TTL duration measured from now (e.g. 12h, 48h)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit extend result as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	if *ttl <= 0 {
		return fmt.Errorf("--ttl must be a positive duration (e.g. 12h)")
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	res, err := kube.ExtendTTL(ctx, clients, kube.ExtendOptions{
		PreviewID: *id,
		TTL:       *ttl,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Printf("extended apislice %s ttl=%s (previous=%q expiresAt=%s previewSliceSynced=%v)\n",
		res.PreviewID, res.TTL, res.PreviousTTL, res.ExpiresAt.Format(time.RFC3339), res.UpdatedPreviewSlice)
	return nil
}

func cmdLogs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	id := fs.String("id", "", "Slice ID")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	container := fs.String("container", "manager", "Container name to stream logs from (manager, apislice-apiproxy, or all)")
	tail := fs.Int64("tail", 100, "Number of recent log lines to show (0 for all)")
	since := fs.Duration("since", 0, "Only return logs newer than a relative duration (e.g. 5m)")
	previous := fs.Bool("previous", false, "Print logs for the previous terminated container")
	follow := fs.Bool("follow", false, "Stream logs continuously")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := config.ValidatePreviewID(*id); err != nil {
		return err
	}
	if *tail < 0 {
		return fmt.Errorf("--tail must be >= 0 (got %d)", *tail)
	}
	if *since < 0 {
		return fmt.Errorf("--since must be >= 0 (got %s)", *since)
	}
	defer withPlatformNamespace(*platformNS)()

	clients, err := kube.NewClients(*kubeconfig, *kubeContext)
	if err != nil {
		return err
	}
	return kube.StreamControllerLogs(ctx, clients, kube.LogsOptions{
		PreviewID: *id,
		Container: *container,
		TailLines: *tail,
		Since:     *since,
		Previous:  *previous,
		Follow:    *follow,
	}, os.Stdout)
}

func cmdDoctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	source := fs.String("source", ".", "Source operator directory containing apislice.yaml")
	platformNS := fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)")
	controllerGen := fs.String("controller-gen", "", "Path to controller-gen binary")
	certIssuerFlag := fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer to verify (e.g. ClusterIssuer/my-ca or my-ca)")
	kubeconfig := fs.String("kubeconfig", "", "Explicit kubeconfig path (omit to run offline checks only)")
	kubeContext := fs.String("context", "", "Explicit kubeconfig context")
	jsonOut := fs.Bool("json", false, "Emit doctor report as JSON")
	markdownOut := fs.Bool("markdown", false, "Emit doctor report as Markdown")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut && *markdownOut {
		return fmt.Errorf("--json and --markdown are mutually exclusive")
	}
	certIssuer, err := config.ParseCertIssuerFlag(*certIssuerFlag)
	if err != nil {
		return err
	}
	effectivePlatformNS := config.ResolvePlatformNamespace(*platformNS)
	defer withPlatformNamespace(effectivePlatformNS)()

	var clients *kube.Clients
	if strings.TrimSpace(*kubeconfig) != "" {
		var err error
		clients, err = kube.NewClients(*kubeconfig, *kubeContext)
		if err != nil {
			return err
		}
	}
	rep := doctor.Run(ctx, doctor.Options{
		SourceDir:         *source,
		ControllerGenPath: *controllerGen,
		PlatformNamespace: effectivePlatformNS,
		CertIssuer:        certIssuer,
		Clients:           clients,
	})
	if *jsonOut {
		if err := printJSON(rep); err != nil {
			return err
		}
	} else if *markdownOut {
		fmt.Print(doctor.FormatMarkdown(rep))
	} else {
		fmt.Print(doctor.FormatText(rep))
	}
	if !rep.OK {
		return fmt.Errorf("doctor reported one or more failed checks")
	}
	return nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	source := fs.String("source", ".", "Operator repository directory to inspect")
	out := fs.String("out", "", "Output path for apislice.yaml (defaults to <source>/apislice.yaml; use - for stdout)")
	name := fs.String("name", "", "Optional logical operator name (defaults to directory basename)")
	force := fs.Bool("force", false, "Overwrite existing output file if present")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, data, err := initcfg.Generate(initcfg.Options{
		SourceDir: *source,
		Name:      *name,
	})
	if err != nil {
		return err
	}

	outPath := strings.TrimSpace(*out)
	if outPath == "-" {
		fmt.Print(string(data))
		return nil
	}
	if outPath == "" {
		outPath = filepath.Join(*source, config.TargetConfigFileName)
	}
	if !*force {
		if _, err := os.Stat(outPath); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite or --out - for stdout)", outPath)
		}
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return err
	}
	if _, statErr := os.Stat(filepath.Join(*source, "config", "webhook", "manifests.yaml")); statErr == nil {
		for _, crd := range cfg.CRDs {
			if len(crd.ProbeSpec) == 0 {
				fmt.Fprintf(os.Stderr, "warning: CRD %s has no probeSpec (add one in %s to enable webhook DryRun readiness probes)\n", crd.Kind, outPath)
			}
		}
	}
	fmt.Printf("wrote %s (name=%s baseGroup=%s crds=%d goRefs=%d)\n",
		outPath, cfg.Name, cfg.BaseGroup, len(cfg.CRDs), len(cfg.GoReferenceFiles))
	return nil
}

func cmdAPIProxy(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apiproxy", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:16443", "Loopback HTTPS listen address")
	healthAddr := fs.String("health-addr", "", "Optional plain HTTP /healthz listen address (e.g. :16444)")
	mode := fs.String("mode", "shard", "Proxy mode: shard, main, or group")
	group := fs.String("group", "", "Target API group (required in shard and main modes)")
	previewID := fs.String("preview-id", "", "Preview slice ID (required in shard mode or with --rewrite-namespaces)")
	managedPrefix := fs.String("managed-namespace-prefix", "", "Managed namespace prefix (defaults to as-<preview-id>- when --rewrite-namespaces is enabled)")
	rewriteNS := fs.Bool("rewrite-namespaces", false, "Prefix POST /api/v1/namespaces names and attach routing labels")
	tlsCert := fs.String("tls-cert", "", "Path to server TLS certificate PEM")
	tlsKey := fs.String("tls-key", "", "Path to server TLS private key PEM")
	upstream := fs.String("upstream", "", "Optional upstream API server URL (defaults to KUBERNETES_SERVICE_HOST/PORT)")
	upstreamCA := fs.String("upstream-ca", "", "Optional upstream CA bundle PEM path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return apiproxy.Run(sigCtx, apiproxy.Config{
		ListenAddr:             *listen,
		HealthAddr:             *healthAddr,
		Mode:                   *mode,
		Group:                  *group,
		PreviewID:              *previewID,
		ManagedNamespacePrefix: *managedPrefix,
		RewriteNamespaces:      *rewriteNS,
		TLSCertFile:            *tlsCert,
		TLSKeyFile:             *tlsKey,
		UpstreamURL:            *upstream,
		UpstreamCAFile:         *upstreamCA,
	})
}

func cmdInjectProxy(args []string) error {
	fs := flag.NewFlagSet("inject-proxy", flag.ContinueOnError)
	input := fs.String("input", "", "Input YAML manifest path (use - for stdin)")
	output := fs.String("output", "", "Output YAML manifest path (defaults to stdout)")
	namespace := fs.String("namespace", "", "Target namespace for Secret/ConfigMap and Deployments")
	group := fs.String("group", "", "Base API group to filter in main mode (required)")
	proxyImage := fs.String("proxy-image", config.DefaultProxyImage, "Container image providing `apislice apiproxy`")
	proxyPort := fs.Int("proxy-port", int(config.DefaultProxyPort), "Loopback HTTPS port for apiproxy")
	certTTL := fs.Duration("cert-ttl", 0, "Optional localhost TLS certificate TTL (defaults to 24h)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*input) == "" {
		return fmt.Errorf("--input is required (use - for stdin)")
	}
	if strings.TrimSpace(*group) == "" {
		return fmt.Errorf("--group is required")
	}
	var raw []byte
	var err error
	if *input == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(*input)
	}
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	validatedProxyPort, err := validateProxyPortFlag(*proxyPort)
	if err != nil {
		return err
	}
	out, err := manifest.InjectMainProxyYAML(raw, manifest.MainProxyInjectOptions{
		Namespace:  *namespace,
		Group:      *group,
		ProxyImage: *proxyImage,
		ProxyPort:  validatedProxyPort,
		CertTTL:    *certTTL,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(*output) == "" || *output == "-" {
		fmt.Print(string(out))
		return nil
	}
	return os.WriteFile(*output, out, 0o600)
}

func cmdCompletion(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: apislice completion <bash|zsh|fish>")
	}
	script, err := generateCompletion(args[0])
	if err != nil {
		return err
	}
	fmt.Print(script)
	return nil
}

func cmdVersion(args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "Emit version info as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(version.Get())
	}
	fmt.Printf("apislice %s\n", version.String())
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
