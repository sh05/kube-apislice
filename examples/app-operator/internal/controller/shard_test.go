package controller

import "testing"

func TestShouldReconcileCR(t *testing.T) {
	cases := []struct {
		name      string
		previewID string
		shardMode bool
		prefix    string
		ns        string
		labels    map[string]string
		want      bool
	}{
		{name: "main accepts unlabeled CR in team-alpha", previewID: "", ns: "team-alpha", labels: nil, want: true},
		{name: "main rejects preview-labeled CR", previewID: "", ns: "team-alpha", labels: map[string]string{LabelPreviewID: "pr-shard"}, want: false},
		{name: "main rejects CR inside as- namespace", previewID: "", ns: "as-pr-shard-team-alpha", labels: nil, want: false},
		{name: "shard accepts matching preview-id CR inside prefix", previewID: "pr-shard", shardMode: true, prefix: "as-pr-shard-", ns: "as-pr-shard-team-alpha", labels: map[string]string{LabelPreviewID: "pr-shard"}, want: true},
		{name: "shard ignores labeled CR outside managed prefix", previewID: "pr-shard", shardMode: true, prefix: "as-pr-shard-", ns: "team-alpha", labels: map[string]string{LabelPreviewID: "pr-shard"}, want: false},
		{name: "shard rejects unlabeled CR", previewID: "pr-shard", shardMode: true, prefix: "as-pr-shard-", ns: "as-pr-shard-team-alpha", labels: nil, want: false},
		{name: "shard rejects other preview-id CR", previewID: "pr-shard", shardMode: true, prefix: "as-pr-shard-", ns: "as-pr-shard-team-alpha", labels: map[string]string{LabelPreviewID: "pr-other"}, want: false},
		{name: "group accepts any CR in its isolated group", previewID: "pr-a", shardMode: false, prefix: "as-pr-a-", ns: "as-pr-a-team-alpha", labels: nil, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldReconcileCR(tc.previewID, tc.shardMode, tc.prefix, tc.ns, tc.labels); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
