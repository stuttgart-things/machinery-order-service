package machinery

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// ClientFor dials the cluster's machinery, reading its token Secret with
// reader (the Secret's namespace defaults to ns). nil, nil when the cluster
// has no spec.machinery or there is no dialer.
func ClientFor(ctx context.Context, reader client.Reader, d Dialer, ns string, mc *v1alpha1.ManagementCluster) (Client, error) {
	m := mc.Spec.Machinery
	if m == nil || d == nil {
		return nil, nil
	}
	ep := Endpoint{Address: m.Endpoint, Insecure: m.Insecure}
	if ref := m.TokenSecretRef; ref != nil {
		sns := ref.Namespace
		if sns == "" {
			sns = ns
		}
		key := ref.Key
		if key == "" {
			key = "token"
		}
		sec := &corev1.Secret{}
		if err := reader.Get(ctx, types.NamespacedName{Namespace: sns, Name: ref.Name}, sec); err != nil {
			return nil, fmt.Errorf("machinery token of %s: %w", mc.Name, err)
		}
		ep.Token = strings.TrimSpace(string(sec.Data[key]))
	}
	return d.Dial(ep)
}

// ScopeOf asks machinery whether the live XR kind/name is cluster-scoped or
// namespaced (v1alpha1.ScopeCluster, v1alpha1.ScopeNamespaced). namespace
// is what the XR's file says; a cluster-scoped XR's file may carry one
// anyway (Kubernetes ignores it). "" when machinery does not see the XR
// (not applied yet, gone) or cannot answer: the scope is then unknown and
// Lookup's fallback covers it.
//
// machinery looks a request without a namespace up by name alone, which
// only matches cluster-scoped objects (lister.Get(name): its cache keys
// namespaced objects as namespace/name; see scope_test.go). A hit that
// reports a namespace anyway is not taken.
func ScopeOf(ctx context.Context, c Client, kind, name, namespace string) string {
	if c == nil {
		return ""
	}
	if namespace != "" {
		if r, err := c.Get(ctx, kind, name, namespace); err == nil && r.Found && r.Namespace == namespace {
			return v1alpha1.ScopeNamespaced
		}
	}
	if r, err := c.Get(ctx, kind, name, ""); err == nil && r.Found && r.Namespace == "" {
		return v1alpha1.ScopeCluster
	}
	return ""
}

// WithScope applies a known scope to ref: a cluster-scoped XR has no
// namespace. ref is changed in place and returned.
func WithScope(ref *v1alpha1.ObjectRef, scope string) *v1alpha1.ObjectRef {
	if ref == nil || scope == "" {
		return ref
	}
	ref.Scope = scope
	if scope == v1alpha1.ScopeCluster {
		ref.Namespace = ""
	}
	return ref
}

// Lookup reads the XR ref names. When that finds nothing, ref carries a
// namespace and its scope is unknown (an Order from before the scope was
// recorded, #45), it tries once without the namespace and takes the answer
// only when it is a cluster-scoped object (no namespace): never a namespaced
// XR of the same name elsewhere. fixed is then the corrected ref (Scope
// Cluster, no namespace) for the caller to keep; nil otherwise.
func Lookup(ctx context.Context, c Client, ref v1alpha1.ObjectRef) (res *Resource, fixed *v1alpha1.ObjectRef, err error) {
	res, err = c.Get(ctx, ref.Kind, ref.Name, ref.Namespace)
	if err != nil || res.Found || ref.Namespace == "" || ref.Scope != "" {
		return res, nil, err
	}
	cl, err := c.Get(ctx, ref.Kind, ref.Name, "")
	if err != nil {
		return nil, nil, err
	}
	if !cl.Found || cl.Namespace != "" {
		return res, nil, nil
	}
	f := ref
	f.Namespace, f.Scope = "", v1alpha1.ScopeCluster
	return cl, &f, nil
}
