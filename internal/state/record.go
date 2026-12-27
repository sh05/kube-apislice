package state

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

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

// OwnedResources tracks every platform-applied resource owned by an apislice ApplySet.
type OwnedResources struct {
	SystemNamespace    string   `json:"systemNamespace"`
	TenantNamespaces   []string `json:"tenantNamespaces"`
	CRD                string   `json:"crd"`
	ValidatingWebhook  string   `json:"validatingWebhook"`
	ClusterRole        string   `json:"clusterRole"`
	ClusterRoleBinding string   `json:"clusterRoleBinding"`
	ServiceAccount     string   `json:"serviceAccount"`
	Deployment         string   `json:"deployment"`
	Service            string   `json:"service"`
	TLSSecret          string   `json:"tlsSecret"`
}

// VerificationScope explicitly states what is verified against real shared staging and what is out of scope.
type VerificationScope struct {
	VerifiedAgainstStaging []string `json:"verifiedAgainstStaging"`
	OutOfScope             []string `json:"outOfScope"`
}

// RemainingCRInfo describes a CR that has not finished deleting.
type RemainingCRInfo struct {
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

// StallDiagnostics records exact details about why teardown halted.
type StallDiagnostics struct {
	StalledPhase               Phase             `json:"stalledPhase"`
	Reason                     string            `json:"reason"`
	RecordedAt                 time.Time         `json:"recordedAt"`
	RemainingCRs               []RemainingCRInfo `json:"remainingCRs,omitempty"`
	RemainingManagedNamespaces []string          `json:"remainingManagedNamespaces,omitempty"`
	ControllerPods             []PodHealthInfo   `json:"controllerPods,omitempty"`
}

// PreviewRecord persists ownership, ApplySet membership, lifecycle phase, verification scope, and diagnostics.
type PreviewRecord struct {
	PreviewID         string               `json:"previewID"`
	ApplySetID        string               `json:"applySetID"`
	BaseGroup         string               `json:"baseGroup"`
	TargetGroup       string               `json:"targetGroup"`
	Version           string               `json:"version"`
	Kind              string               `json:"kind"`
	Plural            string               `json:"plural"`
	SystemNamespace   string               `json:"systemNamespace"`
	TenantNamespaces  []string             `json:"tenantNamespaces"`
	NamespacePrefix   string               `json:"namespacePrefix"`
	Image             string               `json:"image"`
	Phase             Phase                `json:"phase"`
	UpdatedAt         time.Time            `json:"updatedAt"`
	Members           []applyset.MemberRef `json:"members,omitempty"`
	OwnedResources    OwnedResources       `json:"ownedResources"`
	VerificationScope VerificationScope    `json:"verificationScope"`
	StallDiagnostics  *StallDiagnostics    `json:"stallDiagnostics,omitempty"`
}

// NewVerificationScope returns the explicit staging verification matrix for a slice.
func NewVerificationScope(baseGroup, targetGroup, version, kind string) VerificationScope {
	return VerificationScope{
		VerifiedAgainstStaging: []string{
			"Controller-created runtime Namespaces carry staging.example.io/workload-namespace=true and are evaluated by shared staging policies",
			"Standard apps/v1 Deployments created inside runtime Namespaces are validated by shared staging ValidatingAdmissionPolicy",
			"Standard v1 Services created inside runtime Namespaces are reconciled by shared staging staging-policy-controller into NetworkPolicies",
			"Preview controller Namespace and workload mutations are fenced to its own as-<id>-* prefix via ValidatingAdmissionPolicy",
		},
		OutOfScope: []string{
			fmt.Sprintf("Shared cluster components watching the original GVK (%s/%s %s) directly will not observe slice CRs under %s", baseGroup, version, kind, targetGroup),
			"Untrusted PR code execution (shared cluster slicing is not a security sandbox)",
		},
	}
}

// NewOwnedResources builds canonical resource names for a slice.
func NewOwnedResources(previewID, targetGroup, plural string, tenantNSNames []string) OwnedResources {
	crName := config.PreviewClusterRoleName(previewID)
	tenants := append([]string(nil), tenantNSNames...)
	return OwnedResources{
		SystemNamespace:    config.SystemNamespace(previewID),
		TenantNamespaces:   tenants,
		CRD:                config.PreviewCRDName(plural, targetGroup),
		ValidatingWebhook:  config.PreviewWebhookConfigName(previewID),
		ClusterRole:        crName,
		ClusterRoleBinding: crName,
		ServiceAccount:     config.OperatorServiceAccountName,
		Deployment:         config.OperatorDeploymentName,
		Service:            config.WebhookServiceName,
		TLSSecret:          config.WebhookTLSSecretName,
	}
}

// Save writes or updates the PreviewRecord / KEP-3659 ApplySet parent ConfigMap in config.PlatformNamespace.
func Save(ctx context.Context, kube kubernetes.Interface, rec *PreviewRecord) error {
	rec.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal PreviewRecord: %w", err)
	}
	cmName := config.PreviewRecordName(rec.PreviewID)
	allNS := make([]string, 0, 1+len(rec.TenantNamespaces))
	if rec.SystemNamespace != "" {
		allNS = append(allNS, rec.SystemNamespace)
	}
	allNS = append(allNS, rec.TenantNamespaces...)

	parentLabels := applyset.ParentLabels(rec.ApplySetID, rec.PreviewID)
	parentAnnotations := applyset.ParentAnnotations(rec.Members, allNS)

	existing, err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, cmName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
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
	if err != nil {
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

// Delete removes the PreviewRecord / ApplySet parent ConfigMap for previewID.
func Delete(ctx context.Context, kube kubernetes.Interface, previewID string) error {
	cmName := config.PreviewRecordName(previewID)
	err := kube.CoreV1().ConfigMaps(config.PlatformNamespace).Delete(ctx, cmName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
