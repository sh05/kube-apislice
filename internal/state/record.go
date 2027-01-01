package state

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
)

// RecordDataKey is the ConfigMap data key holding the serialized PreviewRecord JSON.
const RecordDataKey = "record.json"

// Phase represents the lifecycle state of an apislice environment.
type Phase string

const (
	PhaseApplying          Phase = "Applying"
	PhaseApplied           Phase = "Applied"
	PhaseReady             Phase = "Ready"
	PhaseDeletingCRs       Phase = "DeletingCRs"
	PhaseWaitingCRDeletion Phase = "WaitingCRDeletion"
	PhaseDeletingWebhook   Phase = "DeletingWebhook"
	PhaseDeletingWorkload  Phase = "DeletingWorkload"
	PhaseDeletingCRD       Phase = "DeletingCRD"
	PhaseDeletingNamespace Phase = "DeletingNamespace"
	PhaseDeleteStalled     Phase = "DeleteStalled"
	PhaseFailed            Phase = "Failed"
)

// CRDRecord describes one CRD tracked by a PreviewRecord.
type CRDRecord struct {
	Name              string                    `json:"name"`
	Group             string                    `json:"group,omitempty"`
	TargetGroup       string                    `json:"targetGroup,omitempty"`
	Kind              string                    `json:"kind"`
	Plural            string                    `json:"plural"`
	Versions          []string                  `json:"versions"`
	StorageVersion    string                    `json:"storageVersion"`
	ConversionEnabled bool                      `json:"conversionEnabled,omitempty"`
	ProbeSpec         map[string]any            `json:"probeSpec,omitempty"`
	VersionProbeSpecs map[string]map[string]any `json:"versionProbeSpecs,omitempty"`
}

// EffectiveGroup returns the CRD's original API group, falling back to fallback when unset.
func (c CRDRecord) EffectiveGroup(fallback string) string {
	if g := strings.TrimSpace(c.Group); g != "" {
		return g
	}
	return fallback
}

// EffectiveTargetGroup returns the CRD's effective slice API group, falling back to fallback when unset.
func (c CRDRecord) EffectiveTargetGroup(fallback string) string {
	if g := strings.TrimSpace(c.TargetGroup); g != "" {
		return g
	}
	return fallback
}

// ProbeSpecForVersion returns the readiness DryRun probe spec for a version.
func (c CRDRecord) ProbeSpecForVersion(version string) map[string]any {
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

// OwnedResources tracks every platform-applied resource owned by an apislice ApplySet.
type OwnedResources struct {
	SystemNamespace    string   `json:"systemNamespace"`
	TenantNamespaces   []string `json:"tenantNamespaces"`
	CRD                string   `json:"crd,omitempty"`
	CRDs               []string `json:"crds,omitempty"`
	ValidatingWebhook  string   `json:"validatingWebhook,omitempty"`
	MutatingWebhook    string   `json:"mutatingWebhook,omitempty"`
	ClusterRole        string   `json:"clusterRole"`
	ClusterRoleBinding string   `json:"clusterRoleBinding"`
	ServiceAccount     string   `json:"serviceAccount"`
	Deployment         string   `json:"deployment"`
	Service            string   `json:"service"`
	NetworkPolicy      string   `json:"networkPolicy,omitempty"`
	TLSSecret          string   `json:"tlsSecret"`
	TLSCertificate     string   `json:"tlsCertificate,omitempty"`
	ProxyTLSSecret     string   `json:"proxyTLSSecret,omitempty"`
	ProxyCAConfigMap   string   `json:"proxyCAConfigMap,omitempty"`
}

// EffectiveCRDs returns all owned CRD names, falling back to legacy single CRD field.
func (o OwnedResources) EffectiveCRDs() []string {
	if len(o.CRDs) > 0 {
		return o.CRDs
	}
	if o.CRD != "" {
		return []string{o.CRD}
	}
	return nil
}

// VerificationScope explicitly states what is verified against real shared staging and what is out of scope.
type VerificationScope struct {
	VerifiedAgainstStaging []string `json:"verifiedAgainstStaging"`
	OutOfScope             []string `json:"outOfScope"`
}

// RemainingCRInfo describes a CR that has not finished deleting.
type RemainingCRInfo struct {
	CRD               string   `json:"crd,omitempty"`
	Namespace         string   `json:"namespace"`
	Name              string   `json:"name"`
	DeletionTimestamp string   `json:"deletionTimestamp,omitempty"`
	Finalizers        []string `json:"finalizers,omitempty"`
	StatusPhase       string   `json:"statusPhase,omitempty"`
	StatusMessage     string   `json:"statusMessage,omitempty"`
}

// PodHealthInfo captures slice controller pod readiness.
type PodHealthInfo struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Ready     bool   `json:"ready"`
	Message   string `json:"message,omitempty"`
}

