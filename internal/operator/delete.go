package operator

import (
	"context"
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	platformv1alpha1 "github.com/sh05/kube-apislice/api/v1alpha1"
	"github.com/sh05/kube-apislice/internal/config"
	"github.com/sh05/kube-apislice/internal/kube"
	"github.com/sh05/kube-apislice/internal/state"
)

func (r *PreviewSliceReconciler) reconcileDelete(ctx context.Context, ps *platformv1alpha1.PreviewSlice) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(ps, FinalizerName) {
		return ctrl.Result{}, nil
	}

	// Only run teardown if metadata.name matches spec.previewID to prevent cross-slice deletion.
	if ps.Name == ps.Spec.PreviewID {
		_, err := state.Load(ctx, r.KubeClients.Kube, ps.Spec.PreviewID)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		delOpts := kube.DeleteOptions{
			PreviewID: ps.Spec.PreviewID,
			Timeout:   r.deleteTimeout(),
		}
		shouldDelete := err == nil
		if apierrors.IsNotFound(err) && (ps.Status.ApplySetID != "" || ps.Status.SystemNamespace != "") && ps.Spec.BaseGroup != "" && len(ps.Spec.CRDs) > 0 {
			c0 := ps.Spec.CRDs[0]
			delOpts.FallbackBaseGroup = ps.Spec.BaseGroup
			delOpts.FallbackVersion = c0.StorageVersion
			delOpts.FallbackKind = c0.Kind
			delOpts.FallbackPlural = c0.Plural
			shouldDelete = true
		}
		if shouldDelete {
			_, delErr := kube.Delete(ctx, r.KubeClients, delOpts)
			if delErr != nil {
				var stallErr *kube.StallError
				if errors.As(delErr, &stallErr) {
					ps.Status.ObservedGeneration = ps.Generation
					ps.Status.Phase = PhaseDeleteStalled
					ps.Status.Message = stallErr.Diagnostics.Reason
					ps.Status.StallReason = stallErr.Diagnostics.Reason
					ps.Status.RemainingCRCount = len(stallErr.Diagnostics.RemainingCRs)
					ps.Status.ManagedRuntimeNamespaces = stallErr.Diagnostics.RemainingManagedNamespaces
					setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "DeleteStalled", stallErr.Diagnostics.Reason)
					if statusErr := r.Status().Update(ctx, ps); statusErr != nil {
						logger.Error(statusErr, "failed to update DeleteStalled status", "previewID", ps.Spec.PreviewID)
					}
					r.emitEvent(ps, corev1.EventTypeWarning, "DeleteStalled", "Teardown", stallErr.Diagnostics.Reason)
					recordReconcileResult("delete_stalled")
					recordSlicePhase(ps.Spec.PreviewID, ps.Spec.Mode, PhaseDeleteStalled)
					return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
				}
				ps.Status.ObservedGeneration = ps.Generation
				ps.Status.Phase = PhaseDeleting
				ps.Status.Message = delErr.Error()
				setCondition(&ps.Status.Conditions, ps.Generation, "Ready", metav1.ConditionFalse, "DeleteError", delErr.Error())
				if statusErr := r.Status().Update(ctx, ps); statusErr != nil {
					logger.Error(statusErr, "failed to update DeleteError status", "previewID", ps.Spec.PreviewID)
				}
				r.emitEvent(ps, corev1.EventTypeWarning, "DeleteError", "Teardown", delErr.Error())
				return ctrl.Result{}, delErr
			}
		}
	}

	// Remove the submitted BundleConfigMap ONLY when metadata.name == spec.previewID,
	// name carries the apislice-bundle- prefix, and ownership labels match this slice.
	if ps.Name == ps.Spec.PreviewID &&
		strings.HasPrefix(ps.Spec.BundleConfigMapName, "apislice-bundle-") {
		var cm corev1.ConfigMap
		if err := r.Get(ctx, types.NamespacedName{Namespace: config.PlatformNamespace, Name: ps.Spec.BundleConfigMapName}, &cm); err == nil {
			if cm.Labels[config.LabelPreviewID] == ps.Spec.PreviewID &&
				cm.Labels[config.LabelManagedBy] == config.LabelManagedByValue {
				if delErr := r.Delete(ctx, &cm); delErr != nil && !apierrors.IsNotFound(delErr) {
					logger.Error(delErr, "failed to delete BundleConfigMap", "configMap", cm.Name)
				}
			}
		}
	}

	controllerutil.RemoveFinalizer(ps, FinalizerName)
	if err := r.Update(ctx, ps); err != nil {
		return ctrl.Result{}, err
	}
	r.releaseAdmitted(ps.Name)
	r.emitEvent(ps, corev1.EventTypeNormal, "Deleted", "Teardown", "slice deleted cleanly")
	recordReconcileResult("deleted")
	clearSliceMetrics(ps.Spec.PreviewID, ps.Spec.Mode)
	r.refreshActiveSlicesMetric(ctx)
	return ctrl.Result{}, nil
}
