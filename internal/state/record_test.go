package state

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
)

func TestSaveLoadListDeleteAndMetadata(t *testing.T) {
	ctx := context.Background()
	kubeClient := kubefake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: config.PlatformNamespace},
	})

	certExp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	applySetID := applyset.ComputeID(config.PreviewRecordName("pr-a"), config.PlatformNamespace, "ConfigMap", "")
	rec := &PreviewRecord{
		PreviewID:        "pr-a",
		Mode:             config.ModeGroup,
		ApplySetID:       applySetID,
		BaseGroup:        "workloads.example.io",
		TargetGroup:      "pr-a.workloads.example.io",
		Version:          "v1alpha1",
		Kind:             "AppWorkload",
		Plural:           "appworkloads",
		SystemNamespace:  "as-pr-a-system",
		TenantNamespaces: []string{"as-pr-a-team-alpha"},
		Phase:            PhaseApplying,
		CertExpiresAt:    certExp,
		Members: []applyset.MemberRef{
			{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: "as-pr-a-system"},
		},
	}

	if err := Save(ctx, kubeClient, rec); err != nil {
		t.Fatalf("Save initial: %v", err)
	}
	origCreatedAt := rec.CreatedAt
	if origCreatedAt.IsZero() {
		t.Fatal("expected CreatedAt to be populated on Save")
	}

	// Verify KEP-3659 ApplySet parent labels and annotations on ConfigMap.
	cm, err := kubeClient.CoreV1().ConfigMaps(config.PlatformNamespace).Get(ctx, config.PreviewRecordName("pr-a"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get parent ConfigMap: %v", err)
	}
	if cm.Labels[applyset.LabelID] != applySetID || cm.Labels[config.LabelShardMode] != "group" {
		t.Fatalf("unexpected parent labels: %v", cm.Labels)
	}
	if cm.Annotations[applyset.AnnotationTooling] == "" || cm.Annotations[applyset.AnnotationAdditionalNamespaces] == "" {
		t.Fatalf("missing KEP-3659 parent annotations: %v", cm.Annotations)
	}

	// Update without CreatedAt set -> must preserve original CreatedAt and persist StallDiagnostics.
	updateRec := *rec
	updateRec.CreatedAt = time.Time{}
	updateRec.Phase = PhaseDeleteStalled
	updateRec.StallDiagnostics = &StallDiagnostics{
		StalledPhase: PhaseWaitingCRDeletion,
		Reason:       "1 CR remained",
		RecordedAt:   time.Now().UTC(),
		RemainingCRs: []RemainingCRInfo{{Namespace: "as-pr-a-team-alpha", Name: "stuck"}},
	}
	if err := Save(ctx, kubeClient, &updateRec); err != nil {
		t.Fatalf("Save update: %v", err)
	}
	loaded, err := Load(ctx, kubeClient, "pr-a")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.CreatedAt.Equal(origCreatedAt) {
		t.Fatalf("CreatedAt changed across update: %v -> %v", origCreatedAt, loaded.CreatedAt)
	}
	if !loaded.CertExpiresAt.Equal(certExp) {
		t.Fatalf("CertExpiresAt mismatch: got %v want %v", loaded.CertExpiresAt, certExp)
	}
	if loaded.StallDiagnostics == nil || len(loaded.StallDiagnostics.RemainingCRs) != 1 {
		t.Fatalf("StallDiagnostics not preserved: %+v", loaded.StallDiagnostics)
	}

	// Add second record and verify List returns sorted records.
	recB := &PreviewRecord{
		PreviewID:   "pr-b",
		Mode:        config.ModeShard,
		ApplySetID:  applyset.ComputeID(config.PreviewRecordName("pr-b"), config.PlatformNamespace, "ConfigMap", ""),
		BaseGroup:   "workloads.example.io",
		TargetGroup: "workloads.example.io",
		Phase:       PhaseReady,
	}
	if err := Save(ctx, kubeClient, recB); err != nil {
		t.Fatalf("Save pr-b: %v", err)
	}
	all, err := List(ctx, kubeClient)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 || all[0].PreviewID != "pr-a" || all[1].PreviewID != "pr-b" {
		t.Fatalf("unexpected List result: %+v", all)
	}

	// Delete pr-a and confirm idempotent deletion.
	if err := Delete(ctx, kubeClient, "pr-a"); err != nil {
		t.Fatalf("Delete pr-a: %v", err)
	}
	if err := Delete(ctx, kubeClient, "pr-a"); err != nil {
		t.Fatalf("idempotent Delete pr-a: %v", err)
	}
	if _, err := Load(ctx, kubeClient, "pr-a"); !apierrors.IsNotFound(err) {
		t.Fatalf("expected NotFound after Delete, got %v", err)
	}
}

func TestEffectiveCRDsLegacyFallback(t *testing.T) {
	rec := &PreviewRecord{
		TargetGroup:    "pr-leg.workloads.example.io",
		Version:        "v1alpha1",
		Kind:           "AppWorkload",
		Plural:         "appworkloads",
		OwnedResources: OwnedResources{CRD: "appworkloads.pr-leg.workloads.example.io"},
	}
	crds := rec.EffectiveCRDs()
	if len(crds) != 1 || crds[0].Name != "appworkloads.pr-leg.workloads.example.io" || crds[0].StorageVersion != "v1alpha1" {
		t.Fatalf("unexpected legacy EffectiveCRDs: %+v", crds)
	}
	if rec.EffectiveMode() != config.ModeGroup {
		t.Fatalf("expected legacy EffectiveMode=group, got %s", rec.EffectiveMode())
	}
}
