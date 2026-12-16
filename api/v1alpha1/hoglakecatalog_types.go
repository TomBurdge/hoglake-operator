/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// HoglakeCatalogSpec defines the desired state of HoglakeCatalog.
// +kubebuilder:validation:XValidation:rule="has(self.name) == has(oldSelf.name) && (!has(self.name) || self.name == oldSelf.name)",message="spec.name is immutable"
type HoglakeCatalogSpec struct {
	// clusterRef names the HoglakeCluster, in this namespace, that holds the catalog.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="clusterRef is immutable"
	// +required
	ClusterRef corev1.LocalObjectReference `json:"clusterRef"`

	// name is the hoglake catalog name. Empty means metadata.name.
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9_-]{0,62}$`
	// +optional
	Name string `json:"name,omitempty"`

	// dataPath is the catalog's S3 location, set when the catalog is created.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="dataPath is immutable"
	// +required
	DataPath string `json:"dataPath"`

	// snapshotRetentionSeconds is how long hoglake keeps old snapshots. Unset means the operator leaves it alone.
	// +kubebuilder:validation:Minimum=1
	// +optional
	SnapshotRetentionSeconds *int64 `json:"snapshotRetentionSeconds,omitempty"`

	// consumerFloor sets hoglake's consumer_floor option. Unset means the operator leaves it alone.
	// +optional
	ConsumerFloor *bool `json:"consumerFloor,omitempty"`
}

// HoglakeCatalogStatus defines the observed state of HoglakeCatalog.
type HoglakeCatalogStatus struct {
	// observedGeneration is the spec generation the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// catalogName is the hoglake catalog this object manages.
	// +optional
	CatalogName string `json:"catalogName,omitempty"`

	// conditions represent the current state of the HoglakeCatalog.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Catalog",type=string,JSONPath=`.status.catalogName`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="has(self.spec.name) || self.metadata.name.matches('^[a-z0-9][a-z0-9_-]{0,62}$')",message="metadata.name is not a valid hoglake catalog name; set spec.name"

// HoglakeCatalog is the Schema for the hoglakecatalogs API
type HoglakeCatalog struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of HoglakeCatalog
	// +required
	Spec HoglakeCatalogSpec `json:"spec"`

	// status defines the observed state of HoglakeCatalog
	// +optional
	Status HoglakeCatalogStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// HoglakeCatalogList contains a list of HoglakeCatalog
type HoglakeCatalogList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []HoglakeCatalog `json:"items"`
}

// CatalogName is the hoglake catalog name: spec.name, or metadata.name when that is empty.
func (c *HoglakeCatalog) CatalogName() string {
	if c.Spec.Name != "" {
		return c.Spec.Name
	}
	return c.Name
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &HoglakeCatalog{}, &HoglakeCatalogList{})
		return nil
	})
}
