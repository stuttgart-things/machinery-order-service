package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/auth/authtest"
	"github.com/stuttgart-things/machinery-order-service/internal/clusterhealth"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

// The template rendertest renders: a NativeVsphereVM.
var placedXR = &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}

func pmc(name string, mut func(*v1alpha1.ManagementCluster)) *v1alpha1.ManagementCluster {
	m := &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if mut != nil {
		mut(m)
	}
	return m
}

func priority(p int32) func(*v1alpha1.ManagementCluster) {
	return func(m *v1alpha1.ManagementCluster) { m.Spec.PlacementPriority = p }
}

func notReady(m *v1alpha1.ManagementCluster) {
	now := metav1.Now()
	m.Status.CheckedAt = &now
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: clusterhealth.Ready, Status: metav1.ConditionFalse, Reason: "FluxNotReady", Message: "flux is down"})
}

// placementSetup is a service with auth (admin role platform-admin), the
// rendertest renderer (declared XR NativeVsphereVM) and the clusters mcs.
func placementSetup(t *testing.T, mcs ...*v1alpha1.ManagementCluster) *setup {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	objs := make([]client.Object, 0, len(mcs))
	for _, m := range mcs {
		objs = append(objs, m)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}).WithObjects(objs...).Build()
	s := &setup{c: c, renderer: &rendertest.Fake{XR: placedXR}}
	s.srv = &api.Server{Client: c, Namespace: "orders", Renderer: s.renderer, Hub: api.NewHub()}
	s.issuer = authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: s.issuer.URL(), Audiences: []string{audience}, CAFile: s.issuer.CAFile, AdminRoles: []string{"platform-admin"}})
	if err != nil {
		t.Fatal(err)
	}
	s.srv.Auth = a
	s.h = s.srv.Handler()
	return s
}

// order places an order of the VM template on cluster ("" = let the service
// place it) and returns the status, the body and the Order when created.
func (s *setup) order(t *testing.T, token, cluster, name string) (int, map[string]any, *v1alpha1.Order) {
	t.Helper()
	body := map[string]any{"template": "vm", "parameters": map[string]any{"name": name}}
	if cluster != "" {
		body["managementCluster"] = cluster
	}
	rec, out := s.do(t, "POST", "/api/v1/orders", token, body)
	if rec.Code != http.StatusCreated {
		return rec.Code, out, nil
	}
	o := &v1alpha1.Order{}
	if err := s.c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: out["metadata"].(map[string]any)["name"].(string)}, o); err != nil {
		t.Fatal(err)
	}
	return rec.Code, out, o
}

func TestPlacementOneCandidate(t *testing.T) {
	s := placementSetup(t, pmc("cluster-a", nil))
	dev := s.token(t, "dev", "backstage-developer")
	code, out, o := s.order(t, dev, "", "one")
	if code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	if o.Spec.Placement.ManagementCluster != "cluster-a" || o.Spec.Placement.PlacedBy != v1alpha1.PlacedByService {
		t.Errorf("placement %+v", o.Spec.Placement)
	}
	st := out["status"].(map[string]any)
	if msg, _ := st["message"].(string); msg != api.PlacedMessage("cluster-a") || !strings.Contains(msg, "placed by the service on cluster-a") {
		t.Errorf("status message %q", msg)
	}
	h := st["history"].([]any)[0].(map[string]any)
	if !strings.Contains(h["message"].(string), "placed by the service") {
		t.Errorf("timeline: %v", h)
	}
	// the rendered order goes to the chosen cluster
	if !strings.Contains(o.Spec.Rendered.Files[0].Content, "management-cluster: cluster-a") {
		t.Errorf("rendered for another cluster: %s", o.Spec.Rendered.Files[0].Content)
	}
	// named explicitly: no placedBy, the plain message
	code, out, o = s.order(t, dev, "cluster-a", "two")
	if code != http.StatusCreated || o.Spec.Placement.PlacedBy != "" || out["status"].(map[string]any)["message"] != api.AcceptedMessage {
		t.Errorf("explicit: %d %v", code, out)
	}
}

