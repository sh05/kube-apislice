package report

import (
	"fmt"
	"strings"
	"time"

	"github.com/sh05/kube-apislice/internal/applyset"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/state"
)

// StatusReport bundles the live cluster status returned by `apislice status`.
type StatusReport struct {
	Record                   *state.PreviewRecord   `json:"record"`
	LiveCRCount              int                    `json:"liveCRCount"`
	LiveCRCountsByCRD        map[string]int         `json:"liveCRCountsByCRD,omitempty"`
	ManagedRuntimeNamespaces []string               `json:"managedRuntimeNamespaces,omitempty"`
	ControllerPods           []state.PodHealthInfo  `json:"controllerPods,omitempty"`
	RecentEvents             []state.SliceEventInfo `json:"recentEvents,omitempty"`
}

// StickyMarker returns the HTML comment marker used by CI workflows to upsert PR comments.
func StickyMarker(previewID string) string {
	return fmt.Sprintf("<!-- apislice-status:%s -->", previewID)
}

// FormatStatusMarkdown renders StatusReport as GitHub-flavored Markdown suitable for PR comments
// and GITHUB_STEP_SUMMARY.
func FormatStatusMarkdown(rep StatusReport) string {
	rec := rep.Record
	if rec == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", StickyMarker(rec.PreviewID))
	fmt.Fprintf(&b, "### %s apislice `%s` — %s\n\n", phaseBadge(rec.Phase), rec.PreviewID, rec.Phase)

	updated := "n/a"
	if !rec.UpdatedAt.IsZero() {
		updated = rec.UpdatedAt.UTC().Format(time.RFC3339)
	}
	runtimeNS := "none"
	if len(rep.ManagedRuntimeNamespaces) > 0 {
		runtimeNS = fmt.Sprintf("`%s`", strings.Join(rep.ManagedRuntimeNamespaces, "`, `"))
	}
	podSummary := "none"
	if len(rep.ControllerPods) > 0 {
		parts := make([]string, 0, len(rep.ControllerPods))
		for _, p := range rep.ControllerPods {
			icon := "not-ready"
			if p.Ready {
				icon = "ready"
			}
			parts = append(parts, fmt.Sprintf("`%s` (%s/%s)", p.Name, p.Phase, icon))
		}
		podSummary = strings.Join(parts, ", ")
	}
	ttl := rec.TTL
	if ttl == "" {
		ttl = "(default)"
	}
	certExpiry := "n/a"
	if !rec.CertExpiresAt.IsZero() {
		certExpiry = rec.CertExpiresAt.UTC().Format(time.RFC3339)
	}
	tlsMode := "self-signed"
	if rec.CertIssuerRef != nil {
		tlsMode = fmt.Sprintf("cert-manager (%s)", rec.CertIssuerRef.String())
	}

	b.WriteString("| Field | Value |\n")
	b.WriteString("|---|---|\n")
	fmt.Fprintf(&b, "| Slice ID | `%s` |\n", rec.PreviewID)
	fmt.Fprintf(&b, "| Mode | `%s` |\n", rec.EffectiveMode())
	if rec.ModeReason != "" {
		fmt.Fprintf(&b, "| Mode Reason | %s |\n", rec.ModeReason)
	}
	fmt.Fprintf(&b, "| Phase | **`%s`** |\n", rec.Phase)
	fmt.Fprintf(&b, "| ApplySet ID | `%s` |\n", rec.ApplySetID)
	fmt.Fprintf(&b, "| API Group | `%s` (base: `%s`) |\n", rec.TargetGroup, rec.BaseGroup)
	fmt.Fprintf(&b, "| System Namespace | `%s` |\n", rec.SystemNamespace)
	fmt.Fprintf(&b, "| Tenant Namespaces | `%s` |\n", strings.Join(rec.TenantNamespaces, "`, `"))
	fmt.Fprintf(&b, "| Managed Runtime NS | %s |\n", runtimeNS)
	fmt.Fprintf(&b, "| Image | `%s` |\n", rec.Image)
	fmt.Fprintf(&b, "| Live CRs | `%d` |\n", rep.LiveCRCount)
	fmt.Fprintf(&b, "| Controller Pods | %s |\n", podSummary)
	fmt.Fprintf(&b, "| TTL | `%s` |\n", ttl)
	fmt.Fprintf(&b, "| TLS Mode | `%s` |\n", tlsMode)
	if rec.APIProxy != nil && rec.APIProxy.Enabled {
		fmt.Fprintf(&b, "| API Proxy | `enabled` (`%s`, port=%d, rewriteNS=%v) |\n", rec.APIProxy.Image, rec.APIProxy.Port, rec.APIProxy.RewriteNamespaces)
	} else {
		b.WriteString("| API Proxy | `disabled` |\n")
	}
	fmt.Fprintf(&b, "| Cert Expires At | `%s` |\n", certExpiry)
	fmt.Fprintf(&b, "| Updated At | `%s` |\n\n", updated)

	crds := rec.EffectiveCRDs()
	if len(crds) > 0 {
		b.WriteString("#### CRDs\n\n")
		b.WriteString("| Kind | Plural | Versions | Storage Version | Conversion | Live CRs |\n")
		b.WriteString("|---|---|---|---|---|---|\n")
		for _, c := range crds {
			conv := "no"
			if c.ConversionEnabled {
				conv = "webhook"
			}
			live := 0
			if rep.LiveCRCountsByCRD != nil {
				live = rep.LiveCRCountsByCRD[c.Plural]
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s | `%d` |\n",
				c.Kind, c.Plural, strings.Join(c.Versions, ", "), c.StorageVersion, conv, live)
		}
		b.WriteString("\n")
	}

	if rec.StallDiagnostics != nil {
		d := rec.StallDiagnostics
		b.WriteString("#### Teardown Stall Warning\n\n")
		fmt.Fprintf(&b, "> **Stalled at `%s`**: %s\n\n", d.StalledPhase, d.Reason)
		if len(d.ConversionProtectedCRDs) > 0 {
			fmt.Fprintf(&b, "- **Conversion backend preserved for CRD(s)**: `%s`\n", strings.Join(d.ConversionProtectedCRDs, "`, `"))
		}
		if len(d.RemainingManagedNamespaces) > 0 {
			fmt.Fprintf(&b, "- **Remaining runtime NS(s)**: `%s`\n", strings.Join(d.RemainingManagedNamespaces, "`, `"))
		}
		if len(d.RemainingCRs) > 0 {
			b.WriteString("\n| CRD | Namespace / Name | Finalizers | Status |\n")
			b.WriteString("|---|---|---|---|\n")
			for _, cr := range d.RemainingCRs {
				fmt.Fprintf(&b, "| `%s` | `%s/%s` | `%s` | %s %s |\n",
					cr.CRD, cr.Namespace, cr.Name, strings.Join(cr.Finalizers, ", "), cr.StatusPhase, cr.StatusMessage)
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("#### Verification Scope\n\n")
	b.WriteString("**Verified against shared staging:**\n")
	for _, s := range rec.VerificationScope.VerifiedAgainstStaging {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	b.WriteString("\n**Out of scope:**\n")
	for _, s := range rec.VerificationScope.OutOfScope {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	if len(rep.RecentEvents) > 0 {
		b.WriteString("\n#### Recent Events\n\n")
		b.WriteString("| Time | Type | Reason | Action | Message |\n")
		b.WriteString("|---|---|---|---|---|\n")
		for _, ev := range rep.RecentEvents {
			ts := "n/a"
			if !ev.Timestamp.IsZero() {
				ts = ev.Timestamp.UTC().Format(time.RFC3339)
			}
			action := ev.Action
			if action == "" {
				action = "-"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s |\n", ts, ev.Type, ev.Reason, action, strings.ReplaceAll(ev.Note, "\n", " "))
		}
	}
	return b.String()
}

// FormatGCMarkdown renders kube.GCReport as GitHub-flavored Markdown.
func FormatGCMarkdown(rep *kube.GCReport) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder
	mode := "execute"
	if rep.DryRun {
		mode = "dry-run"
	}
	fmt.Fprintf(&b, "### apislice GC Report (`%s`)\n\n", mode)
	fmt.Fprintf(&b, "- **Evaluated At**: `%s`\n", rep.EvaluatedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Default TTL**: `%s` (Stalled TTL: `%s`)\n", rep.DefaultTTL, rep.StalledTTL)
	fmt.Fprintf(&b, "- **Summary**: total=`%d`, candidates=`%d`, deleted=`%d`, delegated=`%d`, stalled=`%d`, failed=`%d`, skipped=`%d`\n\n",
		rep.Total, rep.Candidates, rep.DeletedCount, rep.DelegatedCount, rep.StalledCount, rep.FailedCount, rep.SkippedCount)

	if len(rep.Items) == 0 {
		b.WriteString("_No managed slices found._\n")
		return b.String()
	}

	b.WriteString("| Slice ID | Mode | Phase | Age | Effective TTL | Action | Reason |\n")
	b.WriteString("|---|---|---|---|---|---|---|\n")
	for _, it := range rep.Items {
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | `%s` | **`%s`** | %s |\n",
			it.PreviewID, it.Mode, it.Phase, it.Age, it.EffectiveTTL, it.Action, it.Reason)
	}
	return b.String()
}

// SliceSummaryItem represents one row in `apislice list`.
type SliceSummaryItem struct {
	PreviewID     string      `json:"previewID"`
	Mode          string      `json:"mode"`
	Phase         state.Phase `json:"phase"`
	Age           string      `json:"age"`
	TTL           string      `json:"ttl,omitempty"`
	CertExpiresAt string      `json:"certExpiresAt,omitempty"`
	CertIssuer    string      `json:"certIssuer,omitempty"`
	TargetGroup   string      `json:"targetGroup"`
	SystemNS      string      `json:"systemNamespace"`
}

// DiffPlan captures an offline dry-run plan rendered by `apislice diff`.
type DiffPlan struct {
	PreviewID        string               `json:"previewID"`
	Mode             config.SliceMode     `json:"mode"`
	ModeReason       string               `json:"modeReason,omitempty"`
	ChangedAPIFiles  []string             `json:"changedAPIFiles,omitempty"`
	BaseGroup        string               `json:"baseGroup"`
	TargetGroup      string               `json:"targetGroup"`
	ApplySetID       string               `json:"applySetID"`
	SystemNamespace  string               `json:"systemNamespace"`
	TenantNamespaces []string             `json:"tenantNamespaces"`
	Image            string               `json:"image"`
	TLSMode          string               `json:"tlsMode"`
	CertIssuer       string               `json:"certIssuer,omitempty"`
	CertTTL          string               `json:"certTTL,omitempty"`
	Substitutions        int                  `json:"substitutions"`
	ManifestCount        int                  `json:"manifestCount"`
	EnforcePSARestricted bool                 `json:"enforcePSARestricted,omitempty"`
	NetworkPolicy        bool                 `json:"networkPolicy,omitempty"`
	APIProxy             *config.APIProxyConfig `json:"apiProxy,omitempty"`
	CRDs                 []state.CRDRecord    `json:"crds,omitempty"`
	Members              []applyset.MemberRef `json:"members,omitempty"`
	GuardrailPassed      bool                 `json:"guardrailPassed"`
}

// FormatDiffMarkdown renders a DiffPlan as GitHub-flavored Markdown.
func FormatDiffMarkdown(plan DiffPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### apislice Diff Plan `%s`\n\n", plan.PreviewID)
	tlsDesc := plan.TLSMode
	if plan.CertIssuer != "" {
		tlsDesc = fmt.Sprintf("%s (%s)", plan.TLSMode, plan.CertIssuer)
	} else if plan.CertTTL != "" {
		tlsDesc = fmt.Sprintf("%s (ttl=%s)", plan.TLSMode, plan.CertTTL)
	}
	guardrail := "PASS"
	if !plan.GuardrailPassed {
		guardrail = "FAIL"
	}
	b.WriteString("| Field | Value |\n")
	b.WriteString("|---|---|\n")
	fmt.Fprintf(&b, "| Slice ID | `%s` |\n", plan.PreviewID)
	fmt.Fprintf(&b, "| Mode | `%s` |\n", plan.Mode)
	if plan.ModeReason != "" {
		fmt.Fprintf(&b, "| Mode Reason | %s |\n", plan.ModeReason)
	}
	fmt.Fprintf(&b, "| API Group | `%s` (base: `%s`) |\n", plan.TargetGroup, plan.BaseGroup)
	fmt.Fprintf(&b, "| ApplySet ID | `%s` |\n", plan.ApplySetID)
	fmt.Fprintf(&b, "| System Namespace | `%s` |\n", plan.SystemNamespace)
	fmt.Fprintf(&b, "| Tenant Namespaces | `%s` |\n", strings.Join(plan.TenantNamespaces, "`, `"))
	fmt.Fprintf(&b, "| Image | `%s` |\n", plan.Image)
	fmt.Fprintf(&b, "| TLS Mode | `%s` |\n", tlsDesc)
	fmt.Fprintf(&b, "| Rewrite Substitutions | `%d` |\n", plan.Substitutions)
	fmt.Fprintf(&b, "| Manifests | `%d` |\n", plan.ManifestCount)
	fmt.Fprintf(&b, "| PSA Restricted | `%v` |\n", plan.EnforcePSARestricted)
	fmt.Fprintf(&b, "| System NetworkPolicy | `%v` |\n", plan.NetworkPolicy)
	if plan.APIProxy != nil && plan.APIProxy.Enabled {
		fmt.Fprintf(&b, "| API Proxy | `enabled` (`%s`, port=%d, rewriteNS=%v) |\n", plan.APIProxy.Image, plan.APIProxy.Port, plan.APIProxy.RewriteNamespaces)
	} else {
		b.WriteString("| API Proxy | `disabled` |\n")
	}
	fmt.Fprintf(&b, "| Guardrails | **`%s`** |\n\n", guardrail)

	if len(plan.ChangedAPIFiles) > 0 {
		b.WriteString("#### Changed API / CRD Files\n\n")
		for _, f := range plan.ChangedAPIFiles {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
		b.WriteString("\n")
	}

	if len(plan.Members) > 0 {
		b.WriteString("#### ApplySet Members\n\n")
		b.WriteString("| Kind | Namespace | Name |\n")
		b.WriteString("|---|---|---|\n")
		for _, m := range plan.Members {
			ns := m.Namespace
			if ns == "" {
				ns = "(cluster)"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` |\n", m.Kind, ns, m.Name)
		}
	}
	return b.String()
}

// FormatListMarkdown renders active/stalled slices as a Markdown table.
func FormatListMarkdown(items []SliceSummaryItem) string {
	var b strings.Builder
	b.WriteString("### apislice Managed Slices\n\n")
	if len(items) == 0 {
		b.WriteString("_No managed slices found._\n")
		return b.String()
	}
	b.WriteString("| Slice ID | Mode | Phase | Age | TTL | Cert Expires / TLS | API Group | System NS |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, it := range items {
		ttl := it.TTL
		if ttl == "" {
			ttl = "(default)"
		}
		cert := it.CertExpiresAt
		if cert == "" {
			if it.CertIssuer != "" {
				cert = fmt.Sprintf("cert-manager (%s)", it.CertIssuer)
			} else {
				cert = "n/a"
			}
		} else if it.CertIssuer != "" {
			cert = fmt.Sprintf("%s (%s)", cert, it.CertIssuer)
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | **`%s`** | `%s` | `%s` | `%s` | `%s` | `%s` |\n",
			it.PreviewID, it.Mode, it.Phase, it.Age, ttl, cert, it.TargetGroup, it.SystemNS)
	}
	return b.String()
}

func phaseBadge(phase state.Phase) string {
	switch phase {
	case state.PhaseReady:
		return "[READY]"
	case state.PhaseDeleteStalled:
		return "[STALLED]"
	case state.PhaseFailed:
		return "[FAILED]"
	default:
		return fmt.Sprintf("[%s]", strings.ToUpper(string(phase)))
	}
}
