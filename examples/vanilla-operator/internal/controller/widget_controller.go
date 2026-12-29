package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	widgetsv1alpha1 "github.com/example/vanilla-operator/api/v1alpha1"
)

// WidgetReconciler reconciles a Widget object into a ConfigMap in the same namespace.
type WidgetReconciler struct {
	client.Client
	Scheme     *runtime.Scheme
	InstanceID string
}

// +kubebuilder:rbac:groups=widgets.example.io,resources=widgets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=widgets.example.io,resources=widgets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=widgets.example.io,resources=widgets/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete

// Reconcile ensures ConfigMap/widget-<name> mirrors the Widget spec and updates Widget status.
func (r *WidgetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var w widgetsv1alpha1.Widget
	if err := r.Get(ctx, req.NamespacedName, &w); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	cmName := "widget-" + w.Name
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: w.Namespace,
		},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		if err := controllerutil.SetControllerReference(&w, cm, r.Scheme); err != nil {
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data["message"] = w.Spec.Message
		cm.Data["replicas"] = fmt.Sprintf("%d", w.Spec.Replicas)
		cm.Data["reconciledBy"] = r.InstanceID
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	if w.Status.Phase != "Ready" ||
		w.Status.ObservedGeneration != w.Generation ||
		w.Status.ReconciledBy != r.InstanceID ||
		w.Status.ConfigMapName != cmName {
		w.Status.Phase = "Ready"
		w.Status.ObservedGeneration = w.Generation
		w.Status.ReconciledBy = r.InstanceID
		w.Status.ConfigMapName = cmName
		if err := r.Status().Update(ctx, &w); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers the WidgetReconciler with the manager.
func (r *WidgetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&widgetsv1alpha1.Widget{}).
		Owns(&corev1.ConfigMap{}).
		Complete(r)
}
