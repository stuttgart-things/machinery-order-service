package machinery_test

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/dynamiclister"
	"k8s.io/client-go/tools/cache"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery/machinerytest"
)

func xr(name, namespace string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("storage.stuttgart-things.com/v1alpha1")
	u.SetKind("MinioBucket")
	u.SetName(name)
	u.SetNamespace(namespace)
	return u
}

// machineryGet is machinery's GetResourceDetail lookup (machinery v1.17.0
// main.go, server.GetResourceDetail): the dynamic informer's lister, by
// namespace and name, or by name alone when the request has no namespace.
func machineryGet(l cache.GenericLister, name, namespace string) (runtime.Object, error) {
	if namespace != "" {
		return l.ByNamespace(namespace).Get(name)
	}
	return l.Get(name)
}

// TestMachineryLookupWithoutNamespace pins down what machinery answers to a
// request without a namespace, which Lookup's fallback relies on (#45): the
// dynamic informer's cache keys a namespaced object as namespace/name, so a
// lookup by name alone finds only a cluster-scoped object -- never a
// namespaced one of the same name.
func TestMachineryLookupWithoutNamespace(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "storage.stuttgart-things.com", Version: "v1alpha1", Resource: "miniobuckets"}
	// what dynamicinformer's SharedIndexInformer builds
	idx := cache.NewIndexer(cache.DeletionHandlingMetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, o := range []*unstructured.Unstructured{
		xr("cluster-only", ""),        // cluster-scoped
		xr("namespaced-only", "team"), // namespaced, no cluster-scoped twin
		xr("both", ""),                // the same name both ways
		xr("both", "team"),
	} {
		if err := idx.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	lister := dynamiclister.NewRuntimeObjectShim(dynamiclister.New(idx, gvr))

	for _, c := range []struct {
		name, namespace string
		found           bool
		wantNamespace   string
	}{
		{"cluster-only", "", true, ""},
		{"namespaced-only", "", false, ""}, // the case that matters
		{"namespaced-only", "team", true, "team"},
		{"both", "", true, ""}, // the cluster-scoped one
		{"both", "team", true, "team"},
		{"cluster-only", "default", false, ""}, // a leftover namespace finds nothing
	} {
		obj, err := machineryGet(lister, c.name, c.namespace)
		if found := err == nil; found != c.found {
			t.Errorf("%s in %q: found=%v, want %v (%v)", c.name, c.namespace, found, c.found, err)
			continue
		}
		if c.found {
			if ns := obj.(*unstructured.Unstructured).GetNamespace(); ns != c.wantNamespace {
				t.Errorf("%s in %q: got namespace %q, want %q", c.name, c.namespace, ns, c.wantNamespace)
			}
		}
	}
}

func TestLookup(t *testing.T) {
	ctx := context.Background()
	ref := v1alpha1.ObjectRef{Kind: "MinioBucket", Name: "visuals", Namespace: "default"}

	t.Run("cluster-scoped XR with a leftover namespace", func(t *testing.T) {
		f := &machinerytest.Fake{}
		f.Set("MinioBucket", "", "visuals", machinery.Resource{Ready: true})
		res, fixed, err := machinery.Lookup(ctx, f, ref)
		if err != nil || !res.Found || !res.Ready {
			t.Fatalf("res %+v, err %v", res, err)
		}
		if fixed == nil || fixed.Namespace != "" || fixed.Scope != v1alpha1.ScopeCluster {
			t.Fatalf("fixed %+v", fixed)
		}
	})

	t.Run("same-named namespaced XR elsewhere is not taken", func(t *testing.T) {
		f := &machinerytest.Fake{}
		f.Set("MinioBucket", "team", "visuals", machinery.Resource{Ready: true})
		res, fixed, err := machinery.Lookup(ctx, f, ref)
		if err != nil || res.Found || fixed != nil {
			t.Fatalf("res %+v, fixed %+v, err %v", res, fixed, err)
		}
	})

	t.Run("a machinery that answers a namespaced object without a namespace is not believed", func(t *testing.T) {
		f := &machinerytest.Fake{AnyNamespace: true}
		f.Set("MinioBucket", "team", "visuals", machinery.Resource{Ready: true})
		res, fixed, err := machinery.Lookup(ctx, f, ref)
		if err != nil || res.Found || fixed != nil {
			t.Fatalf("res %+v, fixed %+v, err %v", res, fixed, err)
		}
		if got := machinery.ScopeOf(ctx, f, "MinioBucket", "visuals", "default"); got != "" {
			t.Fatalf("ScopeOf: %q", got)
		}
	})

	t.Run("namespaced XR where the ref says", func(t *testing.T) {
		f := &machinerytest.Fake{}
		f.Set("MinioBucket", "default", "visuals", machinery.Resource{})
		f.Set("MinioBucket", "", "visuals", machinery.Resource{})
		res, fixed, err := machinery.Lookup(ctx, f, ref)
		if err != nil || !res.Found || res.Namespace != "default" || fixed != nil {
			t.Fatalf("res %+v, fixed %+v, err %v", res, fixed, err)
		}
	})

	t.Run("known scope: no fallback", func(t *testing.T) {
		f := &machinerytest.Fake{}
		f.Set("MinioBucket", "", "visuals", machinery.Resource{})
		r := ref
		r.Scope = v1alpha1.ScopeNamespaced
		res, fixed, err := machinery.Lookup(ctx, f, r)
		if err != nil || res.Found || fixed != nil {
			t.Fatalf("res %+v, fixed %+v, err %v", res, fixed, err)
		}
	})
}

func TestScopeOf(t *testing.T) {
	ctx := context.Background()
	f := &machinerytest.Fake{}
	f.Set("MinioBucket", "", "visuals", machinery.Resource{})
	f.Set("NativeVM", "default", "vm", machinery.Resource{})
	for _, c := range []struct{ kind, name, ns, want string }{
		{"MinioBucket", "visuals", "default", v1alpha1.ScopeCluster}, // leftover namespace
		{"MinioBucket", "visuals", "", v1alpha1.ScopeCluster},
		{"NativeVM", "vm", "default", v1alpha1.ScopeNamespaced},
		{"NativeVM", "vm", "", ""}, // a namespaced XR without its namespace: unknown
		{"MinioBucket", "gone", "default", ""},
	} {
		if got := machinery.ScopeOf(ctx, f, c.kind, c.name, c.ns); got != c.want {
			t.Errorf("%s %s/%s: %q, want %q", c.kind, c.ns, c.name, got, c.want)
		}
	}
	if got := machinery.ScopeOf(ctx, nil, "MinioBucket", "visuals", "default"); got != "" {
		t.Errorf("nil client: %q", got)
	}
}
