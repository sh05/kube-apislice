package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sh05/kube-apislice/internal/certs"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/guardrail"
	"github.com/sh05/kube-apislice/internal/manifest"
	"github.com/sh05/kube-apislice/internal/rewrite"
	"github.com/sh05/kube-apislice/internal/state"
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
	case "transform-cr":
		err = cmdTransformCR(os.Args[2:])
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
  transform-cr Rewrite raw CR YAML streams (apiVersion/labels/namespaces) for a target slice
  completion   Generate shell completion script (bash, zsh, or fish)
  version      Print build version, commit, date, and Go runtime version`)
}

type preparedSlice struct {
	Target          *config.TargetConfig
	Mode            config.SliceMode
	ModeReason      string
	RewriteStrategy config.RewriteStrategy
	ChangedFiles    []string
	TargetGroup     string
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
	ID                        string
	SourceDir                 string
	ManifestSourceDir         string
	BaseSourceDir             string
	BaseRef                   string
	Mode                      config.SliceMode
	RewriteStrategy           config.RewriteStrategy
	WorkRoot                  string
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
		ManifestSourceDir:         opts.ManifestSourceDir,
		BaseSourceDir:             opts.BaseSourceDir,
		BaseRef:                   opts.BaseRef,
		RequestedMode:             opts.Mode,
		RequestedRewriteStrategy:  opts.RewriteStrategy,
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
	rewriteStrategy := resolved.RewriteStrategy
	changedFiles := resolved.ChangedFiles

	var (
		rwRes          *rewrite.RewriteResult
		diffReport     *rewrite.DiffAuditReport
		residualReport *rewrite.ResidualAuditReport
		bundleInputDir string
		manifestDir    string
		targetGroup    string
	)

	if mode == config.ModeGroup && rewriteStrategy == config.RewriteStrategyManifestOnly {
		bundleInputDir = resolved.ManifestSourceDir
		manifestDir = resolved.ManifestSourceDir
		targetGroup = resolved.TargetGroup
	} else if mode == config.ModeGroup {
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
		diffReport, err = rewrite.DiffAuditGroups(baselineDir, outputDir, resolved.GroupMap, target.CRDBasesDir())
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
		bundleInputDir = resolved.ManifestSourceDir
		manifestDir = resolved.ManifestSourceDir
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
		RewriteStrategy:           rewriteStrategy,
		OutputDir:                 bundleInputDir,
		ManifestDir:               manifestDir,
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
		GroupMap:              resolved.GroupMap,
		PreviewID:             opts.ID,
		Plurals:               target.AllPlurals(),
		ExpectedCRDs:          guardrail.ExpectedCRDsFromTarget(target, resolved.GroupMap),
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
		if rewriteStrategy == config.RewriteStrategyManifestOnly {
			residualReport, err = rewrite.ResidualAuditWithOptions("", target, targetGroup, rendered, rewrite.ResidualAuditOptions{
				RenderedOnly:         true,
				PreserveWebhookPaths: true,
			})
		} else {
			residualReport, err = rewrite.ResidualAudit(bundleInputDir, target, targetGroup, rendered)
		}
		if err != nil {
			return nil, fmt.Errorf("residual audit error: %w", err)
		}
		if !residualReport.Passed() {
			raw, _ := json.MarshalIndent(residualReport, "", "  ")
			return nil, fmt.Errorf("residual audit failed:\n%s", string(raw))
		}
	}

	crdRecords := state.NewCRDRecordsForGroups(target, resolved.GroupMap)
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
		Target:          target,
		Mode:            mode,
		ModeReason:      modeReason,
		RewriteStrategy: rewriteStrategy,
		ChangedFiles:    changedFiles,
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


type sliceFlags struct {
	id              *string
	source          *string
	manifestSource  *string
	platformNS      *string
	baseSource      *string
	baseRef         *string
	modeFlag        *string
	rewriteStrategy *string
	ttl             *string
	certTTL        *time.Duration
	certIssuerFlag *string
	enforcePSA     *bool
	networkPolicy  *bool
	apiProxyFlag   *bool
	proxyImage     *string
	proxyPort      *int
	proxyRewriteNS *bool
	image          *string
	tenants        *string
	controllerGen  *string
}

func registerSliceFlags(fs *flag.FlagSet) *sliceFlags {
	return &sliceFlags{
		id:              fs.String("id", "", "Slice ID (DNS-1123 label, 1..20 chars)"),
		source:          fs.String("source", ".", "Source operator directory"),
		manifestSource:  fs.String("manifest-source", "", "Optional external manifest/overlay repository directory (defaults to apislice.yaml manifestSource or --source)"),
		platformNS:      fs.String("platform-namespace", "", "Platform control-plane namespace (defaults to APISLICE_NAMESPACE or apislice-system)"),
		baseSource:      fs.String("base-source", "", "Optional baseline operator directory for --mode=auto diff detection"),
		baseRef:         fs.String("base-ref", "", "Optional git ref (e.g. origin/main) for --mode=auto diff detection"),
		modeFlag:        fs.String("mode", "", "Slice mode: auto, group, or shard (defaults to apislice.yaml defaultMode, or group)"),
		rewriteStrategy: fs.String("rewrite-strategy", "", "API group rewrite strategy: go-ast or manifest-only (defaults to apislice.yaml rewriteStrategy, or go-ast)"),
		ttl:             fs.String("ttl", "", "Optional TTL duration stored in PreviewRecord (e.g. 24h)"),
		certTTL:        fs.Duration("cert-ttl", 0, "Optional TLS certificate lifetime (0 auto-sizes from --ttl with 6h buffer, min 24h)"),
		certIssuerFlag: fs.String("cert-issuer", "", "Optional cert-manager ClusterIssuer (e.g. ClusterIssuer/my-ca or my-ca); omits self-signed TLS Secret"),
		enforcePSA:     fs.Bool("enforce-psa-restricted", false, "Attach pod-security.kubernetes.io/{enforce,warn,audit}=restricted labels to slice namespaces"),
		networkPolicy:  fs.Bool("network-policy", false, "Synthesize apislice-system-isolation NetworkPolicy in as-<id>-system"),
		apiProxyFlag:   fs.Bool("api-proxy", false, "Inject apislice-apiproxy native sidecar in shard mode (or group mode with --proxy-rewrite-namespaces)"),
		proxyImage:     fs.String("proxy-image", "", "Override container image providing `apislice apiproxy` sidecar"),
		proxyPort:      fs.Int("proxy-port", 0, "Override loopback HTTPS port for apiproxy (default 16443)"),
		proxyRewriteNS: fs.Bool("proxy-rewrite-namespaces", false, "Rewrite POST /api/v1/namespaces through apiproxy to prepend as-<id>- and attach routing labels"),
		image:          fs.String("image", "", "Container image tag for the slice operator"),
		tenants:        fs.String("tenant-namespaces", strings.Join(config.DefaultTenantNamespaces, ","), "Comma-separated logical tenant namespace names"),
		controllerGen:  fs.String("controller-gen", "", "Path to controller-gen binary"),
	}
}

func (sf *sliceFlags) toPrepareOptions(fs *flag.FlagSet, workRoot string) (prepareOptions, string, error) {
	var mode config.SliceMode
	if strings.TrimSpace(*sf.modeFlag) != "" {
		var err error
		mode, err = config.ParseSliceMode(*sf.modeFlag)
		if err != nil {
			return prepareOptions{}, "", err
		}
	}
	var rewriteStrategy config.RewriteStrategy
	if strings.TrimSpace(*sf.rewriteStrategy) != "" {
		var err error
		rewriteStrategy, err = config.ParseRewriteStrategy(*sf.rewriteStrategy)
		if err != nil {
			return prepareOptions{}, "", err
		}
	}
	certIssuer, err := config.ParseCertIssuerFlag(*sf.certIssuerFlag)
	if err != nil {
		return prepareOptions{}, "", err
	}
	img := *sf.image
	if img == "" {
		img = "example.local/app-operator:" + *sf.id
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
		apiProxyPtr = sf.apiProxyFlag
	}
	if proxyRewriteSet {
		proxyRewritePtr = sf.proxyRewriteNS
	}
	validatedProxyPort, err := validateProxyPortFlag(*sf.proxyPort)
	if err != nil {
		return prepareOptions{}, "", err
	}
	return prepareOptions{
		ID:                        *sf.id,
		SourceDir:                 *sf.source,
		ManifestSourceDir:         *sf.manifestSource,
		BaseSourceDir:             *sf.baseSource,
		BaseRef:                   *sf.baseRef,
		Mode:                      mode,
		RewriteStrategy:           rewriteStrategy,
		WorkRoot:                  workRoot,
		Image:                     img,
		ControllerGen:             *sf.controllerGen,
		Tenants:                   parseTenants(*sf.tenants),
		TTL:                       *sf.ttl,
		CertTTL:                   *sf.certTTL,
		CertIssuer:                certIssuer,
		EnforcePSARestricted:      *sf.enforcePSA,
		NetworkPolicy:             *sf.networkPolicy,
		APIProxyEnabled:           apiProxyPtr,
		APIProxyImage:             *sf.proxyImage,
		APIProxyPort:              validatedProxyPort,
		APIProxyRewriteNamespaces: proxyRewritePtr,
		PlatformNamespace:         *sf.platformNS,
	}, img, nil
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
