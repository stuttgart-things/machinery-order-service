package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/auth/authtest"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

const (
	vmAPI     = "compute.example.com/v1alpha1"
	bucketAPI = "storage.example.com/v1alpha1"
)

// catalogSetup is a service whose claim-machinery-api is the HTTP fake
// rendertest.Catalog, with three management clusters: vms, buckets
// (allowedKinds Bucket) and closed (cordoned).
func catalogSetup(t *testing.T, withAuth bool) (*setup, *rendertest.Catalog) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}).WithObjects(
		&v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "vms"}, Spec: v1alpha1.ManagementClusterSpec{Lab: "lab1"}},
		&v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "buckets"}, Spec: v1alpha1.ManagementClusterSpec{Lab: "lab1", AllowedKinds: []string{"Bucket"}}},
		&v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "closed"}, Spec: v1alpha1.ManagementClusterSpec{Cordoned: true}},
	).Build()
	cma := rendertest.NewCatalog(t)
	rc := &render.Client{BaseURL: cma.URL, HTTP: cma.Client(), RetryDelay: -1,
		// the service's own token: the catalog must never use it
		Service: func(context.Context) (string, error) { return "service-token", nil }}
	s := &setup{c: c}
	s.srv = &api.Server{Client: c, Namespace: "orders", Renderer: rc, Templates: rc, Hub: api.NewHub(), BasePath: "/orders"}
	if withAuth {
		s.issuer = authtest.NewIssuer(t)
		a, err := auth.New(auth.Config{Issuer: s.issuer.URL(), Audiences: []string{audience}, CAFile: s.issuer.CAFile, AdminRoles: []string{"platform-admin"}})
		if err != nil {
			t.Fatal(err)
		}
		s.srv.Auth = a
	}
	s.h = s.srv.Handler()
	cma.Templates["service-token"] = []map[string]any{rendertest.ClaimTemplate("service-only", vmAPI, "VM", nil)}
	return s, cma
}

func itemNames(out map[string]any) []string {
	names := []string{}
	items, _ := out["items"].([]any)
	for _, it := range items {
		names = append(names, it.(map[string]any)["metadata"].(map[string]any)["name"].(string))
	}
	return names
}

func clusterNames(item map[string]any) []string {
	names := []string{}
	cs, _ := item["managementClusters"].([]any)
	for _, c := range cs {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	return names
}

func TestTemplatesNeedAToken(t *testing.T) {
	for _, withAuth := range []bool{true, false} {
		s, cma := catalogSetup(t, withAuth)
		for _, path := range []string{"/api/v1/templates", "/api/v1/templates/service-only", "/orders/api/v1/templates"} {
			rec, _ := s.do(t, "GET", path, "", nil)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("auth %v %s: %d %s", withAuth, path, rec.Code, rec.Body)
			}
		}
		if n := cma.CallCount(); n != 0 {
			t.Errorf("auth %v: claim-machinery-api asked %d times without a token", withAuth, n)
		}
	}
}

