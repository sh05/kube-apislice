package report

import (
	"strings"
	"testing"
	"time"

	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/state"
)

func TestFormatStatusMarkdown(t *testing.T) {
	now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	rec := &state.PreviewRecord{
		PreviewID:        "pr-conv",
		Mode:             config.ModeGroup,
		ModeReason:       "auto: detected 2 API/CRD change(s)",
		ApplySetID:       "applyset-abc-v1",
		BaseGroup:        "workloads.example.io",
		TargetGroup:      "pr-conv.workloads.example.io",
		SystemNamespace:  "as-pr-conv-system",
		TenantNamespaces: []string{"as-pr-conv-team-alpha", "as-pr-conv-team-beta"},
		Image:            "example.local/app-operator:pr-conv",
		Phase:            state.PhaseDeleteStalled,
		UpdatedAt:        now,
		CRDs: []state.CRDRecord{
			{Name: "appworkloads.pr-conv.workloads.example.io", Kind: "AppWorkload", Plural: "appworkloads", Versions: []string{"v1alpha1", "v1beta1"}, StorageVersion: "v1beta1", ConversionEnabled: true},
		},
		VerificationScope: state.NewVerificationScope(config.ModeGroup, "workloads.example.io", "pr-conv.workloads.example.io", []state.CRDRecord{
			{Name: "appworkloads.pr-conv.workloads.example.io", Kind: "AppWorkload", Plural: "appworkloads", Versions: []string{"v1alpha1", "v1beta1"}, StorageVersion: "v1beta1", ConversionEnabled: true},
		}),
		StallDiagnostics: &state.StallDiagnostics{
			StalledPhase:               state.PhaseWaitingCRDeletion,
			Reason:                     "1 CR(s) remained",
			ConversionProtectedCRDs:    []string{"appworkloads.pr-conv.workloads.example.io"},
			RemainingManagedNamespaces: []string{"as-pr-conv-rt-stuck"},
			RemainingCRs: []state.RemainingCRInfo{
				{CRD: "appworkloads.pr-conv.workloads.example.io", Namespace: "as-pr-conv-team-alpha", Name: "conv-stuck", Finalizers: []string{"f"}, StatusPhase: "Terminating"},
			},
		},
	}

	md := FormatStatusMarkdown(StatusReport{
		Record:                   rec,
		LiveCRCount:              1,
		LiveCRCountsByCRD:        map[string]int{"appworkloads": 1},
		ManagedRuntimeNamespaces: []string{"as-pr-conv-rt-stuck"},
		ControllerPods:           []state.PodHealthInfo{{Name: "app-operator-xyz", Phase: "Running", Ready: true}},
	})
	for _, needle := range []string{
		"<!-- apislice-status:pr-conv -->",
		"[STALLED]",
		"| Mode | `group` |",
		"| `AppWorkload` | `appworkloads` | `v1alpha1, v1beta1` | `v1beta1` | webhook | `1` |",
		"Teardown Stall Warning",
		"Conversion backend preserved",
		"conv-stuck",
		"Verification Scope",
		"Verified against shared staging",
		"Out of scope",
	} {
		if !strings.Contains(md, needle) {
			t.Errorf("markdown missing %q:\n%s", needle, md)
		}
	}
}

func TestFormatGCMarkdown(t *testing.T) {
	md := FormatGCMarkdown(&kube.GCReport{
		EvaluatedAt:  time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC),
		DefaultTTL:   "24h0m0s",
		StalledTTL:   "0s",
		DryRun:       true,
		Total:        2,
		Candidates:   1,
		SkippedCount: 1,
		Items: []kube.GCItem{
			{PreviewID: "pr-old", Mode: config.ModeGroup, Phase: state.PhaseReady, Age: "25h0m0s", EffectiveTTL: "24h0m0s", Action: kube.GCActionWouldDelete, Reason: "expired"},
			{PreviewID: "pr-new", Mode: config.ModeShard, Phase: state.PhaseReady, Age: "5m0s", EffectiveTTL: "24h0m0s", Action: kube.GCActionSkipped, Reason: "active"},
		},
	})
	for _, needle := range []string{"GC Report (`dry-run`)", "pr-old", "would-delete", "pr-new", "skipped"} {
		if !strings.Contains(md, needle) {
			t.Errorf("GC markdown missing %q:\n%s", needle, md)
		}
	}
}

func TestFormatListMarkdown(t *testing.T) {
	md := FormatListMarkdown([]SliceSummaryItem{
		{PreviewID: "pr-a", Mode: "group", Phase: state.PhaseReady, Age: "10m0s", TTL: "24h", CertExpiresAt: "2026-12-29T06:00:00Z", TargetGroup: "pr-a.workloads.example.io", SystemNS: "as-pr-a-system"},
	})
	for _, needle := range []string{"Managed Slices", "pr-a", "group", "Ready", "2026-12-29T06:00:00Z"} {
		if !strings.Contains(md, needle) {
			t.Errorf("list markdown missing %q:\n%s", needle, md)
		}
	}
}
