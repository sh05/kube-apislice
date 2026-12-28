package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AppRouteSpec defines the desired state of AppRoute.
type AppRouteSpec struct {
	// WorkloadName is the target AppWorkload name in the same namespace.
	// +kubebuilder:validation:MinLength=1
	WorkloadName string `json:"workloadName"`

	// Host is the HTTP hostname routed to the workload.
	// +kubebuilder:validation:MinLength=1
	Host string `json:"host"`

	// PathPrefix is the HTTP path prefix matched by this route.
	// +kubebuilder:default="/"
	PathPrefix string `json:"pathPrefix,omitempty"`

	// Weight specifies the traffic weight percentage (1..100).
	// +kubebuilder:default=100
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	Weight int32 `json:"weight,omitempty"`
}

// AppRouteStatus defines the observed state of AppRoute.
type AppRouteStatus struct {
	ObservedGeneration int64  `json:"observedGeneration,omitempty"`
	Phase              string `json:"phase,omitempty"`
	Message            string `json:"message,omitempty"`
	HandledBy          string `json:"handledBy,omitempty"`
	APIGroup           string `json:"apiGroup,omitempty"`
	ConfigMapName      string `json:"configMapName,omitempty"`
	ShardMode          string `json:"shardMode,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="HandledBy",type=string,JSONPath=`.status.handledBy`
// +kubebuilder:printcolumn:name="Host",type=string,JSONPath=`.spec.host`
// +kubebuilder:printcolumn:name="Weight",type=integer,JSONPath=`.spec.weight`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.status.shardMode`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AppRoute is the Schema for the approutes API.
type AppRoute struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AppRouteSpec   `json:"spec,omitempty"`
	Status AppRouteStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AppRouteList contains a list of AppRoute.
type AppRouteList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AppRoute `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AppRoute{}, &AppRouteList{})
}