// SliceEventInfo captures a recent events.k8s.io/v1 Event associated with a PreviewSlice.
type SliceEventInfo struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Reason    string    `json:"reason"`
	Action    string    `json:"action,omitempty"`
	Note      string    `json:"note"`
}

// StallDiagnostics records exact details about why teardown halted.
type StallDiagnostics struct {
	StalledPhase               Phase             `json:"stalledPhase"`
	Reason                     string            `json:"reason"`
	RecordedAt                 time.Time         `json:"recordedAt"`
	RemainingCRs               []RemainingCRInfo `json:"remainingCRs,omitempty"`
	RemainingManagedNamespaces []string          `json:"remainingManagedNamespaces,omitempty"`
	ConversionProtectedCRDs    []string          `json:"conversionProtectedCRDs,omitempty"`
	ControllerPods             []PodHealthInfo   `json:"controllerPods,omitempty"`
}

// PreviewRecord persists ownership, ApplySet membership, lifecycle phase, verification scope, and diagnostics.
type PreviewRecord struct {
	PreviewID         string               `json:"previewID"`
	Mode              config.SliceMode     `json:"mode,omitempty"`
	ModeReason        string               `json:"modeReason,omitempty"`
	ApplySetID        string               `json:"applySetID"`
	BaseGroup         string               `json:"baseGroup"`
	TargetGroup       string               `json:"targetGroup"`
	Version           string               `json:"version"`
	Kind              string               `json:"kind"`
	Plural            string               `json:"plural"`
	CRDs              []CRDRecord          `json:"crds,omitempty"`
	SystemNamespace   string               `json:"systemNamespace"`
	TenantNamespaces  []string             `json:"tenantNamespaces"`
	NamespacePrefix   string               `json:"namespacePrefix"`
	Image             string               `json:"image"`
	Phase             Phase                `json:"phase"`
	AppliedDigest     string               `json:"appliedDigest,omitempty"`
	TTL               string               `json:"ttl,omitempty"`
	CertExpiresAt     time.Time             `json:"certExpiresAt,omitempty"`
	CertIssuerRef     *config.CertIssuerRef `json:"certIssuerRef,omitempty"`
	APIProxy          *config.APIProxyConfig `json:"apiProxy,omitempty"`
	CreatedAt         time.Time             `json:"createdAt,omitempty"`
	UpdatedAt         time.Time            `json:"updatedAt"`
	Members           []applyset.MemberRef `json:"members,omitempty"`
	OwnedResources    OwnedResources       `json:"ownedResources"`
	VerificationScope VerificationScope    `json:"verificationScope"`
	StallDiagnostics  *StallDiagnostics    `json:"stallDiagnostics,omitempty"`
}

// EffectiveMode returns the slice mode, defaulting to ModeGroup for legacy records.
func (r *PreviewRecord) EffectiveMode() config.SliceMode {
	if r.Mode == config.ModeShard {
		return config.ModeShard
	}
	return config.ModeGroup
}

