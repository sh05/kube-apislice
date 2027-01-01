package config

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// ResolveSliceConfigInput gathers raw contract + CLI/CR overrides for canonical slice resolution.
type ResolveSliceConfigInput struct {
	PreviewID                 string
	Target                    *TargetConfig
	SourceDir                 string
	ManifestSourceDir         string
	BaseSourceDir             string
	BaseRef                   string
	RequestedMode             SliceMode
	RequestedRewriteStrategy  RewriteStrategy
	TTL                       string
	CertTTL                   time.Duration
	CertIssuer                *CertIssuerRef
	EnforcePSARestricted      bool
	NetworkPolicy             bool
	APIProxyEnabled           *bool
	APIProxyImage             string
	DefaultProxyImage         string
	APIProxyPort              int32
	APIProxyRewriteNamespaces *bool
	PlatformNamespace         string
}

// ResolvedSliceConfig is the single canonical resolved configuration shared by CLI and Operator pipelines.
type ResolvedSliceConfig struct {
	PreviewID            string
	Mode                 SliceMode
	ModeReason           string
	RewriteStrategy      RewriteStrategy
	ManifestSourceDir    string
	ChangedFiles         []string
	TargetGroup          string
	GroupMap             GroupMap
	SystemNamespace      string
	PlatformNamespace    string
	SliceTTL             time.Duration
	CertTTL              time.Duration
	CertIssuer           *CertIssuerRef
	EnforcePSARestricted bool
	NetworkPolicy        bool
	APIProxy             APIProxyConfig
	// ExplicitAPIProxyImage preserves empty string when neither CLI nor apislice.yaml explicitly set an image.
	ExplicitAPIProxyImage string
	InjectAPIProxy        bool
}

// ResolveSliceConfig validates previewID, resolves mode, security, APIProxy, TTL, and cert issuer
// into a single canonical ResolvedSliceConfig.
func ResolveSliceConfig(ctx context.Context, in ResolveSliceConfigInput) (*ResolvedSliceConfig, error) {
	if err := ValidatePreviewID(in.PreviewID); err != nil {
		return nil, err
	}
	if in.Target == nil {
		return nil, fmt.Errorf("target config is required")
	}
	var parsedTTL time.Duration
	if strings.TrimSpace(in.TTL) != "" {
		d, err := time.ParseDuration(in.TTL)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid TTL %q (must be a positive Go duration, e.g. 24h)", in.TTL)
		}
		parsedTTL = d
	}
	if in.CertTTL < 0 {
		return nil, fmt.Errorf("invalid certTTL %s (must be >= 0)", in.CertTTL)
	}
	var normIssuer *CertIssuerRef
	if in.CertIssuer != nil {
		if err := ValidateCertIssuerRef(in.CertIssuer); err != nil {
			return nil, fmt.Errorf("invalid cert-issuer: %w", err)
		}
		n := in.CertIssuer.Normalized()
		normIssuer = &n
	}

	reqMode := in.RequestedMode
	if reqMode == "" {
		reqMode = in.Target.EffectiveDefaultMode()
	}
	mode := reqMode
	modeReason := "explicit mode"
	var changedFiles []string
	if in.SourceDir != "" || reqMode == ModeAuto {
		var err error
		mode, modeReason, changedFiles, err = ResolveMode(ctx, reqMode, in.SourceDir, in.BaseSourceDir, in.BaseRef, in.Target)
		if err != nil {
			return nil, err
		}
	} else if mode != ModeGroup && mode != ModeShard {
		return nil, fmt.Errorf("invalid mode %q (must be group or shard)", mode)
	}

	targetGroup := in.Target.BaseGroup
	if mode == ModeGroup {
		targetGroup = TargetGroup(in.PreviewID, in.Target.BaseGroup)
	}

	effProxy := in.Target.EffectiveAPIProxy()
	proxyEnabled := effProxy.Enabled
	if in.APIProxyEnabled != nil {
		proxyEnabled = *in.APIProxyEnabled
	}
	proxyRewriteNS := effProxy.RewriteNamespaces
	if in.APIProxyRewriteNamespaces != nil {
		proxyRewriteNS = *in.APIProxyRewriteNamespaces
	}
	explicitImg := ""
	if in.Target.APIProxy != nil {
		explicitImg = strings.TrimSpace(in.Target.APIProxy.Image)
	}
	if v := strings.TrimSpace(in.APIProxyImage); v != "" {
		explicitImg = v
	}
	proxyImg := explicitImg
	if proxyImg == "" {
		if v := strings.TrimSpace(in.DefaultProxyImage); v != "" {
			proxyImg = v
		} else {
			proxyImg = effProxy.Image
		}
	}
	proxyPort := effProxy.Port
	if in.APIProxyPort > 0 {
		proxyPort = in.APIProxyPort
	}
	proxyCfg := APIProxyConfig{
		Enabled:           proxyEnabled,
		Image:             proxyImg,
		Port:              proxyPort,
		RewriteNamespaces: proxyRewriteNS,
	}
	if err := ValidateAPIProxyConfig(&proxyCfg); err != nil {
		return nil, fmt.Errorf("invalid apiProxy config: %w", err)
	}

	rewriteStrategy := in.Target.EffectiveRewriteStrategy()
	if strings.TrimSpace(string(in.RequestedRewriteStrategy)) != "" {
		rs, err := ParseRewriteStrategy(string(in.RequestedRewriteStrategy))
		if err != nil {
			return nil, err
		}
		rewriteStrategy = rs
	}

	manifestSourceDir := strings.TrimSpace(in.ManifestSourceDir)
	if manifestSourceDir == "" {
		if cfgManifest := strings.TrimSpace(in.Target.ManifestSource); cfgManifest != "" {
			if filepath.IsAbs(cfgManifest) || strings.TrimSpace(in.SourceDir) == "" {
				manifestSourceDir = filepath.Clean(cfgManifest)
			} else {
				manifestSourceDir = filepath.Join(in.SourceDir, cfgManifest)
			}
		} else {
			manifestSourceDir = in.SourceDir
		}
	}

	return &ResolvedSliceConfig{
		PreviewID:             in.PreviewID,
		Mode:                  mode,
		ModeReason:            modeReason,
		RewriteStrategy:       rewriteStrategy,
		ManifestSourceDir:     manifestSourceDir,
		ChangedFiles:          changedFiles,
		TargetGroup:           targetGroup,
		GroupMap:              in.Target.GroupMap(in.PreviewID, mode),
		SystemNamespace:       SystemNamespace(in.PreviewID),
		PlatformNamespace:     ResolvePlatformNamespace(in.PlatformNamespace),
		SliceTTL:              parsedTTL,
		CertTTL:               in.CertTTL,
		CertIssuer:            normIssuer,
		EnforcePSARestricted:  in.EnforcePSARestricted || in.Target.EnforcePSARestricted(),
		NetworkPolicy:         in.NetworkPolicy || in.Target.NetworkPolicyEnabled(),
		APIProxy:              proxyCfg,
		ExplicitAPIProxyImage: explicitImg,
		InjectAPIProxy:        proxyEnabled && (mode == ModeShard || proxyRewriteNS),
	}, nil
}
