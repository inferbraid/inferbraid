// Package v1alpha1 defines the Kubernetes API for InferBraid declarations.
package v1alpha1

import (
	"encoding/json"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	Group   = "inferbraid.com"
	Version = "v1alpha1"
)

var (
	GroupVersion  = schema.GroupVersion{Group: Group, Version: Version}
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme   = SchemeBuilder.AddToScheme
)

type DeclarationStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	AdminRevision      string             `json:"adminRevision,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

type SecretKeyReference struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

type CredentialSpec struct {
	SecretRef SecretKeyReference `json:"secretRef"`
	Metadata  map[string]string  `json:"metadata,omitempty"`
}

// EntryAuthMode is the caller trust mode declared for an Entry.
type EntryAuthMode string

const (
	EntryAuthModePublic  EntryAuthMode = "public"
	EntryAuthModeTrusted EntryAuthMode = "trusted"
)

type EntrySpec struct {
	adminv1.EntrySpec `json:",inline"`
	// AuthMode is optional for existing objects. Production Core requires a mode.
	// +optional
	// +kubebuilder:validation:Enum=public;trusted
	AuthMode EntryAuthMode `json:"authMode,omitempty"`
}

type ModelRouteSpec struct {
	EntryRef               string `json:"entryRef"`
	adminv1.ModelRouteSpec `json:",inline"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type Entry struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              EntrySpec         `json:"spec"`
	Status            DeclarationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type EntryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Entry `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type ModelRoute struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ModelRouteSpec    `json:"spec"`
	Status            DeclarationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ModelRouteList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelRoute `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type BackendPool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              adminv1.BackendPoolSpec `json:"spec"`
	Status            DeclarationStatus       `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type BackendPoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BackendPool `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type PluginVersion struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              adminv1.PluginVersionSpec `json:"spec"`
	Status            DeclarationStatus         `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type PluginVersionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PluginVersion `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type Credential struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              CredentialSpec    `json:"spec"`
	Status            DeclarationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type CredentialList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Credential `json:"items"`
}

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(
		GroupVersion,
		&Entry{}, &EntryList{},
		&ModelRoute{}, &ModelRouteList{},
		&BackendPool{}, &BackendPoolList{},
		&PluginVersion{}, &PluginVersionList{},
		&Credential{}, &CredentialList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}

func (in *Entry) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &Entry{})
}
func (in *EntryList) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &EntryList{})
}
func (in *ModelRoute) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &ModelRoute{})
}
func (in *ModelRouteList) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &ModelRouteList{})
}
func (in *BackendPool) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &BackendPool{})
}
func (in *BackendPoolList) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &BackendPoolList{})
}
func (in *PluginVersion) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &PluginVersion{})
}
func (in *PluginVersionList) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &PluginVersionList{})
}
func (in *Credential) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &Credential{})
}
func (in *CredentialList) DeepCopyObject() runtime.Object {
	return deepCopyObject(in, &CredentialList{})
}

func deepCopyObject(in, out runtime.Object) runtime.Object {
	data, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		panic(err)
	}
	return out
}
