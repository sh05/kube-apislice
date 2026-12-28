package webhook

import (
	"context"
	"fmt"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	workloadsv1alpha1 "github.com/example/app-operator/api/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-workloads-example-io-v1alpha1-approute,mutating=false,failurePolicy=fail,sideEffects=None,groups=workloads.example.io,resources=approutes,verbs=create;update,versions=v1alpha1,name=vapproute.workloads.example.io,admissionReviewVersions=v1

// AppRouteValidator validates AppRoute create and update requests.
type AppRouteValidator struct {
	HandlerID string
}

var _ admission.Validator[*workloadsv1alpha1.AppRoute] = (*AppRouteValidator)(nil)

func (v *AppRouteValidator) validate(obj *workloadsv1alpha1.AppRoute) (admission.Warnings, error) {
	if strings.TrimSpace(obj.Spec.Host) == "" {
		return nil, fmt.Errorf("[handler=%s group=%s] spec.host must not be empty", v.HandlerID, workloadsv1alpha1.GroupVersion.Group)
	}
	if strings.HasSuffix(obj.Spec.Host, ".internal") {
		return nil, fmt.Errorf("[handler=%s group=%s] .internal hosts are forbidden", v.HandlerID, workloadsv1alpha1.GroupVersion.Group)
	}
	if obj.Spec.PathPrefix != "" && !strings.HasPrefix(obj.Spec.PathPrefix, "/") {
		return nil, fmt.Errorf("[handler=%s group=%s] spec.pathPrefix must start with /", v.HandlerID, workloadsv1alpha1.GroupVersion.Group)
	}
	return nil, nil
}

func (v *AppRouteValidator) ValidateCreate(_ context.Context, obj *workloadsv1alpha1.AppRoute) (admission.Warnings, error) {
	return v.validate(obj)
}

func (v *AppRouteValidator) ValidateUpdate(_ context.Context, _, newObj *workloadsv1alpha1.AppRoute) (admission.Warnings, error) {
	return v.validate(newObj)
}

func (v *AppRouteValidator) ValidateDelete(_ context.Context, _ *workloadsv1alpha1.AppRoute) (admission.Warnings, error) {
	return nil, nil
}

// SetupAppRouteWebhookWithManager registers the AppRoute validating webhook with the Manager.
func SetupAppRouteWebhookWithManager(mgr ctrl.Manager, handlerID string) error {
	return ctrl.NewWebhookManagedBy(mgr, &workloadsv1alpha1.AppRoute{}).
		WithValidator(&AppRouteValidator{HandlerID: handlerID}).
		Complete()
}
