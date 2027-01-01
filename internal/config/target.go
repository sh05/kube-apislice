package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	// TargetConfigFileName is the target contract file placed at the root of the workload repo.
	TargetConfigFileName = "apislice.yaml"

	// LegacyTargetConfigFileName is the deprecated v0 target contract filename kept for backward compatibility.
	LegacyTargetConfigFileName = "preview-target.yaml"

	// DefaultPlatformNamespace is the default namespace storing PreviewRecord / ApplySet parent ConfigMaps.
	DefaultPlatformNamespace = "apislice-system"

	// LabelPreviewID identifies which slice owns a resource or tenant/runtime namespace.
	LabelPreviewID = "apislice.sh05.dev/preview-id"

	// LabelManagedBy marks resources managed by the apislice platform CLI.
	LabelManagedBy = "apislice.sh05.dev/managed-by"

	// LabelManagedByValue is the canonical value for LabelManagedBy.
	LabelManagedByValue = "apislice"

	// LabelSliceRole distinguishes system vs tenant namespaces within a slice.
	LabelSliceRole = "apislice.sh05.dev/role"

	// RoleSystem marks a slice's control-plane namespace.
	RoleSystem = "system"

	// RoleTenant marks a slice's user/tenant namespace.
	RoleTenant = "tenant"

	// LabelCreatedBy distinguishes controller-created runtime namespaces from platform-created ones.
	LabelCreatedBy = "apislice.sh05.dev/created-by"

	// CreatedByPreviewController marks runtime namespaces dynamically created by a preview controller.
	CreatedByPreviewController = "preview-controller"

	// CreatedByMainController marks runtime namespaces dynamically created by the main controller.
	CreatedByMainController = "main-controller"

	// LabelMainTenant marks main's user/tenant namespaces so main's webhook targets only them.
	LabelMainTenant = "apislice.sh05.dev/main-tenant"

	// LabelShardMode records whether a slice runs in group isolation or shared-CRD label shard mode.
	LabelShardMode = "apislice.sh05.dev/mode"

	// WebhookServiceName is the Service name serving a slice's admission/conversion webhook.
	WebhookServiceName = "app-operator-webhook"

	// WebhookTLSSecretName is the Secret name holding a slice's webhook TLS cert and key.
	WebhookTLSSecretName = "app-operator-webhook-tls"

	// OperatorServiceAccountName is the ServiceAccount name used by the operator Deployment.
	OperatorServiceAccountName = "app-operator"

	// OperatorDeploymentName is the Deployment name used by the operator.
	OperatorDeploymentName = "app-operator"

	// AnnotationCertManagerInjectCA triggers cert-manager cainjector to populate webhook/conversion caBundle.
	AnnotationCertManagerInjectCA = "cert-manager.io/inject-ca-from"

	// LabelPSAEnforce sets Kubernetes Pod Security Admission enforce level on slice namespaces.
	LabelPSAEnforce = "pod-security.kubernetes.io/enforce"

	// LabelPSAEnforceVersion pins Pod Security Admission enforce version on slice namespaces.
	LabelPSAEnforceVersion = "pod-security.kubernetes.io/enforce-version"

	// LabelPSAWarn sets Kubernetes Pod Security Admission warn level on slice namespaces.
	LabelPSAWarn = "pod-security.kubernetes.io/warn"

	// LabelPSAAudit sets Kubernetes Pod Security Admission audit level on slice namespaces.
	LabelPSAAudit = "pod-security.kubernetes.io/audit"

	// SystemNetworkPolicyName is the default NetworkPolicy isolating a slice's system controller pod.
	SystemNetworkPolicyName = "apislice-system-isolation"

	// ProxySidecarName is the container name of the injected apiproxy native sidecar.
	ProxySidecarName = "apislice-apiproxy"

	// ProxyTLSSecretName is the Secret name holding localhost TLS material for apiproxy.
	ProxyTLSSecretName = "apislice-apiproxy-tls"

	// ProxyCAConfigMapName is the ConfigMap name holding the apiproxy CA certificate mounted into manager.
	ProxyCAConfigMapName = "apislice-proxy-ca"

	// DefaultProxyPort is the default loopback HTTPS port listened on by apiproxy.
	DefaultProxyPort int32 = 16443

	// DefaultProxyImage is the default container image providing the `apislice apiproxy` subcommand.
	DefaultProxyImage = "ghcr.io/sh05/kube-apislice:latest"
)

// PlatformNamespace stores PreviewRecord / ApplySet parent ConfigMaps for lifecycle tracking.
// Override via APISLICE_NAMESPACE (or apislice-operator --namespace / CLI --platform-namespace).
var PlatformNamespace = envOrDefault("APISLICE_NAMESPACE", DefaultPlatformNamespace)

// ResolvePlatformNamespace returns the effective platform namespace using override,
// APISLICE_NAMESPACE, or DefaultPlatformNamespace (in precedence order).
func ResolvePlatformNamespace(override string) string {
	if v := strings.TrimSpace(override); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("APISLICE_NAMESPACE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(PlatformNamespace); v != "" {
		return v
	}
	return DefaultPlatformNamespace
}

