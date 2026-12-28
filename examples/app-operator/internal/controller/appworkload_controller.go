package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	workloadsv1alpha1 "github.com/example/app-operator/api/v1alpha1"
)

const (
	// HoldFinalizerAnnotation simulates a stuck finalizer / external resource cleanup stall when set to "true".
	HoldFinalizerAnnotation = "appworkload.preview/hold-finalizer"

	// WorkloadQuotaName is the ResourceQuota created inside every managed runtime namespace.
	WorkloadQuotaName = "workload-quota"

	// LabelOwnerCRNamespace links label-owned runtime namespaces and workloads back to the CR namespace.
	LabelOwnerCRNamespace = "apislice.sh05.dev/owner-cr-namespace"
	// LabelOwnerCRName links label-owned runtime namespaces and workloads back to the CR name.
	LabelOwnerCRName = "apislice.sh05.dev/owner-cr-name"
	// LabelOwnerGroup records the CR API group so main and previews never claim each other's resources.
	LabelOwnerGroup = "apislice.sh05.dev/owner-group"
	// LabelPreviewID scopes preview-owned resources and runtime namespaces.
	LabelPreviewID = "apislice.sh05.dev/preview-id"
	// LabelCreatedBy distinguishes controller-created runtime namespaces from platform-created namespaces.
	LabelCreatedBy = "apislice.sh05.dev/created-by"
	// LabelWorkloadNamespace opts created runtime namespaces into shared staging policies and controllers.
	LabelWorkloadNamespace = "staging.example.io/workload-namespace"
	// LabelManagedBy identifies app-operator managed resources.
	LabelManagedBy = "staging.example.io/managed-by"
)

// FinalizerName returns the group-scoped finalizer string so main and previews never collide.
func FinalizerName() string {
	return "appworkload." + workloadsv1alpha1.GroupVersion.Group + "/finalizer"
}

// ExternalConfigMapName returns the name of the simulated external resource ConfigMap.
func ExternalConfigMapName(crName string) string {
	return "ext-" + crName
}

// AppWorkloadReconciler reconciles an AppWorkload object by provisioning a dedicated runtime
// Namespace (with ResourceQuota, Deployment, and Service) per CR.
type AppWorkloadReconciler struct {
	client.Client
	Scheme                 *runtime.Scheme
	HandlerID              string
	PreviewID              string
	ShardMode              bool
	ManagedNamespacePrefix string
}

// TargetRuntimeNamespace computes the concrete runtime Namespace name for cr.
func (r *AppWorkloadReconciler) TargetRuntimeNamespace(cr *workloadsv1alpha1.AppWorkload) string {
	var base string
	if cr.Spec.RuntimeNamespace != "" {
		base = cr.Spec.RuntimeNamespace
	} else {
		ns := strings.TrimPrefix(cr.Namespace, r.ManagedNamespacePrefix)
		base = "rt-" + ns + "-" + cr.Name
	}
	return r.ManagedNamespacePrefix + base
}

