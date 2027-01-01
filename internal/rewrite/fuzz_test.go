package rewrite

import (
	"testing"

	"github.com/sh05/kube-apislice/internal/config"
)

func FuzzRewriteKubebuilderComment(f *testing.F) {
	const (
		baseGroup   = "workloads.example.io"
		targetGroup = "pr-fuzz.workloads.example.io"
	)
	gm := config.NewGroupMapFromPairs([]config.GroupPair{{BaseGroup: baseGroup, TargetGroup: targetGroup}})
	pairs := gm.PairsLongestFirst()
	for _, seed := range []string{
		"// +groupName=workloads.example.io",
		"// +kubebuilder:rbac:groups=workloads.example.io,resources=appworkloads,verbs=get;list;watch",
		"// +kubebuilder:webhook:path=/validate-workloads-example-io-v1alpha1-appworkload,mutating=false,failurePolicy=fail,groups=workloads.example.io",
		"// plain comment mentioning workloads.example.io",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		once := rewriteKubebuilderComment(text, gm, pairs)
		twice := rewriteKubebuilderComment(once, gm, pairs)
		if once != twice {
			t.Fatalf("rewriteKubebuilderComment is not idempotent:\ninput: %q\nonce:  %q\ntwice: %q", text, once, twice)
		}
	})
}
