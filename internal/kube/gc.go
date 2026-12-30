package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

// GCOptions configures stale and DeleteStalled slice garbage collection.
type GCOptions struct {
	TTL                  time.Duration
	StalledTTL           time.Duration
	IncludeDeleteStalled bool
	DryRun               bool
	DeleteTimeout        time.Duration
	MetricsFile          string
	WebhookURL           string
	Now                  time.Time
}

// GCAction describes the outcome for a single slice evaluated by RunGC.
type GCAction string

const (
	GCActionSkipped       GCAction = "skipped"
	GCActionWouldDelete   GCAction = "would-delete"
	GCActionDeleted       GCAction = "deleted"
	GCActionDelegated     GCAction = "delegated"
	GCActionDeleteStalled GCAction = "delete-stalled"
	GCActionFailed        GCAction = "failed"
)

// GCItem captures the evaluation and action taken for one slice.
type GCItem struct {
	PreviewID    string                  `json:"previewID"`
	Mode         config.SliceMode        `json:"mode"`
	Phase        state.Phase             `json:"phase"`
	TargetGroup  string                  `json:"targetGroup"`
	UpdatedAt    time.Time               `json:"updatedAt"`
	Age          string                  `json:"age"`
	EffectiveTTL string                  `json:"effectiveTTL"`
	Action       GCAction                `json:"action"`
	Reason       string                  `json:"reason"`
	Error        string                  `json:"error,omitempty"`
	Diagnostics  *state.StallDiagnostics `json:"diagnostics,omitempty"`
}

// GCReport summarizes a full GC pass across all PreviewRecords in apislice-system.
type GCReport struct {
	EvaluatedAt  time.Time `json:"evaluatedAt"`
	DefaultTTL   string    `json:"defaultTTL"`
	StalledTTL   string    `json:"stalledTTL"`
	DryRun       bool      `json:"dryRun"`
	Total          int       `json:"total"`
	Candidates     int       `json:"candidates"`
	DeletedCount   int       `json:"deletedCount"`
	DelegatedCount int       `json:"delegatedCount"`
	StalledCount   int       `json:"stalledCount"`
	FailedCount    int       `json:"failedCount"`
	SkippedCount   int       `json:"skippedCount"`
	Items          []GCItem  `json:"items"`
}

