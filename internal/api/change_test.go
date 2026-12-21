package api_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
	setStatus(func(o *v1alpha1.Order) {
		o.Status.Phase = v1alpha1.PhaseReady
		o.Status.XRRef = &v1alpha1.ObjectRef{Kind: "NativeVsphereVM", Name: "ch-vm", Namespace: "default"}
	})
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

	for _, bad := range []map[string]any{
		{"parameters": map[string]any{"size": "large"}, "reboot": "later"},
		{"parameters": map[string]any{"size": "large"}, "reboot": "at"},
		{"parameters": map[string]any{"size": "large"}, "reboot": "at", "rebootAt": time.Now().Add(-time.Hour).Format(time.RFC3339)},
		{"parameters": map[string]any{"size": "large"}, "reboot": "now", "rebootAt": time.Now().Format(time.RFC3339)},
	} {
		if code, out := change(alice, bad); code != 400 {
			t.Errorf("reboot %v: %d %v", bad, code, out)
		}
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
	// a VM: the resize run's window, evening by default
	if run, _ := ch["run"].(map[string]any); run == nil || run["reboot"] != "evening" || run["notBefore"] == nil || run["expires"] == nil {
		t.Errorf("spec.change.run %v", ch["run"])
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
	at := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Minute)
	code, out = change(alice, map[string]any{"parameters": map[string]any{"size": "medium"}, "reboot": "at", "rebootAt": at.Format(time.RFC3339)})
	if code != 202 {
		t.Fatalf("again: %d %v", code, out)
	}
	spec = out["spec"].(map[string]any)
	if run := spec["change"].(map[string]any)["run"].(map[string]any); run["reboot"] != "at" || run["notBefore"] != at.Format(time.RFC3339) {
		t.Errorf("reboot at: %v", run)
	}
	if spec["change"].(map[string]any)["attempt"] != float64(2) || len(spec["revisions"].([]any)) != 2 {
		t.Errorf("second change %v", spec["change"])
	}
}