func TestTemplatesPerToken(t *testing.T) {
	s, cma := catalogSetup(t, true)
	dev := s.token(t, "dev", "backstage-developer")
	platform := s.token(t, "pat", "platform-admin")
	devVM := rendertest.ClaimTemplate("vm", vmAPI, "VM", map[string]any{"default": "vms", "hidden": true, "fixed": true, "enum": []any{"vms"}})
	devVM["spec"].(map[string]any)["parameters"] = append(devVM["spec"].(map[string]any)["parameters"].([]any),
		map[string]any{"name": "size", "type": "string", "enum": []any{"small"}})
	cma.Templates[dev] = []map[string]any{devVM}
	cma.Templates[platform] = []map[string]any{
		rendertest.ClaimTemplate("vm", vmAPI, "VM", map[string]any{"default": "vms", "hidden": true}),
		rendertest.ClaimTemplate("bucket", bucketAPI, "Bucket", map[string]any{"default": "vms", "hidden": true}),
		// declares no XR: not on the cluster with allowedKinds
		rendertest.ClaimTemplate("undeclared", "", "", nil),
		// only the cordoned cluster would take it
		rendertest.ClaimTemplate("closed-only", vmAPI, "VM", map[string]any{"enum": []any{"closed"}}),
	}

	rec, out := s.do(t, "GET", "/api/v1/templates", dev, nil)
	if rec.Code != 200 || strings.Join(itemNames(out), ",") != "vm" {
		t.Fatalf("developer: %d %s", rec.Code, rec.Body)
	}
	item := out["items"].([]any)[0].(map[string]any)
	if strings.Join(clusterNames(item), ",") != "vms" || !strings.Contains(rec.Body.String(), `"enum":["small"]`) {
		t.Errorf("developer's template: %s", rec.Body)
	}

	rec, out = s.do(t, "GET", "/api/v1/templates", platform, nil)
	if rec.Code != 200 || strings.Join(itemNames(out), ",") != "vm,bucket,undeclared" {
		t.Fatalf("platform: %d %s", rec.Code, rec.Body)
	}
	byName := map[string][]string{}
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		byName[m["metadata"].(map[string]any)["name"].(string)] = clusterNames(m)
	}
	if strings.Join(byName["vm"], ",") != "vms" || strings.Join(byName["bucket"], ",") != "buckets,vms" || strings.Join(byName["undeclared"], ",") != "vms" {
		t.Errorf("clusters: %v", byName)
	}

	for _, call := range cma.Calls {
		if call[2] != "Bearer "+dev && call[2] != "Bearer "+platform {
			t.Errorf("claim-machinery-api asked with %q", call[2])
		}
	}

	// the detail: the caller's effective schema and the clusters
	rec, out = s.do(t, "GET", "/api/v1/templates/vm", dev, nil)
	if rec.Code != 200 || strings.Join(clusterNames(out), ",") != "vms" || !strings.Contains(rec.Body.String(), `"enum":["small"]`) {
		t.Errorf("detail: %d %s", rec.Code, rec.Body)
	}
	// served by claim-machinery-api, but no cluster takes it: 404 as in the list
	rec, _ = s.do(t, "GET", "/api/v1/templates/closed-only", platform, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("closed-only: %d %s", rec.Code, rec.Body)
	}
	// not the developer's: claim-machinery-api serves the detail with
	// mayOrder false, the catalog answers 404 as for the list
	rec, out = s.do(t, "GET", "/api/v1/templates/bucket", dev, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(out["error"].(string), "you may not order it") {
		t.Errorf("other's template: %d %s", rec.Code, rec.Body)
	}
	// unknown: claim-machinery-api's 404 as it is
	rec, out = s.do(t, "GET", "/api/v1/templates/nope", dev, nil)
	if rec.Code != http.StatusNotFound || out["error"] != "template not found" {
		t.Errorf("unknown template: %d %s", rec.Code, rec.Body)
	}
	cma.Refuse["bucket"] = http.StatusForbidden
	rec, out = s.do(t, "GET", "/api/v1/templates/bucket", dev, nil)
	if rec.Code != http.StatusForbidden || out["error"] != "refused: bucket" {
		t.Errorf("refused: %d %s", rec.Code, rec.Body)
	}
}

func TestTemplatesUpstreamTrouble(t *testing.T) {
	s, cma := catalogSetup(t, false)
	for _, c := range []struct{ upstream, want int }{{401, 401}, {503, 503}, {500, 502}, {504, 502}} {
		cma.Status = c.upstream
		rec, _ := s.do(t, "GET", "/api/v1/templates", "some-token", nil)
		if rec.Code != c.want {
			t.Errorf("list, upstream %d: %d %s", c.upstream, rec.Code, rec.Body)
		}
		rec, _ = s.do(t, "GET", "/api/v1/templates/x", "some-token", nil)
		if rec.Code != c.want {
			t.Errorf("detail, upstream %d: %d %s", c.upstream, rec.Code, rec.Body)
		}
	}
	cma.Status = 0
	cma.Close()
	rec, _ := s.do(t, "GET", "/api/v1/templates", "some-token", nil)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("no answer: %d %s", rec.Code, rec.Body)
	}
}

func TestTemplatesOff(t *testing.T) {
	s := newSetup(t, false)
	rec, _ := s.do(t, "GET", "/api/v1/templates", "some-token", nil)
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("%d", rec.Code)
	}
}

// A profile's refusal at the order (400 with fields) reaches the client as
// claim-machinery-api wrote it.
func TestOrderFieldErrorsPassThrough(t *testing.T) {
	s, cma := catalogSetup(t, false)
	cma.OrderStatus = http.StatusBadRequest
	cma.OrderBody = map[string]any{"error": "invalid parameters", "fields": map[string]any{
		"size": "not allowed for your role (allowed: small, medium)", "cpu": "not a parameter of this template"}}
	rec, out := s.do(t, "POST", "/api/v1/orders", "dev-token", map[string]any{
		"template": "vm", "managementCluster": "vms", "parameters": map[string]any{"name": "x", "size": "large", "cpu": 32}})
	f, _ := out["fields"].(map[string]any)
	if rec.Code != 400 || out["error"] != "invalid parameters" || len(f) != 2 ||
		f["size"] != "not allowed for your role (allowed: small, medium)" || f["cpu"] != "not a parameter of this template" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if last := cma.Calls[len(cma.Calls)-1]; last[2] != "Bearer dev-token" {
		t.Errorf("order sent with %q", last[2])
	}
}