// EffectiveCRDs returns all CRD records, falling back to legacy single-CRD fields.
func (r *PreviewRecord) EffectiveCRDs() []CRDRecord {
	if len(r.CRDs) > 0 {
		return r.CRDs
	}
	if r.Plural != "" && r.Version != "" && r.Kind != "" {
		name := r.OwnedResources.CRD
		if name == "" {
			name = config.PreviewCRDName(r.Plural, r.TargetGroup)
		}
		return []CRDRecord{{
			Name:           name,
			Kind:           r.Kind,
			Plural:         r.Plural,
			Versions:       []string{r.Version},
			StorageVersion: r.Version,
		}}
	}
	return nil
}

// NewCRDRecordsForGroups builds CRDRecord entries using per-CRD GroupMap resolution.
func NewCRDRecordsForGroups(target *config.TargetConfig, gm config.GroupMap) []CRDRecord {
	out := make([]CRDRecord, 0, len(target.CRDs))
	for _, c := range target.CRDs {
		bg := c.EffectiveGroup(target.BaseGroup)
		tg := gm.TargetGroupFor(bg)
		out = append(out, CRDRecord{
			Name:              config.PreviewCRDName(c.Plural, tg),
			Group:             bg,
			TargetGroup:       tg,
			Kind:              c.Kind,
			Plural:            c.Plural,
			Versions:          append([]string(nil), c.Versions...),
			StorageVersion:    c.EffectiveStorageVersion(),
			ConversionEnabled: c.Conversion && len(c.Versions) > 1,
			ProbeSpec:         c.ProbeSpec,
			VersionProbeSpecs: c.VersionProbeSpecs,
		})
	}
	return out
}

// NewCRDRecords builds CRDRecord entries from TargetConfig and targetGroup.
func NewCRDRecords(target *config.TargetConfig, targetGroup string) []CRDRecord {
	var gm config.GroupMap
	switch {
	case targetGroup == target.BaseGroup:
		gm = target.GroupMap("", config.ModeShard)
	case strings.HasSuffix(targetGroup, "."+target.BaseGroup):
		prefixID := strings.TrimSuffix(targetGroup, "."+target.BaseGroup)
		gm = target.GroupMap(prefixID, config.ModeGroup)
	default:
		pairs := make([]config.GroupPair, 0, len(target.AllBaseGroups()))
		for _, bg := range target.AllBaseGroups() {
			pairs = append(pairs, config.GroupPair{BaseGroup: bg, TargetGroup: targetGroup})
		}
		gm = config.NewGroupMapFromPairs(pairs)
	}
	return NewCRDRecordsForGroups(target, gm)
}

// NewVerificationScope returns the explicit staging verification matrix for a slice.
func NewVerificationScope(mode config.SliceMode, baseGroup, targetGroup string, crds []CRDRecord) VerificationScope {
	verified := []string{
		"Standard resources created inside slice namespaces are evaluated by shared staging cluster policies and controllers",
		"Preview controller Namespace and workload mutations are fenced to its own as-<id>-* prefix via ValidatingAdmissionPolicy",
		"Slice teardown preserves CRs, webhooks, conversion backends, and namespaces until CR finalizers and managed runtime namespaces finish deleting",
	}
	if mode == config.ModeShard {
		seenBase := map[string]bool{}
		var baseGroups []string
		for _, c := range crds {
			bg := c.EffectiveGroup(baseGroup)
			if bg != "" && !seenBase[bg] {
				seenBase[bg] = true
				baseGroups = append(baseGroups, bg)
			}
		}
		if len(baseGroups) == 0 && baseGroup != "" {
			baseGroups = []string{baseGroup}
		}
		verified = append(verified, fmt.Sprintf("Shared base CRDs (%s) are unchanged; webhooks and reconcilers are isolated via %s label", strings.Join(baseGroups, ", "), config.LabelPreviewID))
		return VerificationScope{
			VerifiedAgainstStaging: verified,
			OutOfScope: []string{
				"CRD schema, validation rule, or version/conversion changes (use --mode=group when API types change)",
				"Untrusted PR code execution (shared cluster sharding is not a security sandbox)",
			},
		}
	}
	var kinds []string
	seenTarget := map[string]bool{}
	var targetGroups []string
	hasConv := false
	for _, c := range crds {
		bg := c.EffectiveGroup(baseGroup)
		tg := c.EffectiveTargetGroup(targetGroup)
		kinds = append(kinds, fmt.Sprintf("%s/%s %s", bg, c.StorageVersion, c.Kind))
		if tg != "" && !seenTarget[tg] {
			seenTarget[tg] = true
			targetGroups = append(targetGroups, tg)
		}
		if c.ConversionEnabled {
			hasConv = true
		}
	}
	if len(targetGroups) == 0 && targetGroup != "" {
		targetGroups = []string{targetGroup}
	}
	if hasConv {
		verified = append(verified, "Multi-version CRD conversion webhook traffic is served from as-<id>-system with slice-local CA bundle and preserved until CR teardown completes")
	}
	return VerificationScope{
		VerifiedAgainstStaging: verified,
		OutOfScope: []string{
			fmt.Sprintf("Shared cluster components watching the original GVK(s) (%v) directly will not observe slice CRs under %s", kinds, strings.Join(targetGroups, ", ")),
			"Untrusted PR code execution (shared cluster slicing is not a security sandbox)",
		},
	}
}