func (r *AppWorkloadReconciler) ownerLabels(cr *workloadsv1alpha1.AppWorkload) map[string]string {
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

// +kubebuilder:rbac:groups=workloads.example.io,resources=appworkloads,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=workloads.example.io,resources=appworkloads/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=workloads.example.io,resources=appworkloads/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services;configmaps;resourcequotas,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *AppWorkloadReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var cr workloadsv1alpha1.AppWorkload
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ShouldReconcileCR(r.PreviewID, r.ShardMode, r.ManagedNamespacePrefix, cr.Namespace, cr.Labels) {
		return ctrl.Result{}, nil
	}

	runtimeNS := r.TargetRuntimeNamespace(&cr)
	finalizer := FinalizerName()

	if !cr.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&cr, finalizer) {
			if cr.Annotations[HoldFinalizerAnnotation] == "true" {
				logger.Info("holding finalizer for deletion stall test", "cr", req.NamespacedName, "runtimeNamespace", runtimeNS)
				cr.Status.ObservedGeneration = cr.Generation
				cr.Status.Phase = "Terminating"
				cr.Status.Message = fmt.Sprintf("cleanup blocked by annotation %s=true", HoldFinalizerAnnotation)
				cr.Status.HandledBy = r.HandlerID
				cr.Status.APIGroup = workloadsv1alpha1.GroupVersion.Group
				cr.Status.RuntimeNamespace = runtimeNS
				if err := r.Status().Update(ctx, &cr); err != nil {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
			}

			extCM := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      ExternalConfigMapName(cr.Name),
					Namespace: cr.Namespace,
				},
			}
			if err := r.Delete(ctx, extCM); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("delete external resource %s: %w", extCM.Name, err)
			}

			var ns corev1.Namespace
			err := r.Get(ctx, types.NamespacedName{Name: runtimeNS}, &ns)
			if err == nil {
				if ns.DeletionTimestamp.IsZero() {
					if delErr := r.Delete(ctx, &ns); delErr != nil && !apierrors.IsNotFound(delErr) {
						return ctrl.Result{}, fmt.Errorf("delete managed namespace %s: %w", runtimeNS, delErr)
					}
				}
				cr.Status.ObservedGeneration = cr.Generation
				cr.Status.Phase = "Terminating"
				cr.Status.Message = fmt.Sprintf("waiting for managed namespace %s deletion", runtimeNS)
				cr.Status.HandledBy = r.HandlerID
				cr.Status.APIGroup = workloadsv1alpha1.GroupVersion.Group
				cr.Status.RuntimeNamespace = runtimeNS
				if statusErr := r.Status().Update(ctx, &cr); statusErr != nil {
					return ctrl.Result{}, statusErr
				}
				return ctrl.Result{RequeueAfter: 1 * time.Second}, nil
			}
			if !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("get managed namespace %s: %w", runtimeNS, err)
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

	if err := r.reconcileExternalConfigMap(ctx, &cr); err != nil {
		return ctrl.Result{}, err
	}

	terminating, err := r.reconcileRuntimeNamespace(ctx, &cr, runtimeNS)
	if err != nil {
		return ctrl.Result{}, err
	}
	if terminating {
		return ctrl.Result{RequeueAfter: 1 * time.Second}, nil
	}

	if err := r.reconcileResourceQuota(ctx, &cr, runtimeNS); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.reconcileDeployment(ctx, &cr, runtimeNS); err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			logger.Info("deployment rejected by admission policy", "cr", req.NamespacedName, "runtimeNamespace", runtimeNS, "error", err.Error())
			cr.Status.ObservedGeneration = cr.Generation
			cr.Status.Phase = "PolicyBlocked"
			cr.Status.Message = err.Error()
			cr.Status.HandledBy = r.HandlerID
			cr.Status.APIGroup = workloadsv1alpha1.GroupVersion.Group
			cr.Status.RuntimeNamespace = runtimeNS
			cr.Status.QuotaName = WorkloadQuotaName
			if statusErr := r.Status().Update(ctx, &cr); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if err := r.reconcileService(ctx, &cr, runtimeNS); err != nil {
		return ctrl.Result{}, err
	}

	cr.Status.ObservedGeneration = cr.Generation
	cr.Status.Phase = "Ready"
	cr.Status.Message = "reconciled"
	cr.Status.HandledBy = r.HandlerID
	cr.Status.APIGroup = workloadsv1alpha1.GroupVersion.Group
	cr.Status.RuntimeNamespace = runtimeNS
	cr.Status.DeploymentName = cr.Name
	cr.Status.ServiceName = cr.Name
	cr.Status.QuotaName = WorkloadQuotaName
	if err := r.Status().Update(ctx, &cr); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *AppWorkloadReconciler) reconcileExternalConfigMap(ctx context.Context, cr *workloadsv1alpha1.AppWorkload) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ExternalConfigMapName(cr.Name),
			Namespace: cr.Namespace,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = mergeLabels(cm.Labels, r.ownerLabels(cr))
		cm.Data = map[string]string{
			"owner":       cr.Name,
			"ownerNS":     cr.Namespace,
			"apiGroup":    workloadsv1alpha1.GroupVersion.Group,
			"handler":     r.HandlerID,
			"externalRef": cr.Spec.ExternalRef,
		}
		// Intentionally do NOT set ControllerReference so finalizer cleanup is strictly exercised.
		return nil
	})
	return err
}

func (r *AppWorkloadReconciler) reconcileRuntimeNamespace(ctx context.Context, cr *workloadsv1alpha1.AppWorkload, runtimeNS string) (bool, error) {
	createdBy := "main-controller"
	if r.PreviewID != "" {
		createdBy = "preview-controller"
	}
	desiredLabels := r.ownerLabels(cr)
	desiredLabels[LabelWorkloadNamespace] = "true"
	desiredLabels[LabelCreatedBy] = createdBy

	var existing corev1.Namespace
	err := r.Get(ctx, types.NamespacedName{Name: runtimeNS}, &existing)
	if err == nil {
		if !existing.DeletionTimestamp.IsZero() {
			return true, nil
		}
		needsUpdate := false
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		for k, v := range desiredLabels {
			if existing.Labels[k] != v {
				existing.Labels[k] = v
				needsUpdate = true
			}
		}
		if needsUpdate {
			if err := r.Update(ctx, &existing); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, err
	}

	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   runtimeNS,
			Labels: desiredLabels,
		},
	}
	// Do NOT set ControllerReference: cross-scope/cross-namespace OwnerReferences are invalid in Kubernetes.
	if err := r.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return false, err
	}
	return false, nil
}

