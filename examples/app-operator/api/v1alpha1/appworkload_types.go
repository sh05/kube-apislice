package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AppWorkloadSpec defines the desired state of AppWorkload.
type AppWorkloadSpec struct {
	// Image is the container image to run.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Replicas is the desired number of pods.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10
	Replicas *int32 `json:"replicas,omitempty"`

	// Port is the service and container port.
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// Tier specifies the workload tier.
	// +kubebuilder:default="staging"
	// +kubebuilder:validation:Enum=dev;staging;prod
	Tier string `json:"tier,omitempty"`

	// RuntimeNamespace optionally names the logical runtime namespace created by the controller.
	// When running inside an apislice preview, ManagedNamespacePrefix is automatically prepended.
	RuntimeNamespace string `json:"runtimeNamespace,omitempty"`

	// ExternalRef is an optional identifier for a simulated external resource.
	ExternalRef string `json:"externalRef,omitempty"`
}

// AppWorkloadStatus defines the observed state of AppWorkload.
type AppWorkloadStatus struct {
	ObservedGeneration int64  `json:"observedGeneration,omitempty"`
	Phase              string `json:"phase,omitempty"`
	Message            string `json:"message,omitempty"`
	HandledBy          string `json:"handledBy,omitempty"`
	APIGroup           string `json:"apiGroup,omitempty"`
	RuntimeNamespace   string `json:"runtimeNamespace,omitempty"`
	DeploymentName     string `json:"deploymentName,omitempty"`
	ServiceName        string `json:"serviceName,omitempty"`
	QuotaName          string `json:"quotaName,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="HandledBy",type=string,JSONPath=`.status.handledBy`
// +kubebuilder:printcolumn:name="RuntimeNS",type=string,JSONPath=`.status.runtimeNamespace`
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.status.apiGroup`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AppWorkload is the Schema for the appworkloads API.
type AppWorkload struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AppWorkloadSpec   `json:"spec,omitempty"`
	Status AppWorkloadStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AppWorkloadList contains a list of AppWorkload.
type AppWorkloadList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AppWorkload `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AppWorkload{}, &AppWorkloadList{})
}