// ParseAllowedProxyImagesFlag parses comma-separated allowed proxy image prefixes.
func ParseAllowedProxyImagesFlag(raw string) []string {
	var out []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

// ValidateProxyImageAllowed verifies that a CI-requested spec.apiProxy.image is permitted
// by the operator's allowlist (or defaults strictly to defaultImg and official kube-apislice images).
func ValidateProxyImageAllowed(requested, defaultImg string, allowedPrefixes []string) error {
	req := strings.TrimSpace(requested)
	if req == "" {
		return nil
	}
	if def := strings.TrimSpace(defaultImg); def != "" && req == def {
		return nil
	}
	if len(allowedPrefixes) == 0 {
		if req == DefaultProxyImage || strings.HasPrefix(req, "ghcr.io/sh05/kube-apislice:") || strings.HasPrefix(req, "ghcr.io/sh05/kube-apislice@sha256:") {
			return nil
		}
		return fmt.Errorf("spec.apiProxy.image %q is not allowed (omit to use operator --proxy-image, or configure --allowed-proxy-images)", req)
	}
	for _, prefix := range allowedPrefixes {
		if prefix != "" && strings.HasPrefix(req, prefix) {
			return nil
		}
	}
	return fmt.Errorf("spec.apiProxy.image %q does not match any allowed prefix in --allowed-proxy-images (%s)", req, strings.Join(allowedPrefixes, ", "))
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// ParseAllowedExtraResourcesFlag parses comma-separated "<group>:<resource>[:readonly]" entries
// (e.g. "batch:jobs,storage.k8s.io:storageclasses:readonly,:nodes:readonly") for platform-approved extra RBAC permissions.
func ParseAllowedExtraResourcesFlag(raw string) ([]AllowedResourceRule, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	type ruleKey struct {
		group    string
		readOnly bool
	}
	byKey := map[ruleKey][]string{}
	seen := map[ruleKey]map[string]bool{}
	var order []ruleKey
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, fmt.Errorf("invalid allowed-extra-resources entry %q (expected <group>:<resource> or <group>:<resource>:readonly)", entry)
		}
		group := strings.TrimSpace(parts[0])
		res := strings.TrimSpace(parts[1])
		readOnly := false
		if len(parts) == 3 {
			modeTok := strings.TrimSpace(parts[2])
			if strings.ContainsAny(modeTok, " \t\r\n") {
				return nil, fmt.Errorf("invalid allowed-extra-resources entry %q: whitespace is forbidden", entry)
			}
			if !strings.EqualFold(modeTok, "readonly") {
				return nil, fmt.Errorf("invalid allowed-extra-resources entry %q: third segment must be \"readonly\"", entry)
			}
			readOnly = true
		}
		if res == "" {
			return nil, fmt.Errorf("invalid allowed-extra-resources entry %q: resource name is required", entry)
		}
		if strings.ContainsAny(group, " \t\r\n") || strings.ContainsAny(res, " \t\r\n") {
			return nil, fmt.Errorf("invalid allowed-extra-resources entry %q: whitespace is forbidden", entry)
		}
		k := ruleKey{group: group, readOnly: readOnly}
		if seen[k] == nil {
			seen[k] = map[string]bool{}
			order = append(order, k)
		}
		if !seen[k][res] {
			seen[k][res] = true
			byKey[k] = append(byKey[k], res)
		}
	}
	out := make([]AllowedResourceRule, 0, len(order))
	for _, k := range order {
		out = append(out, AllowedResourceRule{APIGroup: k.group, Resources: byKey[k], ReadOnly: k.readOnly})
	}
	return out, nil
}

// CertIssuerRef identifies a cert-manager ClusterIssuer for webhook TLS provisioning.
type CertIssuerRef struct {
	Name  string `json:"name"`
	Kind  string `json:"kind,omitempty"`
	Group string `json:"group,omitempty"`
}

// Normalized returns a copy with trimmed fields and default Kind (ClusterIssuer) and Group (cert-manager.io).
func (r CertIssuerRef) Normalized() CertIssuerRef {
	out := CertIssuerRef{
		Name:  strings.TrimSpace(r.Name),
		Kind:  strings.TrimSpace(r.Kind),
		Group: strings.TrimSpace(r.Group),
	}
	if out.Kind == "" {
		out.Kind = "ClusterIssuer"
	} else if strings.EqualFold(out.Kind, "clusterissuer") {
		out.Kind = "ClusterIssuer"
	}
	if out.Group == "" {
		out.Group = "cert-manager.io"
	}
	return out
}

// String formats the normalized issuer reference as Kind/Name.
func (r CertIssuerRef) String() string {
	norm := r.Normalized()
	return norm.Kind + "/" + norm.Name
}

var dns1123SubdomainRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// ParseCertIssuerFlag parses --cert-issuer values ("name" or "ClusterIssuer/name").
// Namespaced Issuer is rejected because slice Certificates live in dynamic as-<id>-system namespaces.
func ParseCertIssuerFlag(raw string) (*CertIssuerRef, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var ref CertIssuerRef
	parts := strings.Split(trimmed, "/")
	switch len(parts) {
	case 1:
		ref = CertIssuerRef{
			Name:  parts[0],
			Kind:  "ClusterIssuer",
			Group: "cert-manager.io",
		}
	case 2:
		kind := strings.TrimSpace(parts[0])
		if !strings.EqualFold(kind, "clusterissuer") {
			return nil, fmt.Errorf("invalid cert-issuer kind %q (only ClusterIssuer is supported because slice Certificates reside in dynamic as-<id>-system namespaces)", kind)
		}
		ref = CertIssuerRef{
			Name:  strings.TrimSpace(parts[1]),
			Kind:  "ClusterIssuer",
			Group: "cert-manager.io",
		}
	default:
		return nil, fmt.Errorf("invalid --cert-issuer %q (expected <name> or ClusterIssuer/<name>)", raw)
	}
	if err := ValidateCertIssuerRef(&ref); err != nil {
		return nil, err
	}
	norm := ref.Normalized()
	return &norm, nil
}

// ValidateCertIssuerRef validates a cert-manager ClusterIssuer reference.
func ValidateCertIssuerRef(ref *CertIssuerRef) error {
	if ref == nil {
		return fmt.Errorf("cert-issuer reference is nil")
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" {
		return fmt.Errorf("cert-issuer name is required")
	}
	if len(name) > 253 || !dns1123SubdomainRegex.MatchString(name) {
		return fmt.Errorf("cert-issuer name %q must be a valid DNS-1123 subdomain", name)
	}
	kind := strings.TrimSpace(ref.Kind)
	if kind != "" && kind != "ClusterIssuer" {
		return fmt.Errorf("cert-issuer kind %q is unsupported (only ClusterIssuer is supported because slice Certificates reside in dynamic as-<id>-system namespaces)", kind)
	}
	group := strings.TrimSpace(ref.Group)
	if strings.ContainsAny(group, " \t\r\n") {
		return fmt.Errorf("cert-issuer group %q must not contain whitespace", group)
	}
	return nil
}