// RunGC lists all PreviewRecords in apislice-system, identifies expired or DeleteStalled slices,
// and executes ordered teardown independently for each candidate so one failure never blocks others.
func RunGC(ctx context.Context, clients *Clients, opts GCOptions) (*GCReport, error) {
	if opts.TTL <= 0 {
		return nil, fmt.Errorf("GC TTL must be > 0 (got %s)", opts.TTL)
	}
	if opts.DeleteTimeout <= 0 {
		opts.DeleteTimeout = 90 * time.Second
	}
	now := opts.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	records, err := state.List(ctx, clients.Kube)
	if err != nil {
		return nil, fmt.Errorf("list PreviewRecords: %w", err)
	}

	report := &GCReport{
		EvaluatedAt: now,
		DefaultTTL:  opts.TTL.String(),
		StalledTTL:  opts.StalledTTL.String(),
		DryRun:      opts.DryRun,
		Total:       len(records),
	}

	for _, rec := range records {
		refTime := rec.UpdatedAt
		if refTime.IsZero() {
			refTime = rec.CreatedAt
		}
		age := now.Sub(refTime)
		if age < 0 {
			age = 0
		}

		effectiveTTL := opts.TTL
		if rec.TTL != "" {
			if parsed, parseErr := time.ParseDuration(rec.TTL); parseErr == nil && parsed > 0 {
				effectiveTTL = parsed
			}
		}

		item := GCItem{
			PreviewID:    rec.PreviewID,
			Mode:         rec.EffectiveMode(),
			Phase:        rec.Phase,
			TargetGroup:  rec.TargetGroup,
			UpdatedAt:    refTime,
			Age:          age.Truncate(time.Second).String(),
			EffectiveTTL: effectiveTTL.String(),
		}

		shouldDelete := false
		switch {
		case rec.Phase == state.PhaseDeleteStalled && opts.IncludeDeleteStalled && (opts.StalledTTL <= 0 || age >= opts.StalledTTL):
			shouldDelete = true
			item.Reason = fmt.Sprintf("retrying DeleteStalled slice (age=%s stalledTTL=%s)", item.Age, opts.StalledTTL)
		case age >= effectiveTTL:
			shouldDelete = true
			item.Reason = fmt.Sprintf("expired TTL (age=%s >= ttl=%s)", item.Age, effectiveTTL)
		default:
			item.Action = GCActionSkipped
			item.Reason = fmt.Sprintf("active (phase=%s age=%s < ttl=%s)", rec.Phase, item.Age, effectiveTTL)
			report.SkippedCount++
		}

		if shouldDelete {
			report.Candidates++
			var (
				hasPreviewSlice bool
				psTerminating   bool
				psCheckErr      error
			)
			if clients.Dynamic != nil {
				psObj, psErr := clients.Dynamic.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Get(ctx, rec.PreviewID, metav1.GetOptions{})
				if psErr == nil {
					hasPreviewSlice = true
					psTerminating = psObj.GetDeletionTimestamp() != nil
				} else if !apierrors.IsNotFound(psErr) && !meta.IsNoMatchError(psErr) {
					psCheckErr = psErr
				}
			}

			switch {
			case psCheckErr != nil:
				item.Action = GCActionFailed
				item.Error = fmt.Sprintf("check PreviewSlice %s/%s: %v", config.PlatformNamespace, rec.PreviewID, psCheckErr)
				report.FailedCount++
			case opts.DryRun:
				item.Action = GCActionWouldDelete
				if hasPreviewSlice {
					item.Reason += " (via PreviewSlice CR deletion)"
				}
			case hasPreviewSlice && psTerminating:
				if rec.Phase == state.PhaseDeleteStalled {
					item.Action = GCActionDeleteStalled
					item.Reason = "PreviewSlice already terminating; operator is retrying teardown"
					item.Diagnostics = rec.StallDiagnostics
					report.StalledCount++
				} else {
					item.Action = GCActionDelegated
					item.Reason += " (PreviewSlice already terminating)"
					report.DelegatedCount++
				}
			case hasPreviewSlice:
				delErr := clients.Dynamic.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Delete(ctx, rec.PreviewID, metav1.DeleteOptions{})
				if delErr == nil || apierrors.IsNotFound(delErr) {
					item.Action = GCActionDelegated
					item.Reason += " (delegated deletion to PreviewSlice operator)"
					report.DelegatedCount++
				} else {
					item.Action = GCActionFailed
					item.Error = delErr.Error()
					report.FailedCount++
				}
			default:
				_, delErr := Delete(ctx, clients, DeleteOptions{
					PreviewID: rec.PreviewID,
					Timeout:   opts.DeleteTimeout,
				})
				if delErr == nil {
					item.Action = GCActionDeleted
					report.DeletedCount++
				} else {
					var stallErr *StallError
					if errors.As(delErr, &stallErr) {
						item.Action = GCActionDeleteStalled
						item.Error = stallErr.Error()
						item.Diagnostics = stallErr.Diagnostics
						report.StalledCount++
					} else {
						item.Action = GCActionFailed
						item.Error = delErr.Error()
						report.FailedCount++
					}
				}
			}
		}

		report.Items = append(report.Items, item)
	}

	// Also reclaim expired Failed/Pending PreviewSlice CRs that never produced a PreviewRecord ConfigMap.
	if clients.Dynamic != nil {
		seenIDs := make(map[string]bool, len(records))
		for _, rec := range records {
			seenIDs[rec.PreviewID] = true
		}
		if psList, listErr := clients.Dynamic.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).List(ctx, metav1.ListOptions{}); listErr == nil {
			for _, psObj := range psList.Items {
				name := psObj.GetName()
				if seenIDs[name] || psObj.GetDeletionTimestamp() != nil {
					continue
				}
				phase, _, _ := unstructured.NestedString(psObj.Object, "status", "phase")
				if phase != "Failed" && phase != "Pending" {
					continue
				}
				refTime := psObj.GetCreationTimestamp().UTC()
				if extStr, ok, _ := unstructured.NestedString(psObj.Object, "spec", "extendedAt"); ok && extStr != "" {
					if extTime, perr := time.Parse(time.RFC3339, extStr); perr == nil && extTime.After(refTime) {
						refTime = extTime.UTC()
					}
				}
				age := now.Sub(refTime)
				if age < 0 {
					age = 0
				}
				effectiveTTL := opts.TTL
				if ttlStr, _, _ := unstructured.NestedString(psObj.Object, "spec", "ttl"); ttlStr != "" {
					if parsed, perr := time.ParseDuration(ttlStr); perr == nil && parsed > 0 {
						effectiveTTL = parsed
					}
				}
				modeStr, _, _ := unstructured.NestedString(psObj.Object, "spec", "mode")
				report.Total++
				item := GCItem{
					PreviewID:    name,
					Mode:         config.SliceMode(modeStr),
					Phase:        state.Phase(phase),
					UpdatedAt:    refTime,
					Age:          age.Truncate(time.Second).String(),
					EffectiveTTL: effectiveTTL.String(),
				}
				if age < effectiveTTL {
					item.Action = GCActionSkipped
					item.Reason = fmt.Sprintf("active orphan PreviewSlice (phase=%s age=%s < ttl=%s)", phase, item.Age, effectiveTTL)
					report.SkippedCount++
				} else {
					report.Candidates++
					item.Reason = fmt.Sprintf("expired orphan PreviewSlice (phase=%s age=%s >= ttl=%s)", phase, item.Age, effectiveTTL)
					if opts.DryRun {
						item.Action = GCActionWouldDelete
					} else if delErr := clients.Dynamic.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Delete(ctx, name, metav1.DeleteOptions{}); delErr == nil || apierrors.IsNotFound(delErr) {
						item.Action = GCActionDelegated
						item.Reason += " (deleted orphan PreviewSlice CR)"
						report.DelegatedCount++
					} else {
						item.Action = GCActionFailed
						item.Error = delErr.Error()
						report.FailedCount++
					}
				}
				report.Items = append(report.Items, item)
			}
		}
	}

	if opts.MetricsFile != "" {
		if err := WriteMetricsFile(opts.MetricsFile, report); err != nil {
			return report, fmt.Errorf("write GC metrics file %s: %w", opts.MetricsFile, err)
		}
	}
	if opts.WebhookURL != "" && (report.StalledCount > 0 || report.FailedCount > 0) {
		if err := NotifyGCAlert(ctx, opts.WebhookURL, report); err != nil {
			return report, fmt.Errorf("send GC alert webhook: %w", err)
		}
	}
	return report, nil
}

