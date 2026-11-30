package api_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery/machinerytest"
)

const (
	dismissRepo = "stuttgart-things/stuttgart-things"
	ordersDir   = "clusters/lab/orders/"
)

type dismissEnv struct {
	*setup
	git  *githubfake.Server
	mach *machinerytest.Fake
}

func newDismissEnv(t *testing.T) *dismissEnv {
	t.Helper()
	s := newSetup(t, true)
	git := githubfake.New("stuttgart-things", "stuttgart-things", map[string]string{"README.md": "fleet\n"})
	t.Cleanup(git.Close)
	gh, err := delivery.New(git.URL, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	s.srv.Git = gh
	mach := &machinerytest.Fake{}
	s.srv.Machinery = mach
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Machinery = &v1alpha1.Machinery{Endpoint: "machinery:50051", Insecure: true}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	return &dismissEnv{setup: s, git: git, mach: mach}
}

// put creates order name of alice, owned by the platform group, in phase,
// with one rendered file; mutate changes its status before it is written.
func (e *dismissEnv) put(t *testing.T, name string, phase v1alpha1.Phase, mutate func(o *v1alpha1.Order)) *v1alpha1.Order {
	t.Helper()
	ctx := context.Background()
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "orders"},
		Spec: v1alpha1.OrderSpec{
			Template: "native-vm", RequestedBy: "user:default/alice",
			Placement: v1alpha1.Placement{ManagementCluster: "machinery"},
			Rendered: &v1alpha1.Rendered{
				Parameters: &runtime.RawExtension{Raw: []byte(`{"name":"` + name + `","owner":"group:default/platform"}`)},
				Files:      []v1alpha1.RenderedFile{{Path: ordersDir + name + ".yaml", Content: "kind: NativeVsphereVM\n"}},
			},
		},
	}
	if err := e.c.Create(ctx, o); err != nil {
		t.Fatal(err)
	}
	o.Status = v1alpha1.OrderStatus{
		OrderID: name, Phase: phase, Message: "it went wrong",
		History: []v1alpha1.PhaseTransition{{Phase: phase, Time: metav1.Now(), Message: "it went wrong"}},
	}
	if mutate != nil {
		mutate(o)
	}
	if err := e.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	return o
}

func (e *dismissEnv) order(t *testing.T, name string) *v1alpha1.Order {
	t.Helper()
	o := &v1alpha1.Order{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: name}, o); err != nil {
		t.Fatal(err)
	}
	return o
}

func (e *dismissEnv) dismiss(t *testing.T, name, token string, body any) (int, map[string]any) {
	t.Helper()
	rec, out := e.do(t, "POST", "/api/v1/orders/"+name+"/dismiss", token, body)
	return rec.Code, out
}

func fieldsOf(out map[string]any) map[string]any {
	f, _ := out["fields"].(map[string]any)
	return f
}

func TestDismissPhases(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	all := []v1alpha1.Phase{
		v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhasePROpen, v1alpha1.PhaseMerged,
		v1alpha1.PhaseApplied, v1alpha1.PhaseRecovered, v1alpha1.PhaseBuilding, v1alpha1.PhaseReady,
		v1alpha1.PhaseTeardownPROpen, v1alpha1.PhaseTearingDown, v1alpha1.PhaseDeleted,
		v1alpha1.PhaseCancelled, v1alpha1.PhaseFailed, "",
	}
	for _, p := range all {
		name := "ord-" + strings.ToLower(string(p))
		if p == "" {
			name = "ord-nophase"
		}
		t.Run(name, func(t *testing.T) {
			e.put(t, name, p, nil)
			code, out := e.dismiss(t, name, alice, map[string]any{"reason": "nothing left"})
			if !p.Dismissable() {
				if code != http.StatusConflict {
					t.Fatalf("%s: %d %v, want 409", p, code, out)
				}
				if e.order(t, name).Status.Phase != p {
					t.Error("the phase moved")
				}
				return
			}
			if code != 200 || out["status"].(map[string]any)["phase"] != "Dismissed" {
				t.Fatalf("%s: %d %v", p, code, out)
			}
			o := e.order(t, name)
			h := o.Status.History[len(o.Status.History)-1]
			want := "dismissed by user:default/alice: nothing left"
			if o.Status.Phase != v1alpha1.PhaseDismissed || h.Phase != v1alpha1.PhaseDismissed || h.Message != want || o.Status.Message != want || h.Time.IsZero() {
				t.Errorf("status %+v", o.Status)
			}
			if len(o.Status.History) != 2 || o.Status.History[0].Phase != p {
				t.Errorf("the history lost its past: %+v", o.Status.History)
			}
			// Again: idempotent, nothing added.
			if code, out := e.dismiss(t, name, alice, nil); code != 200 || out["status"].(map[string]any)["phase"] != "Dismissed" {
				t.Errorf("second dismiss: %d %v", code, out)
			}
			if n := len(e.order(t, name).Status.History); n != 2 {
				t.Errorf("second dismiss added history: %d", n)
			}
		})
	}
}

