package api_test

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// TestCapacity: the intake refuses what can never fit, a size without a
// demand and, with whenFull reject, what does not fit now; an order that
// has to wait is accepted. A change that takes more does not queue.
func TestCapacity(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	s.renderer.Changeable = map[string]bool{"size": true}
	s.renderer.AddTemplate("sized-vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, sizedVM)
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	mem := func(v string) v1alpha1.Resources { return v1alpha1.Resources{"memory": resource.MustParse(v)} }
	setPool := func(whenFull string) {
		mc := &v1alpha1.ManagementCluster{}
		if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
			t.Fatal(err)
		}
		mc.Spec.Capacity = &v1alpha1.Capacity{Pools: []v1alpha1.CapacityPool{{
			Name: "p", Match: v1alpha1.CapacityMatch{Templates: []string{"sized-vm"}}, Total: mem("8Gi"), WhenFull: whenFull,
			Demand: v1alpha1.CapacityDemand{Parameter: "size", Values: map[string]v1alpha1.Resources{
				"small": mem("4Gi"), "large": mem("8Gi"), "huge": mem("16Gi")}},
		}}}
		if err := s.c.Update(ctx, mc); err != nil {
			t.Fatal(err)
		}
	}
	setPool("wait")
	order := func(name, size string) (int, map[string]any) {
		rec, out := s.do(t, "POST", "/api/v1/orders", alice, map[string]any{
			"template": "sized-vm", "managementCluster": "machinery",
			"parameters": map[string]any{"name": name, "size": size, "owner": "group:default/ai-personas"},
		})
		return rec.Code, out
	}
	setStatus := func(id string, f func(o *v1alpha1.Order)) {
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		f(o)
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(name, size, want string) {
		t.Helper()
		var before, after v1alpha1.OrderList
		_ = s.c.List(ctx, &before)
		code, out := order(name, size)
		_ = s.c.List(ctx, &after)
		if msg, _ := out["error"].(string); code != 409 || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %v, want 409 %q", name, code, out, want)
		}
		if len(after.Items) != len(before.Items) {
			t.Errorf("%s: refused, but an Order exists", name)
		}
	}
	refused("huge", "huge", "larger than capacity pool p: memory 16Gi of 8Gi")
	refused("odd", "medium", "no demand for size=medium")

	code, out := order("one", "small")
	if code != 201 {
		t.Fatalf("one: %d %v", code, out)
	}
	one := out["metadata"].(map[string]any)["name"].(string)
	xr := &v1alpha1.ObjectRef{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM", Name: "one-vm", Namespace: "default"}
	setStatus(one, func(o *v1alpha1.Order) {
		o.Status.Phase, o.Status.XRRef = v1alpha1.PhaseReady, xr
		o.Status.Delivery = &v1alpha1.DeliveryStatus{MergeSHA: "abc"}
	})
	code, out = order("two", "large")
	if code != 201 {
		t.Fatalf("an order that has to wait: %d %v", code, out)
	}
	two := out["metadata"].(map[string]any)["name"].(string)
	now := metav1.Now()
	setStatus(two, func(o *v1alpha1.Order) {
		o.Status.Phase = v1alpha1.PhaseWaitingForCapacity
		o.Status.Capacity = &v1alpha1.CapacityStatus{Pool: "p", WaitingSince: &now, Position: 1}
	})

	rec, out := s.do(t, "GET", "/api/v1/management-clusters", alice, nil)
	if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(strings.ReplaceAll(body, " ", ""), `"free":{"memory":"4Gi"}`) || !strings.Contains(strings.ReplaceAll(body, " ", ""), `"waiting":1`) {
		t.Errorf("clusters: %d %v %s", rec.Code, out, body)
	}

	rec, out = s.do(t, "POST", "/api/v1/orders/"+one+"/change", alice, map[string]any{"parameters": map[string]any{"size": "large"}, "reason": "more"})
	if msg, _ := out["error"].(string); rec.Code != 409 || !strings.Contains(msg, "change refused: capacity pool p: other orders wait") {
		t.Errorf("change past a waiting order: %d %v", rec.Code, out)
	}
	setStatus(two, func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseReady })
	rec, out = s.do(t, "POST", "/api/v1/orders/"+one+"/change", alice, map[string]any{"parameters": map[string]any{"size": "large"}, "reason": "more"})
	if msg, _ := out["error"].(string); rec.Code != 409 || !strings.Contains(msg, "change refused: no capacity in pool p") {
		t.Errorf("change in a full pool: %d %v", rec.Code, out)
	}
	setPool("reject")
	refused("three", "small", "no capacity in pool p: needs memory 4Gi (0 free)")
}