// FormatGCPrometheusMetrics formats GCReport in Prometheus text exposition format.
func FormatGCPrometheusMetrics(rep *GCReport) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# HELP apislice_gc_slices_total Total managed slices evaluated.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_slices_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_slices_total %d\n", rep.Total)
	fmt.Fprintf(&b, "# HELP apislice_gc_candidates_total Slices selected for GC teardown.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_candidates_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_candidates_total %d\n", rep.Candidates)
	fmt.Fprintf(&b, "# HELP apislice_gc_deleted_total Slices reclaimed in this GC run.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_deleted_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_deleted_total %d\n", rep.DeletedCount)
	fmt.Fprintf(&b, "# HELP apislice_gc_delegated_total Slices whose deletion was delegated to PreviewSlice operator.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_delegated_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_delegated_total %d\n", rep.DelegatedCount)
	fmt.Fprintf(&b, "# HELP apislice_gc_stalled_total Slices that remained DeleteStalled.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_stalled_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_stalled_total %d\n", rep.StalledCount)
	fmt.Fprintf(&b, "# HELP apislice_gc_failed_total Slices whose teardown returned an unexpected error.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_failed_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_failed_total %d\n", rep.FailedCount)
	fmt.Fprintf(&b, "# HELP apislice_gc_skipped_total Active slices skipped in this GC run.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_skipped_total gauge\n")
	fmt.Fprintf(&b, "apislice_gc_skipped_total %d\n", rep.SkippedCount)
	fmt.Fprintf(&b, "# HELP apislice_gc_last_run_timestamp_seconds Unix timestamp of last GC evaluation.\n")
	fmt.Fprintf(&b, "# TYPE apislice_gc_last_run_timestamp_seconds gauge\n")
	fmt.Fprintf(&b, "apislice_gc_last_run_timestamp_seconds %d\n", rep.EvaluatedAt.Unix())
	return b.String()
}

// WriteMetricsFile writes Prometheus exposition text atomically to path.
func WriteMetricsFile(path string, rep *GCReport) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".apislice-gc-metrics-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(FormatGCPrometheusMetrics(rep)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// NotifyGCAlert sends a JSON alert payload to webhookURL when GC observes stalled or failed slices.
func NotifyGCAlert(ctx context.Context, webhookURL string, rep *GCReport) error {
	parsed, err := url.Parse(webhookURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("invalid alert webhook URL %q (must be http or https with host)", webhookURL)
	}
	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("alert webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