// SliceMode selects between API-group isolation and shared-CRD label sharding.
type SliceMode string

const (
	ModeAuto  SliceMode = "auto"
	ModeGroup SliceMode = "group"
	ModeShard SliceMode = "shard"
)

// ParseSliceMode parses and validates a slice mode string.
func ParseSliceMode(s string) (SliceMode, error) {
	switch SliceMode(strings.ToLower(strings.TrimSpace(s))) {
	case "", ModeAuto:
		return ModeAuto, nil
	case ModeGroup:
		return ModeGroup, nil
	case ModeShard:
		return ModeShard, nil
	default:
		return "", fmt.Errorf("invalid mode %q (must be auto, group, or shard)", s)
	}
}

// RewriteStrategy selects between Go AST + controller-gen rewriting and pure manifest object rewriting.
type RewriteStrategy string

const (
	RewriteStrategyGoAST        RewriteStrategy = "go-ast"
	RewriteStrategyManifestOnly RewriteStrategy = "manifest-only"
)

// ParseRewriteStrategy parses and validates a rewrite strategy string.
func ParseRewriteStrategy(s string) (RewriteStrategy, error) {
	switch RewriteStrategy(strings.ToLower(strings.TrimSpace(s))) {
	case "", RewriteStrategyGoAST:
		return RewriteStrategyGoAST, nil
	case RewriteStrategyManifestOnly:
		return RewriteStrategyManifestOnly, nil
	default:
		return "", fmt.Errorf("invalid rewriteStrategy %q (must be go-ast or manifest-only)", s)
	}
}

// DefaultTenantNamespaces lists the default logical tenant names provisioned for each slice.
var DefaultTenantNamespaces = []string{"team-alpha", "team-beta"}

var (
	dns1123LabelRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	reservedIDs       = map[string]bool{
		"main":    true,
		"system":  true,
		"default": true,
	}
)

// AllowlistEntry documents an explicit non-CRD shared contract string allowed to retain baseGroup references.
type AllowlistEntry struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

// CRDConfig describes one CRD under the target operator (defaults to baseGroup when group is omitted).
type CRDConfig struct {
	Group             string                    `json:"group,omitempty"`
	Kind              string                    `json:"kind"`
	Plural            string                    `json:"plural"`
	Versions          []string                  `json:"versions"`
	StorageVersion    string                    `json:"storageVersion,omitempty"`
	Conversion        bool                      `json:"conversion,omitempty"`
	ProbeSpec         map[string]any            `json:"probeSpec,omitempty"`
	VersionProbeSpecs map[string]map[string]any `json:"versionProbeSpecs,omitempty"`
}

// EffectiveGroup returns the CRD's configured API group, falling back to defaultBaseGroup.
func (c CRDConfig) EffectiveGroup(defaultBaseGroup string) string {
	if g := strings.TrimSpace(c.Group); g != "" {
		return g
	}
	return defaultBaseGroup
}

// GroupPair maps an original API group to its effective slice API group.
type GroupPair struct {
	BaseGroup   string
	TargetGroup string
}

// GroupMap deterministically maps one or more original API groups to effective slice API groups.
type GroupMap struct {
	pairs        []GroupPair // sorted lexicographically by BaseGroup
	baseToTarget map[string]string
	targetToBase map[string]string
}

// NewGroupMap constructs a GroupMap for previewID and mode from the given base groups.
func NewGroupMap(previewID string, mode SliceMode, baseGroups []string) GroupMap {
	seen := map[string]bool{}
	var unique []string
	for _, raw := range baseGroups {
		g := strings.TrimSpace(raw)
		if g == "" || seen[g] {
			continue
		}
		seen[g] = true
		unique = append(unique, g)
	}
	slices.Sort(unique)
	pairs := make([]GroupPair, 0, len(unique))
	for _, bg := range unique {
		tg := bg
		if mode == ModeGroup {
			tg = TargetGroup(previewID, bg)
		}
		pairs = append(pairs, GroupPair{BaseGroup: bg, TargetGroup: tg})
	}
	return NewGroupMapFromPairs(pairs)
}

// NewGroupMapFromPairs constructs a GroupMap from explicit BaseGroup -> TargetGroup pairs.
func NewGroupMapFromPairs(in []GroupPair) GroupMap {
	b2t := make(map[string]string, len(in))
	t2b := make(map[string]string, len(in))
	pairs := make([]GroupPair, 0, len(in))
	for _, p := range in {
		bg := strings.TrimSpace(p.BaseGroup)
		tg := strings.TrimSpace(p.TargetGroup)
		if bg == "" || tg == "" {
			continue
		}
		if _, exists := b2t[bg]; exists {
			continue
		}
		b2t[bg] = tg
		t2b[tg] = bg
		pairs = append(pairs, GroupPair{BaseGroup: bg, TargetGroup: tg})
	}
	slices.SortFunc(pairs, func(a, b GroupPair) int {
		return strings.Compare(a.BaseGroup, b.BaseGroup)
	})
	return GroupMap{
		pairs:        pairs,
		baseToTarget: b2t,
		targetToBase: t2b,
	}
}

// Pairs returns a copy of all mappings sorted lexicographically by BaseGroup.
func (m GroupMap) Pairs() []GroupPair {
	if len(m.pairs) == 0 {
		return nil
	}
	out := make([]GroupPair, len(m.pairs))
	copy(out, m.pairs)
	return out
}

// PairsLongestFirst returns a copy of all mappings sorted by BaseGroup length descending,
// then lexicographically by BaseGroup to prevent suffix-overlap corruption during replacement.
func (m GroupMap) PairsLongestFirst() []GroupPair {
	if len(m.pairs) == 0 {
		return nil
	}
	out := make([]GroupPair, len(m.pairs))
	copy(out, m.pairs)
	slices.SortFunc(out, func(a, b GroupPair) int {
		if len(a.BaseGroup) != len(b.BaseGroup) {
			if len(a.BaseGroup) > len(b.BaseGroup) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.BaseGroup, b.BaseGroup)
	})
	return out
}

