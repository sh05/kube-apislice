package operator

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	knownSlicePhases = []string{
		PhasePending,
		PhaseApplying,
		PhaseReady,
		PhaseDeleting,
		PhaseDeleteStalled,
		PhaseFailed,
	}

	reconcileTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "apislice_operator_reconcile_total",
			Help: "Total number of PreviewSlice reconciliations partitioned by outcome.",
		},
		[]string{"result"},
	)

	guardrailRejectionsTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "apislice_operator_guardrail_rejections_total",
			Help: "Total number of PreviewSlice submissions rejected by in-cluster guardrail validation.",
		},
	)

	slicePhaseGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "apislice_operator_slice_phase",
			Help: "Current lifecycle phase of a managed PreviewSlice (1 for active phase, 0 otherwise).",
		},
		[]string{"preview_id", "mode", "phase"},
	)

	certExpirySeconds = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "apislice_operator_cert_expiry_timestamp_seconds",
			Help: "Unix timestamp when the slice webhook TLS leaf certificate expires.",
		},
		[]string{"preview_id"},
	)

	activeSlicesGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "apislice_operator_active_slices",
			Help: "Number of active PreviewSlices occupying cluster capacity (Applying, Ready, Deleting, or DeleteStalled).",
		},
	)

	quotaRejectionsTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "apislice_operator_quota_rejections_total",
			Help: "Total number of PreviewSlice admission deferrals triggered by --max-active-slices.",
		},
	)
)

func init() {
	metrics.Registry.MustRegister(
		reconcileTotal,
		guardrailRejectionsTotal,
		slicePhaseGauge,
		certExpirySeconds,
		activeSlicesGauge,
		quotaRejectionsTotal,
	)
}

func recordReconcileResult(result string) {
	reconcileTotal.WithLabelValues(result).Inc()
}

func recordGuardrailRejection() {
	guardrailRejectionsTotal.Inc()
}

func recordSlicePhase(previewID, mode, activePhase string) {
	if previewID == "" {
		return
	}
	if mode == "" {
		mode = "group"
	}
	for _, p := range knownSlicePhases {
		val := float64(0)
		if p == activePhase {
			val = 1
		}
		slicePhaseGauge.WithLabelValues(previewID, mode, p).Set(val)
	}
}

func recordCertExpiry(previewID string, notAfter time.Time) {
	if previewID == "" || notAfter.IsZero() {
		return
	}
	certExpirySeconds.WithLabelValues(previewID).Set(float64(notAfter.UTC().Unix()))
}

func clearSliceMetrics(previewID, mode string) {
	if previewID == "" {
		return
	}
	if mode == "" {
		mode = "group"
	}
	for _, p := range knownSlicePhases {
		slicePhaseGauge.DeleteLabelValues(previewID, mode, p)
	}
	certExpirySeconds.DeleteLabelValues(previewID)
}

func recordActiveSlices(n int) {
	activeSlicesGauge.Set(float64(n))
}

func recordQuotaRejection() {
	quotaRejectionsTotal.Inc()
}
