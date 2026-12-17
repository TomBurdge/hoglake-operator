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

// AuthMode is how the hoglake server checks tokens.
// +kubebuilder:validation:Enum=Disabled;Local
type AuthMode string

const (
	// AuthModeDisabled runs hoglake with auth off: anyone who can reach the port can do anything.
	AuthModeDisabled AuthMode = "Disabled"
	// AuthModeLocal runs hoglake with its own ES256 signing key, generated and held by the operator.
	AuthModeLocal AuthMode = "Local"
)

// Condition types.
const (
	ConditionReady         = "Ready"
	ConditionConsoleUsable = "ConsoleUsable"
)

// HoglakeClusterSpec defines the desired state of HoglakeCluster.
// +kubebuilder:validation:XValidation:rule="has(self.webui) && ((has(self.webui.enabled) && !self.webui.enabled) || has(self.webui.image))",message="webui.image is required unless webui.enabled is false"
type HoglakeClusterSpec struct {
	// image is the hoglake server image. It must carry a tag or digest other than latest.
	// +kubebuilder:validation:XValidation:rule="!self.endsWith(':latest')",message="image must not use the latest tag"
	// +kubebuilder:validation:XValidation:rule="self.contains('@') || self.substring(self.lastIndexOf('/') + 1).contains(':')",message="image is untagged (which means latest); pin a tag or digest"
	// +required
	Image string `json:"image"`

	// replicas is the number of server pods.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// postgres is the database hoglake keeps its catalog metadata in.
	// +required
	Postgres PostgresSpec `json:"postgres"`

	// s3 is the object storage hoglake writes data to.
	// +required
	S3 S3Spec `json:"s3"`

	// auth configures how the server checks tokens.
	// +kubebuilder:default={}
	// +optional
	Auth AuthSpec `json:"auth,omitempty"`

	// webui configures the hoglake web console.
	// +kubebuilder:default={}
	// +optional
	Webui WebuiSpec `json:"webui,omitempty"`

	// serviceAccountName is the server pods' ServiceAccount, for pod identity. Empty means the namespace's default.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// env is extra environment for the server container. It may not set variables the operator owns.
	// +kubebuilder:validation:XValidation:rule="self.all(e, !(e.name in ['HOGLAKE_JDBC_URL', 'HOGLAKE_DB_USER', 'HOGLAKE_DB_PASSWORD', 'HOGLAKE_AUTH_MODE', 'HOGLAKE_AUTH_SIGNING_KEY', 'HOGLAKE_AUTH_ISSUER', 'HOGLAKE_AUTH_AUDIENCE', 'HOGLAKE_AUTH_JWKS_URL', 'HOGLAKE_AUTH_JWKS_FILE', 'HOGLAKE_INSTANCE_NAME', 'HOGLAKE_PORT', 'HOGLAKE_MAINTENANCE_SERVICE']) && !e.name.startsWith('HOGLAKE_S3_'))",message="env must not set operator-owned variables: database, HOGLAKE_S3_*, auth, HOGLAKE_INSTANCE_NAME, HOGLAKE_PORT or HOGLAKE_MAINTENANCE_SERVICE"
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
}

// PostgresSpec points hoglake at an existing Postgres database.
type PostgresSpec struct {
	// jdbcURL is the JDBC URL of the database, for example jdbc:postgresql://pg:5432/hoglake.
	// +required
	JDBCURL string `json:"jdbcURL"`

	// credentialsSecretRef names a Secret with the keys username and password.
	// +required
	CredentialsSecretRef corev1.LocalObjectReference `json:"credentialsSecretRef"`
}

// S3Spec points hoglake at an S3-compatible bucket.
type S3Spec struct {
	// endpoint is the S3 endpoint URL. Empty means AWS.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// region is the S3 region. Empty means hoglake's default, us-east-1.
	// +optional
	Region string `json:"region,omitempty"`

	// pathStyle selects path-style addressing. Unset means hoglake's default, true.
	// +optional
	PathStyle *bool `json:"pathStyle,omitempty"`

	// credentialsSecretRef names a Secret with the keys accessKey and secretKey.
	// Unset means ambient credentials (the AWS SDK default chain, including pod identity).
	// +optional
	CredentialsSecretRef *corev1.LocalObjectReference `json:"credentialsSecretRef,omitempty"`
}

// AuthSpec configures how the hoglake server checks tokens.
type AuthSpec struct {
	// mode is Disabled (hoglake's off) or Local (hoglake's local, with an operator-held key).
	// +kubebuilder:default=Disabled
	// +optional
	Mode AuthMode `json:"mode,omitempty"`
}

// WebuiSpec configures the hoglake web console.
type WebuiSpec struct {
	// enabled runs the console.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// image is the console image. Required unless enabled is false.
	// +kubebuilder:validation:XValidation:rule="!self.endsWith(':latest')",message="image must not use the latest tag"
	// +kubebuilder:validation:XValidation:rule="self.contains('@') || self.substring(self.lastIndexOf('/') + 1).contains(':')",message="image is untagged (which means latest); pin a tag or digest"
	// +optional
	Image string `json:"image,omitempty"`
}

// HoglakeClusterStatus defines the observed state of HoglakeCluster.
type HoglakeClusterStatus struct {
	// observedGeneration is the spec generation the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// version is the hoglake version reported by GET /v1/info.
	// +optional
	Version string `json:"version,omitempty"`

	// endpoint is the in-cluster URL of the hoglake API.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// conditions represent the current state of the HoglakeCluster.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.version`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$') && size(self.metadata.name) <= 57",message="metadata.name must be a DNS-1035 label of at most 57 characters: it names the Services <name>-api and <name>-webui"

// HoglakeCluster is the Schema for the hoglakeclusters API
type HoglakeCluster struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of HoglakeCluster
	// +required
	Spec HoglakeClusterSpec `json:"spec"`

	// status defines the observed state of HoglakeCluster
	// +optional
	Status HoglakeClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// HoglakeClusterList contains a list of HoglakeCluster
type HoglakeClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []HoglakeCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &HoglakeCluster{}, &HoglakeClusterList{})
		return nil
	})
}