// BaseGroups returns all base API groups sorted lexicographically.
func (m GroupMap) BaseGroups() []string {
	if len(m.pairs) == 0 {
		return nil
	}
	out := make([]string, len(m.pairs))
	for i, p := range m.pairs {
		out[i] = p.BaseGroup
	}
	return out
}

// TargetGroups returns all target API groups ordered by their sorted BaseGroup.
func (m GroupMap) TargetGroups() []string {
	if len(m.pairs) == 0 {
		return nil
	}
	out := make([]string, len(m.pairs))
	for i, p := range m.pairs {
		out[i] = p.TargetGroup
	}
	return out
}

// TargetGroupFor returns the mapped target API group for base, or base itself if unknown.
func (m GroupMap) TargetGroupFor(base string) string {
	if tg, ok := m.baseToTarget[base]; ok {
		return tg
	}
	return base
}

// BaseGroupFor returns the original base API group mapped to target, if present.
func (m GroupMap) BaseGroupFor(target string) (string, bool) {
	bg, ok := m.targetToBase[target]
	return bg, ok
}

// HasBaseGroup reports whether g is a base API group in this map.
func (m GroupMap) HasBaseGroup(g string) bool {
	_, ok := m.baseToTarget[g]
	return ok
}

// HasTargetGroup reports whether g is a target API group in this map.
func (m GroupMap) HasTargetGroup(g string) bool {
	_, ok := m.targetToBase[g]
	return ok
}

// Len returns the number of mapped API groups.
func (m GroupMap) Len() int {
	return len(m.pairs)
}

// BaseGroupsCSV returns comma-separated base API groups.
func (m GroupMap) BaseGroupsCSV() string {
	return strings.Join(m.BaseGroups(), ",")
}

// TargetGroupsCSV returns comma-separated target API groups.
func (m GroupMap) TargetGroupsCSV() string {
	return strings.Join(m.TargetGroups(), ",")
}

// MapString returns deterministic comma-separated "base=target" mappings.
func (m GroupMap) MapString() string {
	if len(m.pairs) == 0 {
		return ""
	}
	parts := make([]string, len(m.pairs))
	for i, p := range m.pairs {
		parts[i] = p.BaseGroup + "=" + p.TargetGroup
	}
	return strings.Join(parts, ",")
}

// EffectiveStorageVersion returns the configured storage version, or the first version if unset.
func (c CRDConfig) EffectiveStorageVersion() string {
	if strings.TrimSpace(c.StorageVersion) != "" {
		return c.StorageVersion
	}
	if len(c.Versions) > 0 {
		return c.Versions[0]
	}
	return ""
}

// ProbeSpecForVersion returns the DryRun probe spec for a specific version.
func (c CRDConfig) ProbeSpecForVersion(version string) map[string]any {
	if c.VersionProbeSpecs != nil {
		if spec, ok := c.VersionProbeSpecs[version]; ok && len(spec) > 0 {
			return spec
		}
	}
	if len(c.ProbeSpec) > 0 {
		return c.ProbeSpec
	}
	return nil
}

// KustomizeConfig defines overlay and artifact paths inside a target repository.
type KustomizeConfig struct {
	Overlay     string `json:"overlay,omitempty"`
	CRDBasesDir string `json:"crdBasesDir,omitempty"`
	RBACFile    string `json:"rbacFile,omitempty"`
	WebhookFile string `json:"webhookFile,omitempty"`
	SamplesDir  string `json:"samplesDir,omitempty"`
}

// ControllerGenConfig configures controller-gen inputs and output role name.
type ControllerGenConfig struct {
	APIPaths      string `json:"apiPaths,omitempty"`
	InternalPaths string `json:"internalPaths,omitempty"`
	RBACRoleName  string `json:"rbacRoleName,omitempty"`
}

// OperatorConfig allows customizing operator Kubernetes resource names, ports, args, and extra labels per target repo.
type OperatorConfig struct {
	ServiceAccountName   string            `json:"serviceAccountName,omitempty"`
	DeploymentName       string            `json:"deploymentName,omitempty"`
	WebhookServiceName   string            `json:"webhookServiceName,omitempty"`
	WebhookTLSSecretName string            `json:"webhookTLSSecretName,omitempty"`
	Args                 []string          `json:"args,omitempty"`
	WebhookCertDir       string            `json:"webhookCertDir,omitempty"`
	WebhookPort          int32             `json:"webhookPort,omitempty"`
	HealthPort           int32             `json:"healthPort,omitempty"`
	ExtraNamespaceLabels map[string]string `json:"extraNamespaceLabels,omitempty"`
	ExtraPodLabels       map[string]string `json:"extraPodLabels,omitempty"`
}

