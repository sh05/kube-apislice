package controller

import (
	"context"
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	workloadsv1alpha1 "github.com/example/app-operator/api/v1alpha1"
)

// AppRouteFinalizerName returns the group-scoped finalizer string for AppRoute resources.
func AppRouteFinalizerName() string {
	return "approute." + workloadsv1alpha1.GroupVersion.Group + "/finalizer"
}

// RouteConfigMapName returns the ConfigMap name materialized for an AppRoute CR.
func RouteConfigMapName(crName string) string {
	return "route-" + crName
}

// AppRouteReconciler reconciles AppRoute objects by materializing a route ConfigMap in the same namespace.
type AppRouteReconciler struct {
	client.Client
	Scheme                 *runtime.Scheme
	HandlerID              string
	PreviewID              string
	ShardMode              bool
	ManagedNamespacePrefix string
}

func (r *AppRouteReconciler) ownerLabels(cr *workloadsv1alpha1.AppRoute) map[string]string {
	labels := map[string]string{
		"app.kubernetes.io/name":     cr.Name,
		LabelManagedBy:               "app-operator",
		"staging.example.io/handler": r.HandlerID,
		LabelOwnerCRNamespace:        cr.Namespace,
		LabelOwnerCRName:             cr.Name,
		LabelOwnerGroup:              workloadsv1alpha1.GroupVersion.Group,
	}
	if r.PreviewID != "" {
		labels[LabelPreviewID] = r.PreviewID
	}
	return labels
}

// +kubebuilder:rbac:groups=workloads.example.io,resources=approutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=workloads.example.io,resources=approutes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=workloads.example.io,resources=approutes/finalizers,verbs=update

func (r *AppRouteReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cr workloadsv1alpha1.AppRoute
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ShouldReconcileCR(r.PreviewID, r.ShardMode, r.ManagedNamespacePrefix, cr.Namespace, cr.Labels) {
		return ctrl.Result{}, nil
	}

	finalizer := AppRouteFinalizerName()
	cmName := RouteConfigMapName(cr.Name)

	if !cr.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&cr, finalizer) {
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      cmName,
					Namespace: cr.Namespace,
				},
			}
			if err := r.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("delete route ConfigMap %s: %w", cmName, err)
			}
			controllerutil.RemoveFinalizer(&cr, finalizer)
			if err := r.Update(ctx, &cr); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(&cr, finalizer) {
		controllerutil.AddFinalizer(&cr, finalizer)
		if err := r.Update(ctx, &cr); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
			return ctrl.Result{}, err
		}
	}

	weight := cr.Spec.Weight
	if weight == 0 {
		weight = 100
	}
	pathPrefix := cr.Spec.PathPrefix
	if pathPrefix == "" {
		pathPrefix = "/"
	}
	mode := ModeLabel(r.ShardMode)

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: cr.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = mergeLabels(cm.Labels, r.ownerLabels(&cr))
		cm.Data = map[string]string{
			"workloadName": cr.Spec.WorkloadName,
			"host":         cr.Spec.Host,
			"pathPrefix":   pathPrefix,
			"weight":       strconv.Itoa(int(weight)),
			"handler":      r.HandlerID,
			"apiGroup":     workloadsv1alpha1.GroupVersion.Group,
			"shardMode":    mode,
		}
		// Intentionally omit ControllerReference so finalizer cleanup is exercised.
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	cr.Status.ObservedGeneration = cr.Generation
	cr.Status.Phase = "Ready"
	cr.Status.Message = "route reconciled"
	cr.Status.HandledBy = r.HandlerID
	cr.Status.APIGroup = workloadsv1alpha1.GroupVersion.Group
	cr.Status.ConfigMapName = cmName
	cr.Status.ShardMode = mode
	if err := r.Status().Update(ctx, &cr); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the AppRoute controller with the Manager.
func (r *AppRouteReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&workloadsv1alpha1.AppRoute{}).
		Complete(r)
}
