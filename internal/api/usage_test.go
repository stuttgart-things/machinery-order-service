package api_test

import (
	"context"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// GET /api/v1/orders/{id}/usage (#72): visible as the order, 404 until it
// has a text, JSON or the Markdown alone.
func TestUsageEndpoint(t *testing.T) {
	s := newSetup(t, true)
	alice := s.token(t, "alice")
	dave := s.token(t, "dave")
	rec, out := s.do(t, "POST", "/api/v1/orders", alice, map[string]any{
		"template": "native-vm-labda-vsphere", "managementCluster": "machinery", "parameters": map[string]any{"name": "u"},
	})
	if rec.Code != 201 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	id := out["metadata"].(map[string]any)["name"].(string)
	path := "/api/v1/orders/" + id + "/usage"

	if rec, out := s.do(t, "GET", path, alice, nil); rec.Code != 404 || out["error"] == nil {
		t.Fatalf("before Ready: %d %v", rec.Code, out)
	}

	ctx := context.Background()
	o := &v1alpha1.Order{}
	if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	o.Status.Phase = v1alpha1.PhaseReady
	o.Status.Usage = &v1alpha1.UsageStatus{Text: "**VM** `u-vm`", RenderedAt: metav1.Now()}
	if err := s.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}

	if rec, out := s.do(t, "GET", path, alice, nil); rec.Code != 200 || out["text"] != "**VM** `u-vm`" || out["renderedAt"] == nil {
		t.Fatalf("json: %d %v", rec.Code, out)
	}
	if rec, _ := s.do(t, "GET", path, dave, nil); rec.Code != 404 {
		t.Fatalf("someone else's order: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+alice)
	req.Header.Set("Accept", "text/markdown")
	md := httptest.NewRecorder()
	s.h.ServeHTTP(md, req)
	if md.Code != 200 || md.Body.String() != "**VM** `u-vm`" || md.Header().Get("Content-Type") != "text/markdown; charset=utf-8" {
		t.Fatalf("markdown: %d %q %q", md.Code, md.Body, md.Header().Get("Content-Type"))
	}
}