// NewOwnedResources builds canonical resource names for a slice using default operator naming.
func NewOwnedResources(previewID string, mode config.SliceMode, crdNames []string, hasValidating, hasMutating bool, tenantNSNames []string) OwnedResources {
	return NewOwnedResourcesWithOperator(previewID, mode, config.OperatorConfig{
		ServiceAccountName:   config.OperatorServiceAccountName,
		DeploymentName:       config.OperatorDeploymentName,
		WebhookServiceName:   config.WebhookServiceName,
		WebhookTLSSecretName: config.WebhookTLSSecretName,
	}, crdNames, hasValidating, hasMutating, tenantNSNames)
}

// NewOwnedResourcesWithOperator builds canonical resource names using target-specific operator naming.
func NewOwnedResourcesWithOperator(previewID string, mode config.SliceMode, op config.OperatorConfig, crdNames []string, hasValidating, hasMutating bool, tenantNSNames []string) OwnedResources {
	if op.ServiceAccountName == "" {
		op.ServiceAccountName = config.OperatorServiceAccountName
	}
	if op.DeploymentName == "" {
		op.DeploymentName = config.OperatorDeploymentName
	}
	if op.WebhookServiceName == "" {
		op.WebhookServiceName = config.WebhookServiceName
	}
	if op.WebhookTLSSecretName == "" {
		op.WebhookTLSSecretName = config.WebhookTLSSecretName
	}
	crName := config.PreviewClusterRoleName(previewID)
	tenants := append([]string(nil), tenantNSNames...)
	var ownedCRDs []string
	primaryCRD := ""
	if mode != config.ModeShard && len(crdNames) > 0 {
		ownedCRDs = append([]string(nil), crdNames...)
		primaryCRD = ownedCRDs[0]
	}
	var vwc, mwc string
	if hasValidating {
		vwc = config.PreviewWebhookConfigName(previewID)
	}
	if hasMutating {
		mwc = config.PreviewMutatingWebhookConfigName(previewID)
	}
	return OwnedResources{
		SystemNamespace:    config.SystemNamespace(previewID),
		TenantNamespaces:   tenants,
		CRD:                primaryCRD,
		CRDs:               ownedCRDs,
		ValidatingWebhook:  vwc,
		MutatingWebhook:    mwc,
		ClusterRole:        crName,
		ClusterRoleBinding: crName,
		ServiceAccount:     op.ServiceAccountName,
		Deployment:         op.DeploymentName,
		Service:            op.WebhookServiceName,
		TLSSecret:          op.WebhookTLSSecretName,
	}
}

