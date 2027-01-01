package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PreviewSliceCRD describes one CRD managed by a PreviewSlice.
type PreviewSliceCRD struct {
	// Group optionally sets the original API group for this CRD (defaults to spec.baseGroup when omitted).
	Group                 string            `json:"group,omitempty"`
	Kind                  string            `json:"kind"`
	Plural                string            `json:"plural"`
	Versions              []string          `json:"versions"`
	StorageVersion        string            `json:"storageVersion"`
	ConversionEnabled     bool              `json:"conversionEnabled,omitempty"`
	ProbeSpecJSON         string            `json:"probeSpecJSON,omitempty"`
	VersionProbeSpecsJSON map[string]string `json:"versionProbeSpecsJSON,omitempty"`
}

// PreviewSliceOperator optionally overrides operator Kubernetes resource names, ports, args, and extra labels.
type PreviewSliceOperator struct {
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

// PreviewSliceAllowedResource declares extra non-forbidden RBAC allowlist entries.
type PreviewSliceAllowedResource struct {
	APIGroup  string   `json:"apiGroup"`
	Resources []string `json:"resources"`
	ReadOnly  bool     `json:"readOnly,omitempty"`
}

// PreviewSliceAPIProxy configures the optional apislice-apiproxy native sidecar.
type PreviewSliceAPIProxy struct {
	Enabled bool `json:"enabled,omitempty"`

	// Image optionally overrides the operator's default --proxy-image.
	Image string `json:"image,omitempty"`

	// Port sets the loopback HTTPS port (defaults to 16443; health port uses port+1).
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=65534
	Port int32 `json:"port,omitempty"`

	// RewriteNamespaces rewrites POST /api/v1/namespaces to prepend as-<id>- and attach routing labels.
	RewriteNamespaces bool `json:"rewriteNamespaces,omitempty"`
}

// PreviewSliceCertIssuerRef optionally delegates webhook TLS issuance to cert-manager.
type PreviewSliceCertIssuerRef struct {
	// Name is the cert-manager ClusterIssuer name.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Kind must be ClusterIssuer (namespaced Issuers cannot be referenced across dynamic slice namespaces).
	// +kubebuilder:default="ClusterIssuer"
	// +kubebuilder:validation:Enum=ClusterIssuer
	Kind string `json:"kind,omitempty"`

	// Group defaults to cert-manager.io.
	// +kubebuilder:default="cert-manager.io"
	Group string `json:"group,omitempty"`
}

// PreviewSliceSpec defines the desired state of a PreviewSlice managed by apislice-operator.
type PreviewSliceSpec struct {
	// PreviewID is the unique slice identifier (DNS-1123 label, 1..20 chars).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=20
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="previewID is immutable"
	PreviewID string `json:"previewID"`

	// Mode selects between API group isolation ("group") and shared-CRD label sharding ("shard").
	// +kubebuilder:default="group"
	// +kubebuilder:validation:Enum=group;shard
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="mode is immutable"
	Mode string `json:"mode,omitempty"`

	// BaseGroup is the operator's original API group.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="baseGroup is immutable"
	BaseGroup string `json:"baseGroup"`

	// TargetGroup is the effective API group (<id>.<baseGroup> for group mode, <baseGroup> for shard mode).
	// +kubebuilder:validation:MinLength=1
	TargetGroup string `json:"targetGroup"`

	// Image is the container image tag for the slice operator Deployment.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// TenantNamespaces lists logical tenant namespace suffixes provisioned under as-<id>-*.
	TenantNamespaces []string `json:"tenantNamespaces,omitempty"`

	// TTL optionally limits the lifetime of the slice (Go duration string, e.g. "24h").
	TTL string `json:"ttl,omitempty"`

	// ExtendedAt optionally resets the TTL origin timestamp when extending an existing slice via `apislice extend`.
	ExtendedAt *metav1.Time `json:"extendedAt,omitempty"`

	// CertTTL optionally overrides the self-signed webhook TLS certificate lifetime (or cert-manager Certificate duration).
	CertTTL string `json:"certTTL,omitempty"`

	// CertIssuerRef optionally delegates webhook TLS issuance and CA injection to cert-manager.
	CertIssuerRef *PreviewSliceCertIssuerRef `json:"certIssuerRef,omitempty"`

	// BundleConfigMapName names the ConfigMap in apislice-system containing rendered operator YAML docs
	// (crds.yaml, clusterrole.yaml, deployment.yaml, validatingwebhook.yaml, mutatingwebhook.yaml).
	// TLS Secrets are never submitted by CI; the operator mints and rotates them internally.
	// +kubebuilder:validation:MinLength=1
	BundleConfigMapName string `json:"bundleConfigMapName"`

	// CRDs declares every CRD belonging to this slice.
	CRDs []PreviewSliceCRD `json:"crds"`

	// Operator optionally overrides default operator resource names.
	Operator *PreviewSliceOperator `json:"operator,omitempty"`

	// ExtraAllowedResources declares extra non-forbidden RBAC allowlist entries.
	ExtraAllowedResources []PreviewSliceAllowedResource `json:"extraAllowedResources,omitempty"`

	// EnforcePSARestricted attaches Pod Security Admission restricted labels to slice namespaces.
	EnforcePSARestricted bool `json:"enforcePSARestricted,omitempty"`

	// NetworkPolicy synthesizes a least-privilege NetworkPolicy isolating the slice system controller pod.
	NetworkPolicy bool `json:"networkPolicy,omitempty"`

	// APIProxy configures optional apislice-apiproxy native sidecar injection.
	APIProxy *PreviewSliceAPIProxy `json:"apiProxy,omitempty"`
}

// PreviewSliceStatus defines the observed state of PreviewSlice.
type PreviewSliceStatus struct {
	ObservedGeneration       int64              `json:"observedGeneration,omitempty"`
	Phase                    string             `json:"phase,omitempty"`
	Message                  string             `json:"message,omitempty"`
	ApplySetID               string             `json:"applySetID,omitempty"`
	TargetGroup              string             `json:"targetGroup,omitempty"`
	SystemNamespace          string             `json:"systemNamespace,omitempty"`
	TenantNamespaces         []string           `json:"tenantNamespaces,omitempty"`
	ManagedRuntimeNamespaces []string           `json:"managedRuntimeNamespaces,omitempty"`
	LiveCRCount              int                `json:"liveCRCount,omitempty"`
	CertExpiresAt            *metav1.Time       `json:"certExpiresAt,omitempty"`
	ExpiresAt                *metav1.Time       `json:"expiresAt,omitempty"`
	StallReason              string             `json:"stallReason,omitempty"`
	RemainingCRCount         int                `json:"remainingCRCount,omitempty"`
	Conditions               []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.status.targetGroup`
// +kubebuilder:printcolumn:name="SystemNS",type=string,JSONPath=`.status.systemNamespace`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PreviewSlice is the Schema for platform-managed apislice environments.
type PreviewSlice struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PreviewSliceSpec   `json:"spec,omitempty"`
	Status PreviewSliceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PreviewSliceList contains a list of PreviewSlice.
type PreviewSliceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PreviewSlice `json:"items"`
}