// TestChangeRules: auto-merge and approval of a change need rules with
// actions: [change] (#67, docs/adr/0009-change-an-order.md).
func TestChangeRules(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	s.renderer.Changeable = map[string]bool{"size": true}
	s.renderer.AddTemplate("sized-vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, sizedVM)
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	carol := s.token(t, "carol", "backstage-team-ai-personas")
	// pe sees the orders through the owner group and approves as platform
	pe := s.token(t, "pe", "backstage-team-platform", "backstage-team-ai-personas")
	errOf := func(out map[string]any) string { s, _ := out["error"].(string); return s }
	get := func(id string) *v1alpha1.Order {
		t.Helper()
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	ready := func(name string) string {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders", alice, map[string]any{
			"template": "sized-vm", "managementCluster": "machinery",
			"parameters": map[string]any{"name": name, "size": "small", "owner": "group:default/ai-personas"},
		})
		if rec.Code != 201 {
			t.Fatalf("order: %d %v", rec.Code, out)
		}
		id := out["metadata"].(map[string]any)["name"].(string)
		o := get(id)
		o.Status.Phase = v1alpha1.PhaseReady
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		return id
	}
	updateMC := func(f func(mc *v1alpha1.ManagementCluster)) {
		t.Helper()
		mc := &v1alpha1.ManagementCluster{}
		if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
			t.Fatal(err)
		}
		f(mc)
		if err := s.c.Update(ctx, mc); err != nil {
			t.Fatal(err)
		}
	}
	call := func(token, id, what string, body map[string]any) (int, map[string]any) {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders/"+id+"/"+what, token, body)
		return rec.Code, out
	}
	auto := map[string]any{"parameters": map[string]any{"size": "medium"}, "autoMerge": true}

	// Auto-merge: the setup's rule "personas" covers orders only.
	id := ready("am1")
	if code, out := call(alice, id, "change", auto); code != 403 || !strings.Contains(errOf(out), "personas: not for changes") {
		t.Errorf("rule without change: %d %v", code, out)
	}
	updateMC(func(mc *v1alpha1.ManagementCluster) {
		mc.Spec.AutoMerge.Rules = append(mc.Spec.AutoMerge.Rules, v1alpha1.AutoMergeRule{
			Name: "resize", Groups: []string{"group:default/ai-personas"}, Templates: []string{"sized-vm"},
			Parameters: map[string][]string{"size": {"small", "medium"}}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange},
		})
	})
	// The rule must cover the order as it is after the change.
	if code, out := call(alice, id, "change", map[string]any{"parameters": map[string]any{"size": "large"}, "autoMerge": true}); code != 403 ||
		!strings.Contains(errOf(out), "size") {
		t.Errorf("large outside the rule: %d %v", code, out)
	}
	// Only the orderer asks for auto-merge.
	if code, out := call(carol, id, "change", auto); code != 403 || !strings.Contains(errOf(out), "only for the orderer") {
		t.Errorf("teammate auto-merge: %d %v", code, out)
	}
	if o := get(id); o.Spec.Change != nil {
		t.Fatalf("a refused change was stored: %+v", o.Spec.Change)
	}
	if code, out := call(alice, id, "change", auto); code != 202 {
		t.Fatalf("auto-merge change: %d %v", code, out)
	}
	if am := get(id).Spec.Change.AutoMerge; am == nil || am.Rule != "resize" || am.ExpiresAt != nil {
		t.Errorf("spec.change.autoMerge %+v", am)
	}

	// Approval: a rule with actions: [change].
	updateMC(func(mc *v1alpha1.ManagementCluster) {
		mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
			{Name: "orders", Groups: []string{"group:default/platform"}},
		}}
	})
	id2 := ready("ap1")
	if code, out := call(carol, id2, "change", map[string]any{"parameters": map[string]any{"size": "large"}}); code != 202 {
		t.Fatalf("change: %d %v", code, out)
	}
	o := get(id2)
	o.Status.Phase = v1alpha1.PhaseChangePROpen
	o.Status.Change = &v1alpha1.ChangeStatus{Attempt: 1, FromPhase: v1alpha1.PhaseReady, Delivery: &v1alpha1.DeliveryStatus{
		CommitSHA: "c0ffee", PullRequest: &v1alpha1.PullRequest{Number: 5, State: "open"},
	}}
	if err := s.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	if code, out := call(pe, id2, "approve", nil); code != 403 || !strings.Contains(errOf(out), "actions: [change]") {
		t.Errorf("no change rule: %d %v", code, out)
	}
	updateMC(func(mc *v1alpha1.ManagementCluster) {
		mc.Spec.Approval.Rules = append(mc.Spec.Approval.Rules, v1alpha1.ApprovalRule{
			Name: "changes", Groups: []string{"group:default/platform", "group:default/ai-personas"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange},
		})
	})
	// Neither whoever asked for the change nor the orderer approves it.
	if code, out := call(carol, id2, "approve", nil); code != 403 || !strings.Contains(errOf(out), "you asked for this change") {
		t.Errorf("requester approves: %d %v", code, out)
	}
	if code, out := call(alice, id2, "approve", nil); code != 403 || !strings.Contains(errOf(out), "you placed this order") {
		t.Errorf("orderer approves: %d %v", code, out)
	}
	rec, out := s.do(t, "GET", "/api/v1/orders?approvable=true", pe, nil)
	if items, _ := out["items"].([]any); rec.Code != 200 || len(items) != 1 {
		t.Errorf("pe approvable: %d %v", rec.Code, out)
	}
	if code, out := call(pe, id2, "approve", map[string]any{"comment": "ok"}); code != 202 {
		t.Fatalf("approve: %d %v", code, out)
	}
	o = get(id2)
	if o.Spec.Decision != nil {
		t.Errorf("the order's own decision was set: %+v", o.Spec.Decision)
	}
	if d := o.Spec.Change.Decision; d == nil || d.Decision != v1alpha1.DecisionApproved || d.By != "user:default/pe" || d.Rule != "changes" || d.CommitSHA != "c0ffee" {
		t.Errorf("change decision %+v", d)
	}
	if code, out := call(pe, id2, "approve", nil); code != 409 || !strings.Contains(errOf(out), "change was approved by user:default/pe already") {
		t.Errorf("twice: %d %v", code, out)
	}
	// Whoever asked for it may withdraw it (reject), also after the approval.
	if code, out := call(carol, id2, "reject", map[string]any{"reason": "not needed"}); code != 202 {
		t.Fatalf("requester rejects: %d %v", code, out)
	}
	if d := get(id2).Spec.Change.Decision; d.Decision != v1alpha1.DecisionRejected || d.By != "user:default/carol" {
		t.Errorf("rejected %+v", d)
	}
	// A change that is over: 409.
	o = get(id2)
	o.Status.Change.Outcome = v1alpha1.ChangeWithdrawn
	_ = s.c.Status().Update(ctx, o)
	if code, out := call(pe, id2, "reject", map[string]any{"reason": "x"}); code != 409 || !strings.Contains(errOf(out), "not open") {
		t.Errorf("closed change: %d %v", code, out)
	}
}
