// Package v1alpha1 holds the API types of machinery-order-service: Order and
// ManagementCluster (stuttgart-things/stuttgart-things#4297).
//
// +kubebuilder:object:generate=true
// +groupName=order.machinery.stuttgart-things.com
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is the group and version of the Order and
	// ManagementCluster kinds.
	GroupVersion = schema.GroupVersion{Group: "order.machinery.stuttgart-things.com", Version: "v1alpha1"}

	// SchemeBuilder adds the kinds to a scheme.
	SchemeBuilder = &schemeBuilder{}

	// AddToScheme adds the kinds of this group to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// schemeBuilder registers kinds under GroupVersion, as controller-runtime's
// deprecated scheme.Builder did, with k8s.io/apimachinery only (#97).
//
// +kubebuilder:object:generate=false
type schemeBuilder struct{ runtime.SchemeBuilder }

// Register adds objs to GroupVersion when AddToScheme runs.
func (b *schemeBuilder) Register(objs ...runtime.Object) {
	b.SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, objs...)
		metav1.AddToGroupVersion(s, GroupVersion)
		return nil
	})
}
