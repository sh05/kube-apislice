package kube

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

func TestEnsureNamespaceOwnershipAndPSACleanup(t *testing.T) {
	ctx := context.Background()
	kc := kubefake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "foreign-ns",
			Labels: map[string]string{
				config.LabelPreviewID: "other-pr",
			},
		},
	})
	clients := &Clients{Kube: kc}

	// 1. Creates new slice namespace cleanly.
	desired := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-a-system",
			Labels: map[string]string{
				config.LabelPreviewID:         "pr-a",
				config.LabelPSAEnforce:        "restricted",
				config.LabelPSAEnforceVersion: "latest",
				config.LabelPSAWarn:           "restricted",
				config.LabelPSAAudit:          "restricted",
			},
		},
	}
	if err := ensureNamespace(ctx, clients, desired); err != nil {
		t.Fatalf("create namespace failed: %v", err)
	}

	// 2. Updates owned namespace and removes stale PSA labels when disabled.
	updatedDesired := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-a-system",
			Labels: map[string]string{
				config.LabelPreviewID: "pr-a",
				"custom":              "yes",
			},
		},
	}
	if err := ensureNamespace(ctx, clients, updatedDesired); err != nil {
		t.Fatalf("update owned namespace failed: %v", err)
	}
	got, err := kc.CoreV1().Namespaces().Get(ctx, "as-pr-a-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Labels["custom"] != "yes" {
		t.Fatalf("expected custom label applied, got %v", got.Labels)
	}
	if _, exists := got.Labels[config.LabelPSAEnforce]; exists {
		t.Fatalf("expected stale PSA enforce label removed, got %v", got.Labels)
	}

	// 3. Rejects adopting a pre-existing namespace with mismatched preview-id.
	err = ensureNamespace(ctx, clients, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "foreign-ns",
			Labels: map[string]string{
				config.LabelPreviewID: "pr-a",
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
		t.Fatalf("expected refusal to adopt foreign namespace, got %v", err)
	}
}

func TestUnionMembersAndApplySetPruneHelpers(t *testing.T) {
	m1 := applyset.MemberRef{Kind: "Namespace", Name: "as-pr-a-team-alpha"}
	m2 := applyset.MemberRef{Kind: "Namespace", Name: "as-pr-a-team-beta"}
	got := unionMembers([]applyset.MemberRef{m1}, []applyset.MemberRef{m1, m2})
	if len(got) != 2 {
		t.Fatalf("expected 2 unique members, got %+v", got)
	}

	shardRec := &state.PreviewRecord{PreviewID: "pr-s", Mode: config.ModeShard}
	if sel := crListOptionsForRecord(shardRec).LabelSelector; sel != config.LabelPreviewID+"=pr-s" {
		t.Fatalf("expected shard labelSelector, got %q", sel)
	}
	groupRec := &state.PreviewRecord{PreviewID: "pr-g", Mode: config.ModeGroup}
	if sel := crListOptionsForRecord(groupRec).LabelSelector; sel != "" {
		t.Fatalf("expected empty group labelSelector, got %q", sel)
	}

	kc := kubefake.NewClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "as-pr-a-team-gamma",
			Labels: map[string]string{
				config.LabelPreviewID: "pr-a",
				applyset.LabelPartOf:  "applyset-test",
			},
		},
	})
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "pr-a.workloads.example.io", Version: "v1alpha1", Resource: "appworkloads"}: "AppWorkloadList",
	})
	rec := &state.PreviewRecord{
		PreviewID:   "pr-a",
		ApplySetID:  "applyset-test",
		Mode:        config.ModeGroup,
		TargetGroup: "pr-a.workloads.example.io",
		CRDs:        []state.CRDRecord{{Kind: "AppWorkload", Plural: "appworkloads", StorageVersion: "v1alpha1"}},
	}
	if err := pruneRemovedMembers(context.Background(), &Clients{Kube: kc, Dynamic: dyn}, rec, []applyset.MemberRef{
		{Kind: "Namespace", Name: "as-pr-a-team-gamma"},
	}); err != nil {
		t.Fatalf("pruneRemovedMembers failed: %v", err)
	}
	if _, err := kc.CoreV1().Namespaces().Get(context.Background(), "as-pr-a-team-gamma", metav1.GetOptions{}); err == nil {
		t.Fatal("expected pruned namespace deleted")
	}
}
