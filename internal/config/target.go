package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	// TargetConfigFileName is the fixed target contract file placed at the root of the workload repo.
	TargetConfigFileName = "preview-target.yaml"

	// PlatformNamespace stores PreviewRecord / ApplySet parent ConfigMaps for lifecycle tracking.
	PlatformNamespace = "apislice-system"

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

	// LabelWorkloadNamespace opts a namespace into shared staging policies and controllers.
	LabelWorkloadNamespace = "staging.example.io/workload-namespace"

	// WebhookServiceName is the Service name serving a slice's admission webhook.
	WebhookServiceName = "app-operator-webhook"

	// WebhookTLSSecretName is the Secret name holding a slice's webhook TLS cert and key.
	WebhookTLSSecretName = "app-operator-webhook-tls"

	// OperatorServiceAccountName is the ServiceAccount name used by the operator Deployment.
	OperatorServiceAccountName = "app-operator"

	// OperatorDeploymentName is the Deployment name used by the operator.
	OperatorDeploymentName = "app-operator"
)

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

// TargetConfig describes the fixed API-dependent slice managed by apislice.
type TargetConfig struct {
	Name                    string           `json:"name"`
	BaseGroup               string           `json:"baseGroup"`
	Version                 string           `json:"version"`
	Kind                    string           `json:"kind"`
	Plural                  string           `json:"plural"`
	GoReferenceFiles        []string         `json:"goReferenceFiles"`
	ManifestDirs            []string         `json:"manifestDirs"`
	SharedContractAllowlist []AllowlistEntry `json:"sharedContractAllowlist,omitempty"`
}

// LoadTargetConfig reads and validates preview-target.yaml from sourceDir.
func LoadTargetConfig(sourceDir string) (*TargetConfig, error) {
	path := filepath.Join(sourceDir, TargetConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg TargetConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return &cfg, nil
}

// Validate checks required fields of TargetConfig.
func (c *TargetConfig) Validate() error {
	var errs []string
	if strings.TrimSpace(c.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(c.BaseGroup) == "" {
		errs = append(errs, "baseGroup is required")
	}
	if strings.TrimSpace(c.Version) == "" {
		errs = append(errs, "version is required")
	}
	if strings.TrimSpace(c.Kind) == "" {
		errs = append(errs, "kind is required")
	}
	if strings.TrimSpace(c.Plural) == "" {
		errs = append(errs, "plural is required")
	}
	if len(c.GoReferenceFiles) == 0 {
		errs = append(errs, "goReferenceFiles must not be empty")
	}
	if len(c.ManifestDirs) == 0 {
		errs = append(errs, "manifestDirs must not be empty")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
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

// PreviewClusterRoleName returns the ClusterRole name granting fenced permissions for a slice.
func PreviewClusterRoleName(previewID string) string {
	return "apislice-" + previewID + "-controller"
}

// PreviewRecordName returns the ApplySet parent / PreviewRecord ConfigMap name in PlatformNamespace.
func PreviewRecordName(previewID string) string {
	return "apislice-" + previewID
}
