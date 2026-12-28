package controller

import "strings"

// ShouldReconcileCR enforces ownership isolation between main, API-group slices, and label-sharded slices.
// - main (previewID == ""): ignores any CR carrying apislice.sh05.dev/preview-id or living in an as-* namespace.
// - shard slice (previewID != "" && shardMode): reconciles only CRs labeled apislice.sh05.dev/preview-id=<previewID>
//   AND residing inside managedNamespacePrefix (when set), preventing cross-namespace VAP denials.
// - group slice (previewID != "" && !shardMode): reconciles all CRs in its isolated API group.
func ShouldReconcileCR(previewID string, shardMode bool, managedNamespacePrefix, crNamespace string, crLabels map[string]string) bool {
	if previewID == "" {
		if crLabels != nil && crLabels[LabelPreviewID] != "" {
			return false
		}
		if strings.HasPrefix(crNamespace, "as-") {
			return false
		}
		return true
	}
	if shardMode {
		if crLabels == nil || crLabels[LabelPreviewID] != previewID {
			return false
		}
		if managedNamespacePrefix != "" && !strings.HasPrefix(crNamespace, managedNamespacePrefix) {
			return false
		}
		return true
	}
	return true
}

// ModeLabel returns "shard" when shardMode is true, otherwise "group".
func ModeLabel(shardMode bool) string {
	if shardMode {
		return "shard"
	}
	return "group"
}