func TestDismissAccess(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	carol := e.token(t, "carol", "backstage-team-platform")
	dave := e.token(t, "dave", "backstage-team-other")
	admin := e.token(t, "root", "platform-admin")

	for name, tc := range map[string]struct {
		token string
		code  int
	}{
		"orderer":     {alice, 200},
		"owner group": {carol, 200},
		"stranger":    {dave, 404},
		"admin":       {admin, 200},
	} {
		t.Run(name, func(t *testing.T) {
			id := "ord-" + strings.ReplaceAll(name, " ", "-")
			e.put(t, id, v1alpha1.PhaseFailed, nil)
			code, out := e.dismiss(t, id, tc.token, nil)
			if code != tc.code {
				t.Fatalf("%d %v, want %d", code, out, tc.code)
			}
			if tc.code == 404 && e.order(t, id).Status.Phase != v1alpha1.PhaseFailed {
				t.Error("a stranger dismissed it")
			}
		})
	}
	if code, _ := e.dismiss(t, "ord-missing", admin, nil); code != 404 {
		t.Errorf("missing order: %d", code)
	}
	if rec, _ := e.do(t, "POST", "/api/v1/orders/ord-admin/dismiss", "", nil); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestDismissRequest(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	o := e.put(t, "ord-rv", v1alpha1.PhaseFailed, nil)

	if code, out := e.dismiss(t, "ord-rv", alice, map[string]any{"resourceVersion": "999"}); code != 409 || out["error"] != api.ErrChanged {
		t.Errorf("stale resourceVersion: %d %v", code, out)
	}
	if code, _ := e.dismiss(t, "ord-rv", alice, map[string]any{"bogus": true}); code != 400 {
		t.Errorf("unknown field: %d", code)
	}
	if code, _ := e.dismiss(t, "ord-rv", alice, map[string]any{"reason": strings.Repeat("x", 501)}); code != 400 {
		t.Errorf("long reason: %d", code)
	}
	if code, out := e.dismiss(t, "ord-rv", alice, map[string]any{"resourceVersion": o.ResourceVersion}); code != 200 {
		t.Errorf("current resourceVersion: %d %v", code, out)
	}
	if h := e.order(t, "ord-rv").Status.History; h[len(h)-1].Message != "dismissed by user:default/alice" {
		t.Errorf("message without a reason: %q", h[len(h)-1].Message)
	}

	e.put(t, "ord-nogit", v1alpha1.PhaseFailed, nil)
	e.srv.Git = nil
	if code, _ := e.dismiss(t, "ord-nogit", alice, nil); code != http.StatusNotImplemented {
		t.Errorf("without git: %d", code)
	}
}

func TestDismissLeftovers(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	content := "kind: NativeVsphereVM\n"
	delivered := func(name string) func(o *v1alpha1.Order) {
		return func(o *v1alpha1.Order) {
			o.Status.Files = []string{ordersDir + name + ".yaml", "clusters/lab/kustomization.yaml"}
			o.Status.Delivery = &v1alpha1.DeliveryStatus{Repository: dismissRepo, BaseBranch: "main", Branch: "vm-" + name}
		}
	}

	t.Run("file on the base branch", func(t *testing.T) {
		e.put(t, "ord-file", v1alpha1.PhaseFailed, nil)
		p := ordersDir + "ord-file.yaml"
		e.git.Commit("main", "an order file", map[string]*string{p: &content})
		code, out := e.dismiss(t, "ord-file", alice, nil)
		if code != 409 || fieldsOf(out)["file:"+p] == nil || !strings.Contains(out["error"].(string), p) {
			t.Fatalf("%d %v", code, out)
		}
		e.git.Commit("main", "gone", map[string]*string{p: nil})
		if code, out := e.dismiss(t, "ord-file", alice, nil); code != 200 {
			t.Errorf("after the file is gone: %d %v", code, out)
		}
	})

	t.Run("status.files on the base branch", func(t *testing.T) {
		e.put(t, "ord-sfile", v1alpha1.PhaseCancelled, func(o *v1alpha1.Order) {
			o.Spec.Rendered = nil // only status.files names it
			o.Status.Files = []string{ordersDir + "elsewhere.yaml"}
		})
		p := ordersDir + "elsewhere.yaml"
		e.git.Commit("main", "an order file", map[string]*string{p: &content})
		if code, out := e.dismiss(t, "ord-sfile", alice, nil); code != 409 || fieldsOf(out)["file:"+p] == nil {
			t.Fatalf("%d %v", code, out)
		}
		e.git.Commit("main", "gone", map[string]*string{p: nil})
	})

	t.Run("own branch and its open pull request", func(t *testing.T) {
		e.put(t, "ord-pr", v1alpha1.PhaseCancelled, delivered("ord-pr"))
		e.git.Commit("vm-ord-pr", "feat: VM\n\nOrder-Id: ord-pr\n", map[string]*string{ordersDir + "ord-pr.yaml": &content})
		n := e.git.OpenPR("vm-ord-pr", "main", "feat: VM")
		code, out := e.dismiss(t, "ord-pr", alice, nil)
		f := fieldsOf(out)
		if code != 409 || f["branch:vm-ord-pr"] == nil || f["pullRequest:"+strconv.Itoa(n)] == nil {
			t.Fatalf("%d %v", code, out)
		}
		e.git.ClosePR(n)
		if code, out := e.dismiss(t, "ord-pr", alice, nil); code != 409 || fieldsOf(out)["branch:vm-ord-pr"] == nil || len(fieldsOf(out)) != 1 {
			t.Fatalf("branch left: %d %v", code, out)
		}
		e.git.DeleteBranch("vm-ord-pr")
		if code, out := e.dismiss(t, "ord-pr", alice, nil); code != 200 {
			t.Errorf("all gone: %d %v", code, out)
		}
	})

	t.Run("open pull request by its number", func(t *testing.T) {
		e.git.Commit("vm-ord-num", "feat: VM\n\nOrder-Id: ord-num\n", map[string]*string{ordersDir + "ord-num.yaml": &content})
		n := e.git.OpenPR("vm-ord-num", "main", "feat: VM")
		e.git.DeleteBranch("vm-ord-num")
		e.put(t, "ord-num", v1alpha1.PhaseCancelled, func(o *v1alpha1.Order) {
			o.Status.Delivery = &v1alpha1.DeliveryStatus{Repository: dismissRepo, BaseBranch: "main",
				PullRequest: &v1alpha1.PullRequest{Number: n, State: "open"}}
		})
		code, out := e.dismiss(t, "ord-num", alice, nil)
		if code != 409 || fieldsOf(out)["pullRequest:"+strconv.Itoa(n)] == nil {
			t.Fatalf("%d %v", code, out)
		}
		e.git.ClosePR(n)
	})

	t.Run("teardown branch", func(t *testing.T) {
		e.put(t, "ord-td", v1alpha1.PhaseFailed, func(o *v1alpha1.Order) {
			o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, Outcome: v1alpha1.TeardownFailed,
				Delivery: &v1alpha1.DeliveryStatus{Repository: dismissRepo, BaseBranch: "main", Branch: "delete-claim/ord-td"}}
		})
		e.git.Commit("delete-claim/ord-td", "delete\n\nOrder-Id: ord-td\n", map[string]*string{"README.md": nil})
		if code, out := e.dismiss(t, "ord-td", alice, nil); code != 409 || fieldsOf(out)["branch:delete-claim/ord-td"] == nil {
			t.Fatalf("%d %v", code, out)
		}
		e.git.DeleteBranch("delete-claim/ord-td")
		if code, out := e.dismiss(t, "ord-td", alice, nil); code != 200 {
			t.Errorf("gone: %d %v", code, out)
		}
	})

	t.Run("foreign branch of the conventional name", func(t *testing.T) {
		// The order failed before its delivery: the branch of its name is
		// another order's (#20) and does not block.
		e.git.Commit("vm-ord-foreign", "feat: VM\n\nOrder-Id: ord-other\n", map[string]*string{ordersDir + "other.yaml": &content})
		e.git.OpenPR("vm-ord-foreign", "main", "feat: VM")
		e.put(t, "ord-foreign", v1alpha1.PhaseFailed, nil)
		if code, out := e.dismiss(t, "ord-foreign", alice, nil); code != 200 {
			t.Errorf("%d %v", code, out)
		}
	})

	t.Run("file of another order or without order-id", func(t *testing.T) {
		e.put(t, "ord-same", v1alpha1.PhaseFailed, nil)
		p := ordersDir + "ord-same.yaml"
		doc := func(id string) string {
			return "---\napiVersion: v1\nkind: NativeVsphereVM\nmetadata:\n  name: vm\n  annotations:\n    stuttgart-things.com/order-id: " + id + "\n"
		}
		foreign := doc("ord-later")
		e.git.Commit("main", "a later order of the same name", map[string]*string{p: &foreign})
		if code, out := e.dismiss(t, "ord-same", alice, nil); code != 200 {
			t.Fatalf("another order's file blocks: %d %v", code, out)
		}
		e.put(t, "ord-same2", v1alpha1.PhaseFailed, func(o *v1alpha1.Order) { o.Status.Files = []string{p} })
		for name, c := range map[string]string{
			"own document among others": doc("ord-later") + doc("ord-same2"),
			"unparsable":                "metadata: [unclosed\n",
			"no order-id":               content,
		} {
			e.git.Commit("main", name, map[string]*string{p: &c})
			if code, out := e.dismiss(t, "ord-same2", alice, nil); code != 409 || fieldsOf(out)["file:"+p] == nil {
				t.Errorf("%s: %d %v", name, code, out)
			}
		}
		e.git.Commit("main", "gone", map[string]*string{p: nil})
	})

	t.Run("recorded branch taken over by another order", func(t *testing.T) {
		// The order's branch name, reused by a later order (#20): its head
		// carries the other order's trailer, so neither it nor its PR blocks.
		e.put(t, "ord-reused", v1alpha1.PhaseCancelled, delivered("ord-reused"))
		e.git.Commit("vm-ord-reused", "feat: VM\n\nOrder-Id: ord-later\n", map[string]*string{ordersDir + "later.yaml": &content})
		e.git.OpenPR("vm-ord-reused", "main", "feat: VM")
		if code, out := e.dismiss(t, "ord-reused", alice, nil); code != 200 {
			t.Fatalf("another order's branch blocks: %d %v", code, out)
		}
		// Without any trailer it counts.
		e.put(t, "ord-notrailer", v1alpha1.PhaseCancelled, delivered("ord-notrailer"))
		e.git.Commit("vm-ord-notrailer", "a commit by hand", map[string]*string{ordersDir + "x.yaml": &content})
		if code, out := e.dismiss(t, "ord-notrailer", alice, nil); code != 409 || fieldsOf(out)["branch:vm-ord-notrailer"] == nil {
			t.Errorf("branch without a trailer: %d %v", code, out)
		}
	})

	t.Run("XR", func(t *testing.T) {
		xr := func(o *v1alpha1.Order) {
			o.Status.XRRef = &v1alpha1.ObjectRef{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM", Name: "vm-xr", Namespace: "default"}
		}
		e.put(t, "ord-xr", v1alpha1.PhaseFailed, xr)
		e.mach.Set("NativeVsphereVM", "default", "vm-xr", machinery.Resource{Ready: true})
		if code, out := e.dismiss(t, "ord-xr", alice, nil); code != 409 || fieldsOf(out)["xr:NativeVsphereVM/default/vm-xr"] == nil {
			t.Fatalf("XR found: %d %v", code, out)
		}
		e.mach.Delete("NativeVsphereVM", "default", "vm-xr")
		// A cluster-scoped XR of the name, the scope unknown (#45): found.
		e.mach.Set("NativeVsphereVM", "", "vm-xr", machinery.Resource{})
		if code, out := e.dismiss(t, "ord-xr", alice, nil); code != 409 || fieldsOf(out)["xr:NativeVsphereVM/default/vm-xr"] == nil {
			t.Fatalf("cluster-scoped XR: %d %v", code, out)
		}
		e.mach.Delete("NativeVsphereVM", "", "vm-xr")
		// The XR carries this order's order-id label: it is the order's.
		e.mach.Set("NativeVsphereVM", "default", "vm-xr", machinery.Resource{Labels: map[string]string{v1alpha1.OrderIDKey: "ord-xr"}})
		if code, out := e.dismiss(t, "ord-xr", alice, nil); code != 409 || fieldsOf(out)["xr:NativeVsphereVM/default/vm-xr"] == nil {
			t.Fatalf("own XR: %d %v", code, out)
		}
		e.mach.Delete("NativeVsphereVM", "default", "vm-xr")

		e.mach.SetDown(true)
		if code, out := e.dismiss(t, "ord-xr", alice, nil); code != http.StatusServiceUnavailable || !strings.Contains(out["error"].(string), "cannot verify the XR") {
			t.Fatalf("machinery down: %d %v", code, out)
		}
		e.mach.SetDown(false)
		if e.order(t, "ord-xr").Status.Phase != v1alpha1.PhaseFailed {
			t.Fatal("dismissed while machinery was down")
		}
		if code, out := e.dismiss(t, "ord-xr", alice, nil); code != 200 {
			t.Errorf("XR gone: %d %v", code, out)
		}

		// An XR of the name labelled for another order (a later order of
		// the same name) is not this order's: it does not block.
		e.put(t, "ord-xr-old", v1alpha1.PhaseFailed, xr)
		e.mach.Set("NativeVsphereVM", "default", "vm-xr", machinery.Resource{Labels: map[string]string{v1alpha1.OrderIDKey: "ord-xr-new"}})
		if code, out := e.dismiss(t, "ord-xr-old", alice, nil); code != 200 {
			t.Errorf("XR of another order: %d %v", code, out)
		}
		e.mach.Delete("NativeVsphereVM", "default", "vm-xr")

		// A cluster without machinery cannot tell either.
		e.put(t, "ord-xr-nomach", v1alpha1.PhaseFailed, xr)
		mc := &v1alpha1.ManagementCluster{}
		ctx := context.Background()
		if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
			t.Fatal(err)
		}
		mc.Spec.Machinery = nil
		if err := e.c.Update(ctx, mc); err != nil {
			t.Fatal(err)
		}
		if code, out := e.dismiss(t, "ord-xr-nomach", alice, nil); code != http.StatusServiceUnavailable {
			t.Errorf("no machinery: %d %v", code, out)
		}
	})

	t.Run("ManagementCluster gone", func(t *testing.T) {
		e.put(t, "ord-nomc", v1alpha1.PhaseFailed, func(o *v1alpha1.Order) {})
		o := e.order(t, "ord-nomc")
		o.Spec.Placement.ManagementCluster = "gone"
		if err := e.c.Update(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if code, out := e.dismiss(t, "ord-nomc", alice, nil); code != 409 || !strings.Contains(out["error"].(string), `"gone" not found`) {
			t.Errorf("%d %v", code, out)
		}
	})
}

func TestListHidesDismissed(t *testing.T) {
	e := newDismissEnv(t)
	admin := e.token(t, "root", "platform-admin")
	e.put(t, "ord-failed", v1alpha1.PhaseFailed, nil)
	e.put(t, "ord-gone", v1alpha1.PhaseDismissed, nil)
	names := func(query string) []string {
		_, out := e.do(t, "GET", "/api/v1/orders"+query, admin, nil)
		var got []string
		for _, it := range out["items"].([]any) {
			got = append(got, it.(map[string]any)["metadata"].(map[string]any)["name"].(string))
		}
		return got
	}
	if got := names(""); len(got) != 1 || got[0] != "ord-failed" {
		t.Errorf("default: %v", got)
	}
	if got := names("?phase=Dismissed"); len(got) != 1 || got[0] != "ord-gone" {
		t.Errorf("phase=Dismissed: %v", got)
	}
	if got := names("?all=true"); len(got) != 2 {
		t.Errorf("all=true: %v", got)
	}
	if got := names("?phase=Failed&all=true"); len(got) != 1 || got[0] != "ord-failed" {
		t.Errorf("phase=Failed&all=true: %v", got)
	}
	if rec, out := e.do(t, "GET", "/api/v1/orders/ord-gone", admin, nil); rec.Code != 200 || out["status"].(map[string]any)["phase"] != "Dismissed" {
		t.Errorf("get: %d %v", rec.Code, out)
	}

	f := api.Filter{}
	d := &v1alpha1.Order{Status: v1alpha1.OrderStatus{Phase: v1alpha1.PhaseDismissed}}
	if f.Listed(d) || !f.Match(d) {
		t.Error("a watch must still see an order turning Dismissed, a list must not")
	}
}

func TestDismissConventionalBranch(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	content := "kind: NativeVsphereVM\n"
	// The commit went in, the pull request could not be opened, then the
	// order was cancelled: nothing is recorded, but the branch is its own.
	e.put(t, "ord-unrec", v1alpha1.PhaseCancelled, nil)
	e.git.Commit("vm-ord-unrec", "feat: VM\n\nOrder-Id: ord-unrec\n", map[string]*string{ordersDir + "ord-unrec.yaml": &content})
	if code, out := e.dismiss(t, "ord-unrec", alice, nil); code != 409 || fieldsOf(out)["branch:vm-ord-unrec"] == nil {
		t.Fatalf("unrecorded own branch: %d %v", code, out)
	}
	n := e.git.OpenPR("vm-ord-unrec", "main", "feat: VM")
	if code, out := e.dismiss(t, "ord-unrec", alice, nil); code != 409 || fieldsOf(out)["pullRequest:"+strconv.Itoa(n)] == nil {
		t.Fatalf("its pull request: %d %v", code, out)
	}
	e.git.ClosePR(n)
	e.git.DeleteBranch("vm-ord-unrec")
	if code, out := e.dismiss(t, "ord-unrec", alice, nil); code != 200 {
		t.Errorf("gone: %d %v", code, out)
	}

	// The teardown's delete-claim branch, derived from the XR.
	e.put(t, "ord-unrec-td", v1alpha1.PhaseFailed, func(o *v1alpha1.Order) {
		o.Status.XRRef = &v1alpha1.ObjectRef{Kind: "NativeVsphereVM", Name: "vm-td", Namespace: "default"}
	})
	o := e.order(t, "ord-unrec-td")
	o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1}
	if err := e.c.Update(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	e.git.Commit("delete-claim/vm-td", "delete\n\nOrder-Id: ord-unrec-td\n", map[string]*string{"README.md": nil})
	if code, out := e.dismiss(t, "ord-unrec-td", alice, nil); code != 409 || fieldsOf(out)["branch:delete-claim/vm-td"] == nil {
		t.Errorf("unrecorded teardown branch: %d %v", code, out)
	}
}

func TestDismissConflictOnUpdate(t *testing.T) {
	e := newDismissEnv(t)
	alice := e.token(t, "alice")
	e.put(t, "ord-race", v1alpha1.PhaseFailed, nil)
	// The order changes between the checks and the status update.
	base := e.c.(client.WithWatch)
	e.srv.Client = interceptor.NewClient(base, interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			fresh := &v1alpha1.Order{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), fresh); err != nil {
				return err
			}
			fresh.Status.Message = "moved meanwhile"
			if err := c.Status().Update(ctx, fresh); err != nil {
				return err
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	if code, out := e.dismiss(t, "ord-race", alice, nil); code != 409 || out["error"] != api.ErrChanged {
		t.Fatalf("%d %v", code, out)
	}
	if o := e.order(t, "ord-race"); o.Status.Phase != v1alpha1.PhaseFailed {
		t.Errorf("phase %s", o.Status.Phase)
	}

	// Once Dismissed, a second click with the old resourceVersion is fine.
	e.srv.Client = base
	old := e.order(t, "ord-race").ResourceVersion
	if code, out := e.dismiss(t, "ord-race", alice, map[string]any{"resourceVersion": old}); code != 200 {
		t.Fatalf("dismiss: %d %v", code, out)
	}
	if code, out := e.dismiss(t, "ord-race", alice, map[string]any{"resourceVersion": old}); code != 200 {
		t.Errorf("second click with the old resourceVersion: %d %v", code, out)
	}
}