// Save writes or updates the PreviewRecord / KEP-3659 ApplySet parent ConfigMap in config.PlatformNamespace.
func Save(ctx context.Context, kube kubernetes.Interface, rec *PreviewRecord) error {
	cmName := config.PreviewRecordName(rec.PreviewID)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		now := time.Now().UTC()
		existing, err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, cmName, metav1.GetOptions{})
		getNotFound := apierrors.IsNotFound(err)
		if err != nil && !getNotFound {
			return err
		}
		if err == nil && rec.CreatedAt.IsZero() {
			if raw, ok := existing.Data[RecordDataKey]; ok {
				var prev PreviewRecord
				if jsonErr := json.Unmarshal([]byte(raw), &prev); jsonErr == nil && !prev.CreatedAt.IsZero() {
					rec.CreatedAt = prev.CreatedAt
				}
			}
		}
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = now
		}
		rec.UpdatedAt = now

		data, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal PreviewRecord: %w", err)
		}
		allNS := make([]string, 0, 1+len(rec.TenantNamespaces))
		if rec.SystemNamespace != "" {
			allNS = append(allNS, rec.SystemNamespace)
		}
		allNS = append(allNS, rec.TenantNamespaces...)

		parentLabels := applyset.ParentLabels(rec.ApplySetID, rec.PreviewID)
		parentLabels[config.LabelShardMode] = string(rec.EffectiveMode())
		parentAnnotations := applyset.ParentAnnotations(rec.Members, allNS)

		if getNotFound {
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:        cmName,
					Namespace:   config.PlatformNamespace,
					Labels:      parentLabels,
					Annotations: parentAnnotations,
				},
				Data: map[string]string{RecordDataKey: string(data)},
			}
			_, err = kube.CoreV1().ConfigMaps(config.PlatformNamespace).Create(ctx, cm, metav1.CreateOptions{})
			return err
		}
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		for k, v := range parentLabels {
			existing.Labels[k] = v
		}
		if existing.Annotations == nil {
			existing.Annotations = map[string]string{}
		}
		for k, v := range parentAnnotations {
			existing.Annotations[k] = v
		}
		if existing.Data == nil {
			existing.Data = map[string]string{}
		}
		existing.Data[RecordDataKey] = string(data)
		_, err = kube.CoreV1().ConfigMaps(config.PlatformNamespace).Update(ctx, existing, metav1.UpdateOptions{})
		return err
	})
}

// Load retrieves the PreviewRecord ConfigMap for previewID from config.PlatformNamespace.
func Load(ctx context.Context, kube kubernetes.Interface, previewID string) (*PreviewRecord, error) {
	cmName := config.PreviewRecordName(previewID)
	cm, err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, cmName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	raw, ok := cm.Data[RecordDataKey]
	if !ok {
		return nil, fmt.Errorf("ConfigMap %s/%s missing key %s", config.PlatformNamespace, cmName, RecordDataKey)
	}
	var rec PreviewRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return nil, fmt.Errorf("unmarshal PreviewRecord: %w", err)
	}
	return &rec, nil
}

// List returns all managed PreviewRecords stored in config.PlatformNamespace sorted by PreviewID.
func List(ctx context.Context, kube kubernetes.Interface) ([]*PreviewRecord, error) {
	list, err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: config.LabelManagedBy + "=" + config.LabelManagedByValue,
	})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]*PreviewRecord, 0, len(list.Items))
	for _, cm := range list.Items {
		raw, ok := cm.Data[RecordDataKey]
		if !ok {
			continue
		}
		var rec PreviewRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return nil, fmt.Errorf("unmarshal PreviewRecord from %s/%s: %w", cm.Namespace, cm.Name, err)
		}
		out = append(out, &rec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].PreviewID < out[j].PreviewID
	})
	return out, nil
}

// Delete removes the PreviewRecord / ApplySet parent ConfigMap for previewID.
func Delete(ctx context.Context, kube kubernetes.Interface, previewID string) error {
	cmName := config.PreviewRecordName(previewID)
	err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).Delete(ctx, cmName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