// ValidateOperatorConfig validates operator naming, ports, webhook cert path, and extra label keys.
func ValidateOperatorConfig(op *OperatorConfig) error {
	if op == nil {
		return nil
	}
	var errs []string
	for field, val := range map[string]string{
		"operator.serviceAccountName":   op.ServiceAccountName,
		"operator.deploymentName":       op.DeploymentName,
		"operator.webhookServiceName":   op.WebhookServiceName,
		"operator.webhookTLSSecretName": op.WebhookTLSSecretName,
	} {
		if strings.TrimSpace(val) == "" {
			continue
		}
		if len(val) > 63 || !dns1123LabelRegex.MatchString(val) {
			errs = append(errs, fmt.Sprintf("%s %q must be a valid DNS-1123 label (<= 63 chars)", field, val))
		}
	}
	if certDir := strings.TrimSpace(op.WebhookCertDir); certDir != "" {
		if !strings.HasPrefix(certDir, "/") || strings.Contains(certDir, "..") {
			errs = append(errs, fmt.Sprintf("operator.webhookCertDir %q must be an absolute path without '..'", op.WebhookCertDir))
		}
	}
	if op.WebhookPort < 0 || op.WebhookPort > 65535 {
		errs = append(errs, fmt.Sprintf("operator.webhookPort %d must be within 1..65535", op.WebhookPort))
	}
	if op.HealthPort < 0 || op.HealthPort > 65535 {
		errs = append(errs, fmt.Sprintf("operator.healthPort %d must be within 1..65535", op.HealthPort))
	}
	for k := range op.ExtraNamespaceLabels {
		if strings.HasPrefix(k, "apislice.sh05.dev/") ||
			strings.HasPrefix(k, "applyset.kubernetes.io/") ||
			strings.HasPrefix(k, "pod-security.kubernetes.io/") {
			errs = append(errs, fmt.Sprintf("operator.extraNamespaceLabels key %q uses a reserved prefix", k))
		}
	}
	for k := range op.ExtraPodLabels {
		if strings.HasPrefix(k, "apislice.sh05.dev/") ||
			strings.HasPrefix(k, "applyset.kubernetes.io/") {
			errs = append(errs, fmt.Sprintf("operator.extraPodLabels key %q uses a reserved prefix", k))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// SecurityConfig enables optional slice-level Pod Security Admission and NetworkPolicy hardening.
type SecurityConfig struct {
	EnforcePSARestricted bool `json:"enforcePSARestricted,omitempty"`
	NetworkPolicy        bool `json:"networkPolicy,omitempty"`
}

// APIProxyConfig configures the optional apislice-apiproxy native sidecar for zero-code-change sharding.
type APIProxyConfig struct {
	Enabled           bool   `json:"enabled,omitempty"`
	Image             string `json:"image,omitempty"`
	Port              int32  `json:"port,omitempty"`
	RewriteNamespaces bool   `json:"rewriteNamespaces,omitempty"`
}

// ValidateAPIProxyConfig validates apiProxy port and image settings.
func ValidateAPIProxyConfig(p *APIProxyConfig) error {
	if p == nil {
		return nil
	}
	if p.Port != 0 && (p.Port < 1024 || p.Port > 65534) {
		return fmt.Errorf("apiProxy.port %d must be within 1024..65534 (so health port port+1 stays <= 65535)", p.Port)
	}
	if strings.ContainsAny(p.Image, " \t\r\n") {
		return fmt.Errorf("apiProxy.image %q must not contain whitespace", p.Image)
	}
	return nil
}

// AllowedResourceRule declares extra non-forbidden RBAC resources allowed for a target operator.
type AllowedResourceRule struct {
	APIGroup  string   `json:"apiGroup"`
	Resources []string `json:"resources"`
	ReadOnly  bool     `json:"readOnly,omitempty"`
}

// TargetConfig describes the API-dependent slice contract managed by apislice (apislice.yaml).
type TargetConfig struct {
	APIVersion string `json:"apiVersion,omitempty"`
	ConfigKind string `json:"-"`
	// Kind holds either the legacy CRD Kind (preview-target.yaml) or contract kind (SliceConfig).
	Kind                    string                `json:"kind,omitempty"`
	Name                    string                `json:"name"`
	DefaultMode             SliceMode             `json:"defaultMode,omitempty"`
	RewriteStrategy         RewriteStrategy       `json:"rewriteStrategy,omitempty"`
	ManifestSource          string                `json:"manifestSource,omitempty"`
	BaseGroup               string                `json:"baseGroup"`
	Version                 string                `json:"version,omitempty"`
	Plural                  string                `json:"plural,omitempty"`
	CRDs                    []CRDConfig           `json:"crds,omitempty"`
	Kustomize               *KustomizeConfig      `json:"kustomize,omitempty"`
	ControllerGen           *ControllerGenConfig  `json:"controllerGen,omitempty"`
	Operator                *OperatorConfig       `json:"operator,omitempty"`
	Security                *SecurityConfig       `json:"security,omitempty"`
	APIProxy                *APIProxyConfig       `json:"apiProxy,omitempty"`
	ExtraAllowedResources   []AllowedResourceRule `json:"extraAllowedResources,omitempty"`
	GoReferenceFiles        []string              `json:"goReferenceFiles"`
	ManifestDirs            []string              `json:"manifestDirs"`
	APIDiffPaths            []string              `json:"apiDiffPaths,omitempty"`
	SharedContractAllowlist []AllowlistEntry      `json:"sharedContractAllowlist,omitempty"`
}

// LoadTargetConfig reads apislice.yaml (or falls back to preview-target.yaml) from sourceDir,
// normalizes legacy single-CRD contracts into CRDs, and validates required fields.
func LoadTargetConfig(sourceDir string) (*TargetConfig, error) {
	path := filepath.Join(sourceDir, TargetConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		legacyPath := filepath.Join(sourceDir, LegacyTargetConfigFileName)
		data, err = os.ReadFile(legacyPath)
		if err != nil {
			return nil, fmt.Errorf("read %s (or %s): %w", path, legacyPath, err)
		}
		path = legacyPath
	}

	var cfg TargetConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.normalize()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return &cfg, nil
}

func (c *TargetConfig) normalize() {
	if len(c.CRDs) == 0 && strings.TrimSpace(c.Kind) != "" && c.Kind != "SliceConfig" &&
		strings.TrimSpace(c.Plural) != "" && strings.TrimSpace(c.Version) != "" {
		c.CRDs = []CRDConfig{{
			Kind:           c.Kind,
			Plural:         c.Plural,
			Versions:       []string{c.Version},
			StorageVersion: c.Version,
		}}
	}
	if len(c.CRDs) > 0 {
		if c.Kind == "SliceConfig" {
			c.ConfigKind = c.Kind
		}
		for i := range c.CRDs {
			if strings.TrimSpace(c.CRDs[i].StorageVersion) == "" && len(c.CRDs[i].Versions) > 0 {
				c.CRDs[i].StorageVersion = c.CRDs[i].Versions[0]
			}
		}
		// Keep single-CRD compatibility fields populated from the primary CRD.
		primary := c.CRDs[0]
		if c.Version == "" {
			c.Version = primary.EffectiveStorageVersion()
		}
		if c.Plural == "" {
			c.Plural = primary.Plural
		}
		if c.Kind == "" || c.Kind == "SliceConfig" {
			c.ConfigKind = c.Kind
		}
	}
}

// Validate checks required fields and consistency of TargetConfig including source repo file lists.
func (c *TargetConfig) Validate() error {
	var errs []string
	if err := c.ValidateCore(); err != nil {
		errs = append(errs, err.Error())
	}
	if strings.TrimSpace(string(c.RewriteStrategy)) != "" {
		if _, err := ParseRewriteStrategy(string(c.RewriteStrategy)); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if c.EffectiveRewriteStrategy() == RewriteStrategyGoAST {
		if len(c.GoReferenceFiles) == 0 {
			errs = append(errs, "goReferenceFiles must not be empty")
		}
		if len(c.ManifestDirs) == 0 {
			errs = append(errs, "manifestDirs must not be empty")
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// EffectiveRewriteStrategy returns the configured rewriteStrategy, defaulting safely to go-ast.
func (c *TargetConfig) EffectiveRewriteStrategy() RewriteStrategy {
	if c != nil && strings.TrimSpace(string(c.RewriteStrategy)) != "" {
		if rs, err := ParseRewriteStrategy(string(c.RewriteStrategy)); err == nil {
			return rs
		}
	}
	return RewriteStrategyGoAST
}

// ValidateCore checks contract fields shared by both CLI apislice.yaml and in-cluster PreviewSlice CRs.
func (c *TargetConfig) ValidateCore() error {
	var errs []string
	if strings.TrimSpace(c.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(c.BaseGroup) == "" {
		errs = append(errs, "baseGroup is required")
	} else if len(c.BaseGroup) > 200 || !dns1123SubdomainRegex.MatchString(c.BaseGroup) {
		errs = append(errs, fmt.Sprintf("baseGroup %q must be a valid DNS-1123 subdomain (<= 200 chars)", c.BaseGroup))
	}
	if len(c.CRDs) == 0 {
		errs = append(errs, "crds must not be empty (or specify legacy version/kind/plural)")
	}
	seenGroupPlurals := map[string]bool{}
	for i, crd := range c.CRDs {
		prefix := fmt.Sprintf("crds[%d]", i)
		if g := strings.TrimSpace(crd.Group); g != "" {
			if len(g) > 200 || !dns1123SubdomainRegex.MatchString(g) {
				errs = append(errs, fmt.Sprintf("%s.group %q must be a valid DNS-1123 subdomain (<= 200 chars)", prefix, crd.Group))
			}
		}
		if strings.TrimSpace(crd.Kind) == "" {
			errs = append(errs, prefix+".kind is required")
		}
		if strings.TrimSpace(crd.Plural) == "" {
			errs = append(errs, prefix+".plural is required")
		} else if len(crd.Plural) > 63 || !dns1123LabelRegex.MatchString(crd.Plural) {
			errs = append(errs, fmt.Sprintf("%s.plural %q must be a valid DNS-1123 label (<= 63 chars)", prefix, crd.Plural))
		} else {
			key := crd.EffectiveGroup(c.BaseGroup) + "/" + crd.Plural
			if seenGroupPlurals[key] {
				errs = append(errs, fmt.Sprintf("%s.plural %q in group %q is duplicated", prefix, crd.Plural, crd.EffectiveGroup(c.BaseGroup)))
			} else {
				seenGroupPlurals[key] = true
			}
		}
		if len(crd.Versions) == 0 {
			errs = append(errs, prefix+".versions must not be empty")
		} else {
			for j, v := range crd.Versions {
				if strings.TrimSpace(v) == "" {
					errs = append(errs, fmt.Sprintf("%s.versions[%d] must not be empty", prefix, j))
				}
			}
			sv := crd.EffectiveStorageVersion()
			if !slices.Contains(crd.Versions, sv) {
				errs = append(errs, fmt.Sprintf("%s.storageVersion %q must be listed in versions %v", prefix, sv, crd.Versions))
			}
		}
	}
	if strings.TrimSpace(string(c.DefaultMode)) != "" {
		if _, err := ParseSliceMode(string(c.DefaultMode)); err != nil {
			errs = append(errs, fmt.Sprintf("defaultMode: %v", err))
		}
	}
	if err := ValidateOperatorConfig(c.Operator); err != nil {
		errs = append(errs, err.Error())
	}
	if err := ValidateAPIProxyConfig(c.APIProxy); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// PrimaryCRD returns the first declared CRD configuration.
func (c *TargetConfig) PrimaryCRD() CRDConfig {
	if len(c.CRDs) > 0 {
		return c.CRDs[0]
	}
	return CRDConfig{
		Kind:           c.Kind,
		Plural:         c.Plural,
		Versions:       []string{c.Version},
		StorageVersion: c.Version,
	}
}

// FindCRD returns the CRDConfig matching plural, if declared.
func (c *TargetConfig) FindCRD(plural string) (CRDConfig, bool) {
	for _, crd := range c.CRDs {
		if crd.Plural == plural {
			return crd, true
		}
	}
	return CRDConfig{}, false
}

// FindCRDByGroupAndPlural returns the CRDConfig matching effective API group and plural.
func (c *TargetConfig) FindCRDByGroupAndPlural(group, plural string) (CRDConfig, bool) {
	for _, crd := range c.CRDs {
		if crd.EffectiveGroup(c.BaseGroup) == group && crd.Plural == plural {
			return crd, true
		}
	}
	return CRDConfig{}, false
}

// AllBaseGroups returns a deduplicated sorted list of baseGroup and any per-CRD groups.
func (c *TargetConfig) AllBaseGroups() []string {
	seen := map[string]bool{}
	var out []string
	add := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" || seen[g] {
			return
		}
		seen[g] = true
		out = append(out, g)
	}
	add(c.BaseGroup)
	for _, crd := range c.CRDs {
		add(crd.EffectiveGroup(c.BaseGroup))
	}
	slices.Sort(out)
	return out
}

// GroupMap returns the GroupMap for all API groups declared on this TargetConfig.
func (c *TargetConfig) GroupMap(previewID string, mode SliceMode) GroupMap {
	return NewGroupMap(previewID, mode, c.AllBaseGroups())
}

// AllPlurals returns all declared CRD plural resource names.
func (c *TargetConfig) AllPlurals() []string {
	out := make([]string, 0, len(c.CRDs))
	for _, crd := range c.CRDs {
		out = append(out, crd.Plural)
	}
	return out
}

// AllVersions returns a deduplicated list of all versions declared across all CRDs.
func (c *TargetConfig) AllVersions() []string {
	seen := map[string]bool{}
	var out []string
	for _, crd := range c.CRDs {
		for _, v := range crd.Versions {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// AllKinds returns a lookup set of all declared CRD Kind names.
func (c *TargetConfig) AllKinds() map[string]bool {
	out := make(map[string]bool, len(c.CRDs))
	for _, crd := range c.CRDs {
		out[crd.Kind] = true
	}
	return out
}

// CRDBasesDir returns the configured CRD bases directory relative to the operator root.
func (c *TargetConfig) CRDBasesDir() string {
	if c.Kustomize != nil && strings.TrimSpace(c.Kustomize.CRDBasesDir) != "" {
		return filepath.Clean(c.Kustomize.CRDBasesDir)
	}
	return filepath.Join("config", "crd", "bases")
}

// RBACFile returns the configured ClusterRole YAML path relative to the operator root.
func (c *TargetConfig) RBACFile() string {
	if c.Kustomize != nil && strings.TrimSpace(c.Kustomize.RBACFile) != "" {
		return filepath.Clean(c.Kustomize.RBACFile)
	}
	return filepath.Join("config", "rbac", "role.yaml")
}

// WebhookFile returns the configured webhook manifests YAML path relative to the operator root.
func (c *TargetConfig) WebhookFile() string {
	if c.Kustomize != nil && strings.TrimSpace(c.Kustomize.WebhookFile) != "" {
		return filepath.Clean(c.Kustomize.WebhookFile)
	}
	return filepath.Join("config", "webhook", "manifests.yaml")
}

// SamplesDir returns the configured sample CR directory relative to the operator root.
func (c *TargetConfig) SamplesDir() string {
	if c.Kustomize != nil && strings.TrimSpace(c.Kustomize.SamplesDir) != "" {
		return filepath.Clean(c.Kustomize.SamplesDir)
	}
	return filepath.Join("config", "samples")
}

// KustomizeOverlay returns the optional Kustomize overlay path relative to the operator root.
func (c *TargetConfig) KustomizeOverlay() string {
	if c.Kustomize != nil && strings.TrimSpace(c.Kustomize.Overlay) != "" {
		return filepath.Clean(c.Kustomize.Overlay)
	}
	return ""
}

// EffectiveDefaultMode returns the configured default slice mode, defaulting safely to ModeGroup.
func (c *TargetConfig) EffectiveDefaultMode() SliceMode {
	if c != nil && strings.TrimSpace(string(c.DefaultMode)) != "" {
		if m, err := ParseSliceMode(string(c.DefaultMode)); err == nil {
			return m
		}
	}
	return ModeGroup
}

// EffectiveControllerGen returns controller-gen settings with sensible defaults.
func (c *TargetConfig) EffectiveControllerGen() ControllerGenConfig {
	cfg := ControllerGenConfig{
		APIPaths:      "./api/...",
		InternalPaths: "./internal/...",
		RBACRoleName:  "manager-role",
	}
	if c.ControllerGen != nil {
		if strings.TrimSpace(c.ControllerGen.APIPaths) != "" {
			cfg.APIPaths = c.ControllerGen.APIPaths
		}
		if strings.TrimSpace(c.ControllerGen.InternalPaths) != "" {
			cfg.InternalPaths = c.ControllerGen.InternalPaths
		}
		if strings.TrimSpace(c.ControllerGen.RBACRoleName) != "" {
			cfg.RBACRoleName = c.ControllerGen.RBACRoleName
		}
	}
	return cfg
}

// EffectiveOperator returns operator resource names, ports, args, and labels with default fallbacks.
func (c *TargetConfig) EffectiveOperator() OperatorConfig {
	cfg := OperatorConfig{
		ServiceAccountName:   OperatorServiceAccountName,
		DeploymentName:       OperatorDeploymentName,
		WebhookServiceName:   WebhookServiceName,
		WebhookTLSSecretName: WebhookTLSSecretName,
		WebhookCertDir:       "/tmp/k8s-webhook-server/serving-certs",
		WebhookPort:          9443,
		HealthPort:           8081,
	}
	if c != nil && c.Operator != nil {
		if strings.TrimSpace(c.Operator.ServiceAccountName) != "" {
			cfg.ServiceAccountName = strings.TrimSpace(c.Operator.ServiceAccountName)
		}
		if strings.TrimSpace(c.Operator.DeploymentName) != "" {
			cfg.DeploymentName = strings.TrimSpace(c.Operator.DeploymentName)
		}
		if strings.TrimSpace(c.Operator.WebhookServiceName) != "" {
			cfg.WebhookServiceName = strings.TrimSpace(c.Operator.WebhookServiceName)
		}
		if strings.TrimSpace(c.Operator.WebhookTLSSecretName) != "" {
			cfg.WebhookTLSSecretName = strings.TrimSpace(c.Operator.WebhookTLSSecretName)
		}
		if strings.TrimSpace(c.Operator.WebhookCertDir) != "" {
			cfg.WebhookCertDir = strings.TrimSpace(c.Operator.WebhookCertDir)
		}
		if c.Operator.WebhookPort > 0 {
			cfg.WebhookPort = c.Operator.WebhookPort
		}
		if c.Operator.HealthPort > 0 {
			cfg.HealthPort = c.Operator.HealthPort
		}
		if len(c.Operator.Args) > 0 {
			cfg.Args = append([]string(nil), c.Operator.Args...)
		}
		if len(c.Operator.ExtraNamespaceLabels) > 0 {
			cfg.ExtraNamespaceLabels = make(map[string]string, len(c.Operator.ExtraNamespaceLabels))
			for k, v := range c.Operator.ExtraNamespaceLabels {
				cfg.ExtraNamespaceLabels[k] = v
			}
		}
		if len(c.Operator.ExtraPodLabels) > 0 {
			cfg.ExtraPodLabels = make(map[string]string, len(c.Operator.ExtraPodLabels))
			for k, v := range c.Operator.ExtraPodLabels {
				cfg.ExtraPodLabels[k] = v
			}
		}
	}
	return cfg
}

// EnforcePSARestricted reports whether slice namespaces should carry Pod Security Admission restricted labels.
func (c *TargetConfig) EnforcePSARestricted() bool {
	return c != nil && c.Security != nil && c.Security.EnforcePSARestricted
}

// NetworkPolicyEnabled reports whether apislice should synthesize a NetworkPolicy in as-<id>-system.
func (c *TargetConfig) NetworkPolicyEnabled() bool {
	return c != nil && c.Security != nil && c.Security.NetworkPolicy
}

// EffectiveAPIProxy returns apiProxy settings with defaults filled in.
func (c *TargetConfig) EffectiveAPIProxy() APIProxyConfig {
	cfg := APIProxyConfig{
		Image: envOrDefault("APISLICE_PROXY_IMAGE", DefaultProxyImage),
		Port:  DefaultProxyPort,
	}
	if c != nil && c.APIProxy != nil {
		cfg.Enabled = c.APIProxy.Enabled
		cfg.RewriteNamespaces = c.APIProxy.RewriteNamespaces
		if strings.TrimSpace(c.APIProxy.Image) != "" {
			cfg.Image = strings.TrimSpace(c.APIProxy.Image)
		}
		if c.APIProxy.Port > 0 {
			cfg.Port = c.APIProxy.Port
		}
	}
	return cfg
}

// EffectiveAPIDiffPaths returns the paths checked by --mode=auto to detect API/CRD changes.
func (c *TargetConfig) EffectiveAPIDiffPaths() []string {
	if len(c.APIDiffPaths) > 0 {
		out := make([]string, 0, len(c.APIDiffPaths))
		for _, p := range c.APIDiffPaths {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{"api/", "config/crd/"}
}

// IsConfigFile reports whether rel is a target contract file skipped by residual scans.
func IsConfigFile(rel string) bool {
	base := filepath.Clean(rel)
	return base == TargetConfigFileName || base == LegacyTargetConfigFileName
}

// ValidatePreviewID enforces a DNS-1123 label of length 1..20 so as-<id>-<name> fits within 63 chars.
func ValidatePreviewID(id string) error {
	if len(id) == 0 || len(id) > 20 {
		return fmt.Errorf("preview id %q must be 1..20 characters", id)
	}
	if !dns1123LabelRegex.MatchString(id) {
		return fmt.Errorf("preview id %q must match DNS-1123 label ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$", id)
	}
	if reservedIDs[id] {
		return fmt.Errorf("preview id %q is reserved", id)
	}
	return nil
}

// ValidateTenantName validates a logical tenant namespace suffix (DNS-1123 label, 1..24 chars, not "system").
func ValidateTenantName(name string) error {
	if len(name) == 0 || len(name) > 24 {
		return fmt.Errorf("tenant name %q must be 1..24 characters", name)
	}
	if !dns1123LabelRegex.MatchString(name) {
		return fmt.Errorf("tenant name %q must match DNS-1123 label ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$", name)
	}
	if name == "system" {
		return fmt.Errorf("tenant name %q is reserved for the slice system namespace", name)
	}
	return nil
}

// TargetGroup returns the isolated API group for a slice.
func TargetGroup(previewID, baseGroup string) string {
	return previewID + "." + baseGroup
}

// GroupDashed converts dots to dashes (used in kubebuilder webhook paths).
func GroupDashed(group string) string {
	return strings.ReplaceAll(group, ".", "-")
}

// NamespacePrefix returns the fencing prefix reserved for a slice's namespaces.
func NamespacePrefix(previewID string) string {
	return "as-" + previewID + "-"
}

// SystemNamespace returns the control-plane namespace for a slice.
func SystemNamespace(previewID string) string {
	return NamespacePrefix(previewID) + "system"
}

// TenantNamespace returns the concrete tenant namespace name for a logical tenant within a slice.
func TenantNamespace(previewID, tenant string) string {
	return NamespacePrefix(previewID) + tenant
}

// PreviewCRDName returns the full CRD metadata.name for a plural and group.
func PreviewCRDName(plural, group string) string {
	return plural + "." + group
}

// PreviewCRDFilename returns the controller-gen CRD filename (<group>_<plural>.yaml).
func PreviewCRDFilename(group, plural string) string {
	return group + "_" + plural + ".yaml"
}

// PreviewWebhookConfigName returns the ValidatingWebhookConfiguration name for a slice.
func PreviewWebhookConfigName(previewID string) string {
	return "apislice-" + previewID + "-validating"
}

// PreviewMutatingWebhookConfigName returns the MutatingWebhookConfiguration name for a slice.
func PreviewMutatingWebhookConfigName(previewID string) string {
	return "apislice-" + previewID + "-mutating"
}

// PreviewClusterRoleName returns the ClusterRole name granting fenced permissions for a slice.
func PreviewClusterRoleName(previewID string) string {
	return "apislice-" + previewID + "-controller"
}

// PreviewRecordName returns the ApplySet parent / PreviewRecord ConfigMap name in PlatformNamespace.
func PreviewRecordName(previewID string) string {
	return "apislice-" + previewID
}