func (r *AppWorkloadReconciler) reconcileResourceQuota(ctx context.Context, cr *workloadsv1alpha1.AppWorkload, runtimeNS string) error {
	rq := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{
			Name:      WorkloadQuotaName,
			Namespace: runtimeNS,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, rq, func() error {
		rq.Labels = mergeLabels(rq.Labels, r.ownerLabels(cr))
		rq.Spec.Hard = corev1.ResourceList{
			corev1.ResourcePods: resource.MustParse("10"),
		}
		return nil
	})
	return err
}

func (r *AppWorkloadReconciler) reconcileDeployment(ctx context.Context, cr *workloadsv1alpha1.AppWorkload, runtimeNS string) error {
	replicas := int32(1)
	if cr.Spec.Replicas != nil {
		replicas = *cr.Spec.Replicas
	}
	port := cr.Spec.Port
	if port == 0 {
		port = 8080
	}
	runAsNonRoot := true
	runAsUser := int64(65532)
	allowPrivilegeEscalation := false
	readOnlyRootFS := true

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cr.Name,
			Namespace: runtimeNS,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
		labels := r.ownerLabels(cr)
		dep.Labels = mergeLabels(dep.Labels, labels)
		dep.Spec.Replicas = &replicas
		dep.Spec.Selector = &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app.kubernetes.io/name": cr.Name,
			},
		}
		dep.Spec.Template.Labels = labels
		dep.Spec.Template.Spec.SecurityContext = &corev1.PodSecurityContext{
			RunAsNonRoot: &runAsNonRoot,
			RunAsUser:    &runAsUser,
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		}
		dep.Spec.Template.Spec.Containers = []corev1.Container{
			{
				Name:            "app",
				Image:           cr.Spec.Image,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Env: []corev1.EnvVar{
					{Name: "PORT", Value: strconv.Itoa(int(port))},
				},
				Ports: []corev1.ContainerPort{
					{Name: "http", ContainerPort: port},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot:             &runAsNonRoot,
					RunAsUser:                &runAsUser,
					AllowPrivilegeEscalation: &allowPrivilegeEscalation,
					ReadOnlyRootFilesystem:   &readOnlyRootFS,
				},
			},
		}
		// No cross-namespace OwnerReference; finalizer deletes runtimeNS.
		return nil
	})
	return err
}

func (r *AppWorkloadReconciler) reconcileService(ctx context.Context, cr *workloadsv1alpha1.AppWorkload, runtimeNS string) error {
	port := cr.Spec.Port
	if port == 0 {
		port = 8080
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cr.Name,
			Namespace: runtimeNS,
		},
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		labels := r.ownerLabels(cr)
		labels["staging.example.io/expose"] = "true"
		svc.Labels = mergeLabels(svc.Labels, labels)
		svc.Spec.Selector = map[string]string{
			"app.kubernetes.io/name": cr.Name,
		}
		svc.Spec.Ports = []corev1.ServicePort{
			{
				Name:       "http",
				Port:       port,
				TargetPort: intstr.FromInt32(port),
				Protocol:   corev1.ProtocolTCP,
			},
		}
		// No cross-namespace OwnerReference; finalizer deletes runtimeNS.
		return nil
	})
	return err
}

func mergeLabels(existing, desired map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range desired {
		out[k] = v
	}
	return out
}

func (r *AppWorkloadReconciler) mapOwnerLabels(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	if labels == nil {
		return nil
	}
	if labels[LabelOwnerGroup] != workloadsv1alpha1.GroupVersion.Group {
		return nil
	}
	if r.PreviewID == "" {
		if labels[LabelPreviewID] != "" {
			return nil
		}
	} else if r.ShardMode && labels[LabelPreviewID] != r.PreviewID {
		return nil
	}
	ns := labels[LabelOwnerCRNamespace]
	name := labels[LabelOwnerCRName]
	if ns == "" || name == "" {
		return nil
	}
	if r.PreviewID == "" && strings.HasPrefix(ns, "as-") {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}

// SetupWithManager sets up the controller with the Manager using label-based watches across namespaces.
func (r *AppWorkloadReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mapper := handler.EnqueueRequestsFromMapFunc(r.mapOwnerLabels)
	return ctrl.NewControllerManagedBy(mgr).
		For(&workloadsv1alpha1.AppWorkload{}).
		Watches(&corev1.Namespace{}, mapper).
		Watches(&appsv1.Deployment{}, mapper).
		Watches(&corev1.Service{}, mapper).
		Watches(&corev1.ResourceQuota{}, mapper).
		Complete(r)
}
