package webhook

import (
	"context"
	"fmt"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	workloadsv1alpha1 "github.com/example/app-operator/api/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-workloads-example-io-v1alpha1-appworkload,mutating=false,failurePolicy=fail,sideEffects=None,groups=workloads.example.io,resources=appworkloads,verbs=create;update,versions=v1alpha1,name=vappworkload.workloads.example.io,admissionReviewVersions=v1

// AppWorkloadValidator validates AppWorkload create and update requests.
type AppWorkloadValidator struct {
	HandlerID string
}

var _ admission.Validator[*workloadsv1alpha1.AppWorkload] = (*AppWorkloadValidator)(nil)

func (v *AppWorkloadValidator) validate(obj *workloadsv1alpha1.AppWorkload) (admission.Warnings, error) {
	if strings.TrimSpace(obj.Spec.Image) == "" {
		return nil, fmt.Errorf("[handler=%s group=%s] spec.image must not be empty", v.HandlerID, workloadsv1alpha1.GroupVersion.Group)
	}
	if obj.Spec.Port == 22 {
		return nil, fmt.Errorf("[handler=%s group=%s] port 22 is forbidden", v.HandlerID, workloadsv1alpha1.GroupVersion.Group)
	}
	return nil, nil
}

func (v *AppWorkloadValidator) ValidateCreate(_ context.Context, obj *workloadsv1alpha1.AppWorkload) (admission.Warnings, error) {
	return v.validate(obj)
}

func (v *AppWorkloadValidator) ValidateUpdate(_ context.Context, _, newObj *workloadsv1alpha1.AppWorkload) (admission.Warnings, error) {
	return v.validate(newObj)
}

func (v *AppWorkloadValidator) ValidateDelete(_ context.Context, _ *workloadsv1alpha1.AppWorkload) (admission.Warnings, error) {
	return nil, nil
}

// SetupWebhookWithManager registers the AppWorkload validating webhook with the Manager.
func SetupWebhookWithManager(mgr ctrl.Manager, handlerID string) error {
	return ctrl.NewWebhookManagedBy(mgr, &workloadsv1alpha1.AppWorkload{}).
		WithValidator(&AppWorkloadValidator{HandlerID: handlerID}).
		Complete()
}
