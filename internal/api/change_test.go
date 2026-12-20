package api_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// sizedVM renders a VM with its size in spec.vm.size.
func sizedVM(p map[string]any) string {
	s := func(k, def string) string {
		if v, ok := p[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	return fmt.Sprintf(`apiVersion: resources.stuttgart-things.com/v1alpha1
kind: NativeVsphereVM
metadata:
  name: %[1]s-vm
  namespace: default
  labels:
    stuttgart-things.com/order-id: %[2]s
  annotations:
    stuttgart-things.com/source-path: %[3]s
    stuttgart-things.com/order-id: %[2]s
spec:
  vm:
    name: %[1]s
    size: %[4]s
`, s("name", "demo"), s("order_id", ""), s("source_path", ""), s("size", "medium"))
}

func TestChange(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	s.renderer.Changeable = map[string]bool{"size": true}
	s.renderer.AddTemplate("sized-vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, sizedVM)
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	carol := s.token(t, "carol", "backstage-team-ai-personas")
	dave := s.token(t, "dave", "backstage-team-other")
	rec, out := s.do(t, "POST", "/api/v1/orders", alice, map[string]any{
		"template": "sized-vm", "managementCluster": "machinery",
		"parameters": map[string]any{"name": "ch", "size": "small", "owner": "group:default/ai-personas"},
	})
	if rec.Code != 201 {
		t.Fatalf("order: %d %v", rec.Code, out)
	}
	id := out["metadata"].(map[string]any)["name"].(string)
	change := func(token string, body map[string]any) (int, map[string]any) {
		rec, out := s.do(t, "POST", "/api/v1/orders/"+id+"/change", token, body)
		return rec.Code, out
	}
	setStatus := func(f func(o *v1alpha1.Order)) {
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		f(o)
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	large := map[string]any{"parameters": map[string]any{"size": "large"}, "reason": "more"}

	if code, out := change(alice, large); code != 409 || !strings.Contains(out["error"].(string), "only a Ready order") {
		t.Errorf("before Ready: %d %v", code, out)
	}
	setStatus(func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseReady })
	if code, _ := change(dave, large); code != 404 {
		t.Errorf("a stranger: %d, want 404", code)
	}
	if code, out := change(alice, map[string]any{"parameters": map[string]any{"name": "other"}}); code != 400 || !strings.Contains(out["error"].(string), "name cannot be changed (changeable: size)") {
		t.Errorf("unchangeable: %d %v", code, out)
	}
	if code, out := change(alice, map[string]any{"parameters": map[string]any{"size": "small"}}); code != 400 || !strings.Contains(out["error"].(string), "already") {
		t.Errorf("same value: %d %v", code, out)
	}
	if code, out := change(alice, map[string]any{}); code != 400 {
		t.Errorf("no parameters: %d %v", code, out)
	}

	// A teammate (owner group) may change it.
	code, out := change(carol, large)
	if code != 202 {
		t.Fatalf("teammate: %d %v", code, out)
	}
	spec := out["spec"].(map[string]any)
	ch := spec["change"].(map[string]any)
	if ch["attempt"] != float64(1) || ch["requestedBy"] != "user:default/carol" || ch["reason"] != "more" {
		t.Errorf("spec.change %v", ch)
	}
	revs := spec["revisions"].([]any)
	rd := revs[0].(map[string]any)["rendered"].(map[string]any)
	content := rd["files"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(content, "size: large") || rd["parameters"].(map[string]any)["owner"] != "group:default/ai-personas" {
		t.Errorf("revision %v", rd)
	}
	if code, out := change(alice, large); code != 409 || !strings.Contains(out["error"].(string), "change of the order is running") {
		t.Errorf("while running: %d %v", code, out)
	}
	if code, out := s.do(t, "POST", "/api/v1/orders/"+id+"/teardown", alice, nil); code.Code != 409 || !strings.Contains(out["error"].(string), "change of the order is running") {
		t.Errorf("teardown while a change runs: %d %v", code.Code, out)
	}

	// Withdrawn: attempt 2 starts from what is in git (spec.rendered).
	setStatus(func(o *v1alpha1.Order) {
		o.Status.Change = &v1alpha1.ChangeStatus{Attempt: 1, Outcome: v1alpha1.ChangeWithdrawn}
	})
	code, out = change(alice, map[string]any{"parameters": map[string]any{"size": "medium"}})
	if code != 202 {
		t.Fatalf("again: %d %v", code, out)
	}
	spec = out["spec"].(map[string]any)
	if spec["change"].(map[string]any)["attempt"] != float64(2) || len(spec["revisions"].([]any)) != 2 {
		t.Errorf("second change %v", spec["change"])
	}
}
