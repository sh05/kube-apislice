package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/state"
)

var previewSliceGVR = schema.GroupVersionResource{
	Group:    platformv1alpha1.GroupVersion.Group,
	Version:  platformv1alpha1.GroupVersion.Version,
	Resource: "previewslices",
}

// ExtendOptions configures ExtendTTL.
type ExtendOptions struct {
	PreviewID string
	TTL       time.Duration
}

// ExtendResult captures the updated TTL persisted by ExtendTTL.
type ExtendResult struct {
	PreviewID           string    `json:"previewID"`
	PreviousTTL         string    `json:"previousTTL,omitempty"`
	TTL                 string    `json:"ttl"`
	UpdatedAt           time.Time `json:"updatedAt"`
	ExpiresAt           time.Time `json:"expiresAt"`
	UpdatedPreviewSlice bool      `json:"updatedPreviewSlice"`
}

// ExtendTTL patches PreviewSlice.spec.{ttl,extendedAt} (when present) and updates PreviewRecord.
// Low-privilege CI submitters blocked from PreviewRecord ConfigMaps by apislice-state-guard still succeed
// when the PreviewSlice CR patch succeeds (apislice-operator syncs PreviewRecord).
func ExtendTTL(ctx context.Context, clients *Clients, opts ExtendOptions) (*ExtendResult, error) {
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return nil, err
	}
	if opts.TTL <= 0 {
		return nil, fmt.Errorf("TTL must be > 0 (got %s)", opts.TTL)
	}

	now := time.Now().UTC()
	ttlStr := opts.TTL.String()
	updatedPS := false
	patchBytes, err := json.Marshal(map[string]any{
		"spec": map[string]any{
			"ttl":        ttlStr,
			"extendedAt": now.Format(time.RFC3339),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("marshal PreviewSlice TTL patch: %w", err)
	}
	if clients.Dynamic != nil {
		_, patchErr := clients.Dynamic.Resource(previewSliceGVR).Namespace(config.PlatformNamespace).Patch(
			ctx,
			opts.PreviewID,
			types.MergePatchType,
			patchBytes,
			metav1.PatchOptions{},
		)
		if patchErr == nil {
			updatedPS = true
		} else if !apierrors.IsNotFound(patchErr) && !meta.IsNoMatchError(patchErr) {
			return nil, fmt.Errorf("patch PreviewSlice %s/%s spec.ttl: %w", config.PlatformNamespace, opts.PreviewID, patchErr)
		}
	}

	var prevTTL string
	updatedAt := now
	rec, loadErr := state.Load(ctx, clients.Kube, opts.PreviewID)
	if loadErr == nil {
		prevTTL = rec.TTL
		rec.TTL = ttlStr
		if saveErr := state.Save(ctx, clients.Kube, rec); saveErr != nil {
			if !updatedPS || !apierrors.IsForbidden(saveErr) {
				return nil, fmt.Errorf("save extended PreviewRecord for %s: %w", opts.PreviewID, saveErr)
			}
		} else {
			updatedAt = rec.UpdatedAt
		}
	} else if !updatedPS || (!apierrors.IsForbidden(loadErr) && !apierrors.IsNotFound(loadErr)) {
		return nil, fmt.Errorf("load PreviewRecord for %s: %w", opts.PreviewID, loadErr)
	}

	return &ExtendResult{
		PreviewID:           opts.PreviewID,
		PreviousTTL:         prevTTL,
		TTL:                 ttlStr,
		UpdatedAt:           updatedAt,
		ExpiresAt:           updatedAt.Add(opts.TTL).UTC(),
		UpdatedPreviewSlice: updatedPS,
	}, nil
}

// LogsOptions configures StreamControllerLogs.
type LogsOptions struct {
	PreviewID string
	Container string
	TailLines int64
	Since     time.Duration
	Previous  bool
	Follow    bool
}

// StreamControllerLogs streams logs from a slice's controller pod(s) in its system namespace.
func StreamControllerLogs(ctx context.Context, clients *Clients, opts LogsOptions, out io.Writer) error {
	if err := config.ValidatePreviewID(opts.PreviewID); err != nil {
		return err
	}
	if opts.TailLines < 0 {
		return fmt.Errorf("tail lines must be >= 0 (got %d)", opts.TailLines)
	}
	if opts.Since < 0 {
		return fmt.Errorf("since duration must be >= 0 (got %s)", opts.Since)
	}

	rec, err := state.Load(ctx, clients.Kube, opts.PreviewID)
	if err != nil {
		return fmt.Errorf("load PreviewRecord for %s: %w", opts.PreviewID, err)
	}
	depLabel := rec.OwnedResources.Deployment
	if depLabel == "" {
		depLabel = config.OperatorDeploymentName
	}
	selector := "app.kubernetes.io/name=" + depLabel
	pods, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector,
	})
	if err != nil {
		return fmt.Errorf("list controller pods in %s (selector %s): %w", rec.SystemNamespace, selector, err)
	}
	if len(pods.Items) == 0 {
		return fmt.Errorf("no controller pods found in namespace %s matching selector %q", rec.SystemNamespace, selector)
	}

	items := append([]corev1.Pod(nil), pods.Items...)
	sort.Slice(items, func(i, j int) bool {
		return items[i].Name < items[j].Name
	})

	targets := items
	if opts.Follow && len(items) > 1 {
		selected := items[0]
		for _, p := range items {
			if p.Status.Phase == corev1.PodRunning && isPodReady(&p) {
				selected = p
				break
			}
		}
		targets = []corev1.Pod{selected}
	}

	containerName := opts.Container
	if containerName == "" {
		containerName = "manager"
	}
	logOpts := &corev1.PodLogOptions{
		Previous: opts.Previous,
		Follow:   opts.Follow,
	}
	if opts.TailLines > 0 {
		tail := opts.TailLines
		logOpts.TailLines = &tail
	}
	if opts.Since > 0 {
		secs := int64(opts.Since / time.Second)
		if opts.Since%time.Second != 0 {
			secs++
		}
		if secs < 1 {
			secs = 1
		}
		logOpts.SinceSeconds = &secs
	}

	for _, pod := range targets {
		containers := []string{containerName}
		if containerName == "all" {
			containers = nil
			for _, ic := range pod.Spec.InitContainers {
				if ic.RestartPolicy != nil && *ic.RestartPolicy == corev1.ContainerRestartPolicyAlways {
					containers = append(containers, ic.Name)
				}
			}
			for _, c := range pod.Spec.Containers {
				containers = append(containers, c.Name)
			}
		}
		for _, cn := range containers {
			if len(targets) > 1 || len(containers) > 1 {
				if _, err := fmt.Fprintf(out, "==> %s/%s (%s) <==\n", pod.Namespace, pod.Name, cn); err != nil {
					return err
				}
			}
			perContainerOpts := logOpts.DeepCopy()
			perContainerOpts.Container = cn
			stream, err := clients.Kube.CoreV1().Pods(rec.SystemNamespace).GetLogs(pod.Name, perContainerOpts).Stream(ctx)
			if err != nil {
				return fmt.Errorf("stream logs from %s/%s (%s): %w", rec.SystemNamespace, pod.Name, cn, err)
			}
			_, copyErr := io.Copy(out, stream)
			closeErr := stream.Close()
			if copyErr != nil {
				return fmt.Errorf("read logs from %s/%s (%s): %w", rec.SystemNamespace, pod.Name, cn, copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close log stream for %s/%s (%s): %w", rec.SystemNamespace, pod.Name, cn, closeErr)
			}
		}
	}
	return nil
}

func isPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// RecentSliceEvents lists events.k8s.io/v1 Events in apislice-system related to previewID,
// sorted newest-first and capped at limit (default 10 when limit <= 0).
func RecentSliceEvents(ctx context.Context, clients *Clients, previewID string, limit int) ([]state.SliceEventInfo, error) {
	if err := config.ValidatePreviewID(previewID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	evList, err := clients.Kube.EventsV1().Events(config.PlatformNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []state.SliceEventInfo
	for _, ev := range evList.Items {
		if ev.Regarding.Name != previewID {
			continue
		}
		ts := ev.EventTime.Time
		if ts.IsZero() {
			ts = ev.CreationTimestamp.Time
		}
		out = append(out, state.SliceEventInfo{
			Timestamp: ts.UTC(),
			Type:      ev.Type,
			Reason:    ev.Reason,
			Action:    ev.Action,
			Note:      ev.Note,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Timestamp.Equal(out[j].Timestamp) {
			return out[i].Timestamp.After(out[j].Timestamp)
		}
		if out[i].Reason != out[j].Reason {
			return out[i].Reason < out[j].Reason
		}
		return out[i].Note < out[j].Note
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
