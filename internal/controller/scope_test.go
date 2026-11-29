package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/adopt"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/recovery"
)

// TestAdoptClusterScopedXR (#45): a hand-written cluster-scoped XR whose
// file carries a leftover metadata.namespace (Kubernetes ignores it) is
// adopted and recovered with its real scope and reaches Ready; an Order from
// before the scope was recorded gets there through Lookup's fallback, which
// never takes a namespaced XR of the same name; a later edit of the adopted
// file on main does not fail the order.
func TestAdoptClusterScopedXR(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	dir := "clusters/labda/vsphere/machinery-xrs/"
	bucket := func(name string) string {
		return "---\n# hand-written\napiVersion: storage.stuttgart-things.com/v1alpha1\nkind: MinioBucket\nmetadata:\n  name: " + name +
			"\n  namespace: default\n  annotations:\n    stuttgart-things.com/source-path: " + dir + name + ".yaml\nspec:\n  bucketName: " + name + "\n"
	}
	kust := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - visuals.yaml\n  - legacy.yaml\n"
	visuals, legacy := bucket("visuals"), bucket("legacy")
	e.git.Commit("main", "hand-written", map[string]*string{dir + "visuals.yaml": &visuals, dir + "legacy.yaml": &legacy, dir + "kustomization.yaml": &kust})
	// live: cluster-scoped (no namespace), and a namespaced XR of the
	// same name in another namespace that must never be taken for it
	e.machinery.Set("MinioBucket", "", "visuals", machinery.Resource{Ready: true, StatusMessage: "Ready"})
	e.machinery.Set("MinioBucket", "team", "visuals", machinery.Resource{Ready: false, StatusMessage: "the other one"})

	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.AdoptKinds = []string{"MinioBucket"}
	mc.Spec.AdoptPaths = []string{dir}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// adopt: the plan records the scope, the file keeps its namespace line
	res, err := adopt.Plan(ctx, e.c, e.gh, e.renderer, e.machinery, mc, "default", adopt.Request{ManagementCluster: "machinery", Path: dir + "visuals.yaml", Owner: "group:default/platform-team"}, "user:default/root", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Scope != v1alpha1.ScopeCluster || res.Namespace != "" || res.Order.Spec.Adopted.XRScope != v1alpha1.ScopeCluster {
		t.Fatalf("plan: scope %q namespace %q spec %+v", res.Scope, res.Namespace, res.Order.Spec.Adopted)
	}
	if err := e.c.Create(ctx, res.Order); err != nil {
		t.Fatal(err)
	}
	e.wait(t, res.OrderID, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(pullOf(t, e, "adopt/visuals"))
	o := e.wait(t, res.OrderID, "Ready", phase(v1alpha1.PhaseReady))
	if x := o.Status.XRRef; x.Namespace != "" || x.Scope != v1alpha1.ScopeCluster || o.Status.Live.StatusMessage != "Ready" {
		t.Fatalf("xrRef %+v live %+v", x, o.Status.Live)
	}
	onMain, _ := e.git.File("main", dir+"visuals.yaml")
	if want := "  namespace: default\n"; !strings.Contains(onMain, want) {
		t.Fatalf("the file lost its namespace line:\n%s", onMain)
	}

	// A later edit of the adopted file on main: the SHA-256 is only
	// checked when the adopt pull request is opened, so the order stays.
	edited := onMain + "# edited after the adopt\n"
	e.git.Commit("main", "edit", map[string]*string{dir + "visuals.yaml": &edited})
	e.machinery.Set("MinioBucket", "", "visuals", machinery.Resource{Ready: true, StatusMessage: "Ready again"})
	o = e.wait(t, res.OrderID, "seen after the edit", func(o *v1alpha1.Order) bool {
		return o.Status.Live != nil && o.Status.Live.StatusMessage == "Ready again"
	})
	if o.Status.Phase != v1alpha1.PhaseReady {
		t.Fatalf("after the edit: %s %q", o.Status.Phase, o.Status.Message)
	}

	// CR lost: recover finds it, with the scope, and it is Ready again.
	id := res.OrderID
	e.stop()
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	o.Finalizers = nil
	if err := e.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Delete(ctx, o); err != nil {
		t.Fatal(err)
	}
	e.gone(t, id)
	e.startManager(t)
	rec, err := recovery.Run(ctx, e.c, e.gh, e.machinery, mc, "default", "user:default/root", false)
	if err != nil || len(rec.Recovered) != 1 || rec.Recovered[0].OrderID != id ||
		rec.Recovered[0].Scope != v1alpha1.ScopeCluster || rec.Recovered[0].Namespace != "" {
		t.Fatalf("recover %+v %v", rec, err)
	}
	o = e.wait(t, id, "Ready after recovery", phase(v1alpha1.PhaseReady))
	if x := o.Status.XRRef; x.Namespace != "" || x.Scope != v1alpha1.ScopeCluster {
		t.Fatalf("recovered xrRef %+v", x)
	}

	// An Order from before the scope was recorded (like ord-a962c2ceac59):
	// no machinery at plan time, so its xrRef keeps namespace default.
	// Only a namespaced XR of that name elsewhere is live, and machinery
	// answers it even without a namespace (AnyNamespace: a wrong machinery):
	// the order must not take it and keeps waiting.
	e.machinery.Set("MinioBucket", "team", "legacy", machinery.Resource{Ready: true, StatusMessage: "the other one"})
	e.machinery.SetAnyNamespace(true)
	res, err = adopt.Plan(ctx, e.c, e.gh, e.renderer, nil, mc, "default", adopt.Request{ManagementCluster: "machinery", Path: dir + "legacy.yaml", Owner: "group:default/platform-team"}, "user:default/root", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Scope != "" || res.Namespace != "default" {
		t.Fatalf("plan without machinery: scope %q namespace %q", res.Scope, res.Namespace)
	}
	if err := e.c.Create(ctx, res.Order); err != nil {
		t.Fatal(err)
	}
	e.wait(t, res.OrderID, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(pullOf(t, e, "adopt/legacy"))
	// no Flux check in this cluster: a merged order waits in Merged until
	// machinery sees its XR (with one, as on LabDA, in Applied)
	e.wait(t, res.OrderID, "Merged", phase(v1alpha1.PhaseMerged))
	time.Sleep(time.Second) // ~10 live polls
	o = e.wait(t, res.OrderID, "still Merged", func(*v1alpha1.Order) bool { return true })
	if o.Status.Phase != v1alpha1.PhaseMerged || (o.Status.Live != nil && o.Status.Live.Found) || o.Status.XRRef.Namespace != "default" {
		t.Fatalf("took the namespaced twin: %s %+v %+v", o.Status.Phase, o.Status.Live, o.Status.XRRef)
	}
	e.machinery.SetAnyNamespace(false)

	// The cluster-scoped XR appears: the fallback finds it, corrects the
	// reference, and the order goes Ready.
	e.machinery.Set("MinioBucket", "", "legacy", machinery.Resource{Ready: true, StatusMessage: "Ready"})
	o = e.wait(t, res.OrderID, "Ready via the fallback", phase(v1alpha1.PhaseReady))
	if x := o.Status.XRRef; x.Namespace != "" || x.Scope != v1alpha1.ScopeCluster || o.Status.Live.StatusMessage != "Ready" {
		t.Fatalf("xrRef %+v live %+v", x, o.Status.Live)
	}
}

func pullOf(t *testing.T, e *env, head string) int {
	t.Helper()
	for _, p := range e.git.Pulls() {
		if p.Head == head {
			return p.Number
		}
	}
	t.Fatalf("no pull request from %s: %+v", head, e.git.Pulls())
	return 0
}
