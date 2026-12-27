package applyset

import (
	"strings"
	"testing"

	"github.com/sh05/kube-apislice/internal/config"
)

func TestComputeIDFormatAndDeterminism(t *testing.T) {
	id1 := ComputeID("apislice-pr-a", config.PlatformNamespace, "ConfigMap", "")
	id2 := ComputeID("apislice-pr-a", config.PlatformNamespace, "ConfigMap", "")
	id3 := ComputeID("apislice-pr-b", config.PlatformNamespace, "ConfigMap", "")

	if id1 != id2 {
		t.Fatalf("expected deterministic ID, got %q vs %q", id1, id2)
	}
	if id1 == id3 {
		t.Fatalf("expected distinct IDs for different parents, both %q", id1)
	}
	if !strings.HasPrefix(id1, "applyset-") || !strings.HasSuffix(id1, "-v1") {
		t.Fatalf("unexpected KEP-3659 ApplySet ID format: %q", id1)
	}
	// base64url(sha256) without padding is 43 chars.
	encoded := strings.TrimSuffix(strings.TrimPrefix(id1, "applyset-"), "-v1")
	if len(encoded) != 43 {
		t.Fatalf("expected 43-char base64url hash, got %d (%q)", len(encoded), encoded)
	}
}

func TestParentAnnotationsAndDiffRemoved(t *testing.T) {
	prev := []MemberRef{
		{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: "as-pr-a-system"},
		{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: "as-pr-a-team-alpha"},
		{Group: "", Version: "v1", Kind: "Namespace", Resource: "namespaces", Name: "as-pr-a-team-gamma"},
		{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "as-pr-a-system", Name: "app-operator"},
	}
	cur := []MemberRef{prev[0], prev[1], prev[3]}

	ann := ParentAnnotations(cur, []string{"as-pr-a-system", "as-pr-a-team-alpha", config.PlatformNamespace})
	if ann[AnnotationTooling] != AnnotationToolingValue {
		t.Errorf("unexpected tooling annotation: %q", ann[AnnotationTooling])
	}
	if ann[AnnotationContainsGroupKinds] != "Deployment.apps,Namespace" {
		t.Errorf("unexpected contains-group-kinds: %q", ann[AnnotationContainsGroupKinds])
	}
	if ann[AnnotationAdditionalNamespaces] != "as-pr-a-system,as-pr-a-team-alpha" {
		t.Errorf("unexpected additional-namespaces: %q", ann[AnnotationAdditionalNamespaces])
	}

	removed := DiffRemoved(prev, cur)
	if len(removed) != 1 || removed[0].Name != "as-pr-a-team-gamma" {
		t.Fatalf("unexpected removed members: %+v", removed)
	}
}
