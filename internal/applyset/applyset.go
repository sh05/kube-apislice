package applyset

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	"github.com/sh05/kube-apislice/internal/config"
)

const (
	// LabelID marks the KEP-3659 ApplySet parent object.
	LabelID = "applyset.kubernetes.io/id"

	// LabelPartOf links each ApplySet member object to its parent ID.
	LabelPartOf = "applyset.kubernetes.io/part-of"

	// AnnotationTooling identifies the tool managing the ApplySet.
	AnnotationTooling = "applyset.kubernetes.io/tooling"

	// AnnotationToolingValue is the canonical tooling identifier for apislice.
	AnnotationToolingValue = "apislice/v0.1"

	// AnnotationContainsGroupKinds lists the GroupKinds present in the ApplySet.
	AnnotationContainsGroupKinds = "applyset.kubernetes.io/contains-group-kinds"

	// AnnotationAdditionalNamespaces lists namespaces outside the parent's namespace holding members.
	AnnotationAdditionalNamespaces = "applyset.kubernetes.io/additional-namespaces"
)

// MemberRef uniquely identifies an object managed as part of a KEP-3659 ApplySet.
type MemberRef struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// Key returns a deterministic unique string for the member reference.
func (m MemberRef) Key() string {
	return fmt.Sprintf("%s/%s/%s/%s", m.Group, m.Kind, m.Namespace, m.Name)
}

// GroupKindString formats the member's GroupKind per KEP-3659 (`Kind` for core, `Kind.group` otherwise).
func (m MemberRef) GroupKindString() string {
	if m.Group == "" {
		return m.Kind
	}
	return m.Kind + "." + m.Group
}

// ComputeID computes the canonical KEP-3659 ApplySet ID from the parent object identity.
func ComputeID(name, namespace, kind, group string) string {
	raw := fmt.Sprintf("%s.%s.%s.%s", name, namespace, kind, group)
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("applyset-%s-v1", base64.RawURLEncoding.EncodeToString(sum[:]))
}

// ParentLabels returns standard labels for the KEP-3659 ApplySet parent ConfigMap.
func ParentLabels(applySetID, previewID string) map[string]string {
	return map[string]string{
		LabelID:               applySetID,
		config.LabelPreviewID: previewID,
		config.LabelManagedBy: config.LabelManagedByValue,
	}
}

// MemberLabels returns standard labels applied to every object owned by the ApplySet.
func MemberLabels(applySetID, previewID string) map[string]string {
	return map[string]string{
		LabelPartOf:           applySetID,
		config.LabelPreviewID: previewID,
		config.LabelManagedBy: config.LabelManagedByValue,
	}
}

// ParentAnnotations computes KEP-3659 tooling, contains-group-kinds, and additional-namespaces annotations.
func ParentAnnotations(members []MemberRef, namespaces []string) map[string]string {
	gkSet := map[string]bool{}
	for _, m := range members {
		gkSet[m.GroupKindString()] = true
	}
	gks := make([]string, 0, len(gkSet))
	for gk := range gkSet {
		gks = append(gks, gk)
	}
	sort.Strings(gks)

	nsSet := map[string]bool{}
	for _, ns := range namespaces {
		if ns != "" && ns != config.PlatformNamespace {
			nsSet[ns] = true
		}
	}
	extraNS := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		extraNS = append(extraNS, ns)
	}
	sort.Strings(extraNS)

	return map[string]string{
		AnnotationTooling:              AnnotationToolingValue,
		AnnotationContainsGroupKinds:   strings.Join(gks, ","),
		AnnotationAdditionalNamespaces: strings.Join(extraNS, ","),
	}
}

// DiffRemoved returns members present in previous that are no longer present in current,
// sorted deterministically by Key.
func DiffRemoved(previous, current []MemberRef) []MemberRef {
	curSet := make(map[string]bool, len(current))
	for _, m := range current {
		curSet[m.Key()] = true
	}
	var removed []MemberRef
	for _, m := range previous {
		if !curSet[m.Key()] {
			removed = append(removed, m)
		}
	}
	sort.Slice(removed, func(i, j int) bool {
		return removed[i].Key() < removed[j].Key()
	})
	return removed
}