func TestPlacementPriorityThenName(t *testing.T) {
	s := placementSetup(t,
		pmc("cluster-a", nil),
		pmc("cluster-c", priority(5)),
		pmc("cluster-b", priority(5)),
		pmc("cluster-d", priority(-1)),
	)
	dev := s.token(t, "dev", "backstage-developer")
	if code, out, o := s.order(t, dev, "", "prio"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "cluster-b" {
		t.Fatalf("highest priority, then name: %d %v", code, out)
	}

	s = placementSetup(t, pmc("cluster-b", nil), pmc("cluster-a", nil))
	dev = s.token(t, "dev", "backstage-developer")
	if code, out, o := s.order(t, dev, "", "name"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "cluster-a" {
		t.Fatalf("same priority: by name: %d %v", code, out)
	}
}

func TestPlacementNoCandidate(t *testing.T) {
	s := placementSetup(t,
		pmc("buckets", func(m *v1alpha1.ManagementCluster) { m.Spec.AllowedKinds = []string{"MinioBucket"} }),
		pmc("cordoned", func(m *v1alpha1.ManagementCluster) { m.Spec.Cordoned = true }),
		pmc("staging", func(m *v1alpha1.ManagementCluster) { m.Spec.OrderRoles = []string{"order-staging"} }),
	)
	dev := s.token(t, "dev", "backstage-developer")
	code, out, _ := s.order(t, dev, "", "none")
	want := "no management cluster accepts NativeVsphereVM for your roles"
	if code != http.StatusConflict || out["error"] != want {
		t.Errorf("%d %v", code, out)
	}
	if f, _ := out["fields"].(map[string]any); f["managementCluster"] != want {
		t.Errorf("fields: %v", out["fields"])
	}
	var list v1alpha1.OrderList
	_ = s.c.List(context.Background(), &list)
	if len(list.Items) != 0 {
		t.Errorf("an order was created: %d", len(list.Items))
	}
}

func TestPlacementSkipsCordonedNotReadyAndKinds(t *testing.T) {
	s := placementSetup(t,
		pmc("cordoned", func(m *v1alpha1.ManagementCluster) { m.Spec.Cordoned = true; m.Spec.PlacementPriority = 30 }),
		pmc("down", func(m *v1alpha1.ManagementCluster) { notReady(m); m.Spec.PlacementPriority = 20 }),
		pmc("buckets", func(m *v1alpha1.ManagementCluster) {
			m.Spec.AllowedKinds = []string{"MinioBucket"}
			m.Spec.PlacementPriority = 10
		}),
		pmc("vms", func(m *v1alpha1.ManagementCluster) { m.Spec.AllowedKinds = []string{"NativeVsphereVM"} }),
	)
	dev := s.token(t, "dev", "backstage-developer")
	if code, out, o := s.order(t, dev, "", "skip"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "vms" {
		t.Fatalf("%d %v", code, out)
	}

	// only a cluster that is not ready: 409 that says so
	s = placementSetup(t, pmc("down", notReady))
	dev = s.token(t, "dev", "backstage-developer")
	code, out, _ := s.order(t, dev, "", "down")
	if msg, _ := out["error"].(string); code != http.StatusConflict || !strings.Contains(msg, "no management cluster accepts NativeVsphereVM") || !strings.Contains(msg, "not ready: down") {
		t.Errorf("%d %v", code, out)
	}
}

func TestPlacementOrderRoles(t *testing.T) {
	s := placementSetup(t,
		pmc("staging", func(m *v1alpha1.ManagementCluster) {
			m.Spec.OrderRoles = []string{"order-staging"}
			m.Spec.PlacementPriority = 10
		}),
		pmc("platform-only", func(m *v1alpha1.ManagementCluster) {
			m.Spec.OrderRoles = []string{"platform-admin"}
			m.Spec.PlacementPriority = 20
		}),
		pmc("production", nil),
	)
	dev := s.token(t, "dev", "backstage-developer")
	tester := s.token(t, "tester", "backstage-developer", "order-staging")
	admin := s.token(t, "admin", "platform-admin")

	// closed clusters are skipped; a cluster without orderRoles is open
	if code, out, o := s.order(t, dev, "", "dev"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "production" {
		t.Errorf("dev placed: %d %v", code, out)
	}
	// named explicitly: refused when closed to the caller
	code, out, _ := s.order(t, dev, "staging", "dev-staging")
	if msg, _ := out["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "staging takes orders only from the roles order-staging") {
		t.Errorf("dev on staging: %d %v", code, out)
	}
	// named explicitly and open to the caller: accepted, not placed
	if code, out, o := s.order(t, tester, "staging", "tester-staging"); code != http.StatusCreated || o.Spec.Placement.PlacedBy != "" {
		t.Errorf("tester on staging: %d %v", code, out)
	}
	if code, out, o := s.order(t, tester, "production", "tester-production"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "production" {
		t.Errorf("tester on production: %d %v", code, out)
	}
	// placed: the open cluster with the highest priority
	if code, out, o := s.order(t, tester, "", "tester"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "staging" {
		t.Errorf("tester placed: %d %v", code, out)
	}
	// admins: every cluster is open
	if code, out, o := s.order(t, admin, "", "admin"); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != "platform-only" {
		t.Errorf("admin placed: %d %v", code, out)
	}
	for _, cluster := range []string{"staging", "production", "platform-only"} {
		if code, out, o := s.order(t, admin, cluster, "admin-"+cluster); code != http.StatusCreated || o.Spec.Placement.ManagementCluster != cluster || o.Spec.Placement.PlacedBy != "" {
			t.Errorf("admin on %s: %d %v", cluster, code, out)
		}
	}

	// the cluster list tells each caller what is open to it
	open := func(token string) map[string]any {
		rec, out := s.do(t, "GET", "/api/v1/management-clusters", token, nil)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		m := map[string]any{}
		for _, it := range out["items"].([]any) {
			c := it.(map[string]any)
			m[c["name"].(string)] = c["open"]
		}
		return m
	}
	if m := open(dev); m["staging"] != false || m["platform-only"] != false || m["production"] != true {
		t.Errorf("dev: %v", m)
	}
	if m := open(tester); m["staging"] != true || m["platform-only"] != false || m["production"] != true {
		t.Errorf("tester: %v", m)
	}
	if m := open(admin); m["staging"] != true || m["platform-only"] != true || m["production"] != true {
		t.Errorf("admin: %v", m)
	}
	rec, out := s.do(t, "GET", "/api/v1/management-clusters", dev, nil)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	for _, it := range out["items"].([]any) {
		c := it.(map[string]any)
		if c["name"] == "staging" {
			roles, _ := c["orderRoles"].([]any)
			if len(roles) != 1 || roles[0] != "order-staging" || c["placementPriority"] != float64(10) {
				t.Errorf("staging: %v", c)
			}
		}
	}
	// an unknown cluster lists only the open ones as valid
	_, out, _ = s.order(t, dev, "nope", "x")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "valid: production") || strings.Contains(msg, "staging") {
		t.Errorf("unknown cluster: %v", out)
	}
}

func TestPlacementWithoutAuth(t *testing.T) {
	// auth off: everyone is an admin, the service places as for one
	s := newSetup(t, false)
	s.renderer.XR = placedXR
	rec, out := s.do(t, "POST", "/api/v1/orders", "", map[string]any{"template": "vm", "parameters": map[string]any{"name": "x"}})
	if rec.Code != http.StatusCreated || out["spec"].(map[string]any)["placement"].(map[string]any)["managementCluster"] != "machinery" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// The template catalog tells each caller where the service would place an
// order (placement) and lists only the clusters open to it.
func TestTemplatePlacement(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}).WithObjects(
		pmc("production", priority(1)),
		pmc("cluster-b", nil),
		pmc("staging", func(m *v1alpha1.ManagementCluster) {
			m.Spec.OrderRoles = []string{"order-staging"}
			m.Spec.PlacementPriority = 10
		}),
		pmc("buckets", func(m *v1alpha1.ManagementCluster) { m.Spec.AllowedKinds = []string{"Bucket"}; notReady(m) }),
	).Build()
	cma := rendertest.NewCatalog(t)
	rc := &render.Client{BaseURL: cma.URL, HTTP: cma.Client(), RetryDelay: -1}
	s := &setup{c: c}
	s.srv = &api.Server{Client: c, Namespace: "orders", Renderer: rc, Templates: rc, Hub: api.NewHub()}
	s.issuer = authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: s.issuer.URL(), Audiences: []string{audience}, CAFile: s.issuer.CAFile, AdminRoles: []string{"platform-admin"}})
	if err != nil {
		t.Fatal(err)
	}
	s.srv.Auth = a
	s.h = s.srv.Handler()
	dev := s.token(t, "dev", "backstage-developer")
	tester := s.token(t, "tester", "backstage-developer", "order-staging")
	for _, tok := range []string{dev, tester} {
		cma.Templates[tok] = []map[string]any{
			rendertest.ClaimTemplate("vm", vmAPI, "VM", nil),
			rendertest.ClaimTemplate("bucket", bucketAPI, "Bucket", map[string]any{"enum": []any{"buckets"}}),
		}
	}
	placement := func(m map[string]any) (string, string) {
		p, _ := m["placement"].(map[string]any)
		mc, _ := p["managementCluster"].(string)
		why, _ := p["reason"].(string)
		return mc, why
	}

	rec, out := s.do(t, "GET", "/api/v1/templates/vm", dev, nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := strings.Join(clusterNames(out), ","); got != "cluster-b,production" {
		t.Errorf("dev's clusters: %s", got)
	}
	if mc, why := placement(out); mc != "production" || !strings.Contains(why, "placementPriority 1, the highest of 2 ready management clusters that take VM for you") {
		t.Errorf("dev's placement: %q %q", mc, why)
	}

	rec, out = s.do(t, "GET", "/api/v1/templates/vm", tester, nil)
	if rec.Code != 200 || strings.Join(clusterNames(out), ",") != "cluster-b,production,staging" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if mc, _ := placement(out); mc != "staging" {
		t.Errorf("tester's placement: %q", mc)
	}

	// listed, but the one cluster is not ready: no placement, a reason
	rec, out = s.do(t, "GET", "/api/v1/templates", dev, nil)
	if rec.Code != 200 || strings.Join(itemNames(out), ",") != "vm,bucket" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	bucket := out["items"].([]any)[1].(map[string]any)
	if mc, why := placement(bucket); mc != "" || why != "no management cluster accepts Bucket for your roles (not ready: buckets)" {
		t.Errorf("bucket placement: %q %q", mc, why)
	}
	if _, ok := bucket["placement"].(map[string]any)["managementCluster"]; ok {
		t.Error("managementCluster set without a choice")
	}
}
