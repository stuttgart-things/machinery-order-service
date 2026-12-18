package api_test

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// TestApproveReject: approve and reject through the API
// (docs/adr/0007-approval.md).
func TestApproveReject(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	// alice is in the platform group herself: she still may not approve
	// what she ordered.
	alice := s.token(t, "alice", "backstage-team-platform")
	pe := s.token(t, "pe", "backstage-team-platform")
	admin := s.token(t, "root", "platform-admin")
	dave := s.token(t, "dave", "backstage-team-other")

	order := func(token string, params map[string]any) string {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders", token, map[string]any{
			"template": "native-vm-labda-vsphere", "managementCluster": "machinery", "parameters": params,
		})
		if rec.Code != 201 {
			t.Fatalf("order: %d %v", rec.Code, out)
		}
		return out["metadata"].(map[string]any)["name"].(string)
	}
	get := func(id string) *v1alpha1.Order {
		t.Helper()
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	open := func(id string) {
		t.Helper()
		o := get(id)
		o.Status.Phase = v1alpha1.PhasePROpen
		o.Status.Delivery = &v1alpha1.DeliveryStatus{CommitSHA: "abc123", PullRequest: &v1alpha1.PullRequest{Number: 1, State: "open"}}
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	call := func(token, id, what string, body map[string]any) (int, map[string]any) {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders/"+id+"/"+what, token, body)
		return rec.Code, out
	}
	errOf := func(out map[string]any) string { s, _ := out["error"].(string); return s }
	approvable := func(token string) []any {
		t.Helper()
		rec, out := s.do(t, "GET", "/api/v1/orders?approvable=true", token, nil)
		if rec.Code != 200 {
			t.Fatalf("approvable: %d %v", rec.Code, out)
		}
		return out["items"].([]any)
	}

	id := order(alice, map[string]any{"name": "a1", "owner": "group:default/platform"})
	open(id)

	// Without spec.approval: 403 for both, a human merges in GitHub.
	if code, out := call(pe, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "approval through the API is not enabled for this cluster") {
		t.Errorf("no rules: %d %v", code, out)
	}
	if code, out := call(alice, id, "reject", map[string]any{"reason": "x"}); code != 403 || !strings.Contains(errOf(out), "not enabled") {
		t.Errorf("no rules, reject: %d %v", code, out)
	}
	if got := approvable(pe); len(got) != 0 {
		t.Errorf("approvable without rules: %v", got)
	}

	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{Name: "platform", Groups: []string{"group:default/platform"}}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// Outside PROpen: 409.
	o := get(id)
	o.Status.Phase = v1alpha1.PhaseOrdered
	_ = s.c.Status().Update(ctx, o)
	if code, out := call(pe, id, "approve", nil); code != 409 || !strings.Contains(errOf(out), "PROpen") {
		t.Errorf("Ordered: %d %v", code, out)
	}
	open(id)

	// A stranger does not see it; the orderer may not approve it; an admin
	// sees it but no rule names them.
	if code, _ := call(dave, id, "approve", nil); code != 404 {
		t.Errorf("stranger: %d", code)
	}
	if code, out := call(alice, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "you placed this order") {
		t.Errorf("self-approve: %d %v", code, out)
	}
	if code, out := call(admin, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "platform: not for user:default/root") {
		t.Errorf("admin without a rule: %d %v", code, out)
	}
	if code, out := call(pe, id, "approve", map[string]any{"resourceVersion": "1"}); code != 409 || errOf(out) != "the order changed since it was read; reload and try again" {
		t.Errorf("stale: %d %v", code, out)
	}
	if code, _ := call(pe, id, "approve", map[string]any{"unknown": true}); code != 400 {
		t.Errorf("unknown field: %d", code)
	}

	// ?approvable=true: only pe.
	if got := approvable(pe); len(got) != 1 || got[0].(map[string]any)["metadata"].(map[string]any)["name"] != id {
		t.Errorf("pe approvable: %v", got)
	}
	for name, tok := range map[string]string{"alice": alice, "admin": admin, "dave": dave} {
		if got := approvable(tok); len(got) != 0 {
			t.Errorf("%s approvable: %v", name, got)
		}
	}

	code, out := call(pe, id, "approve", map[string]any{"comment": "looks good", "resourceVersion": get(id).ResourceVersion})
	if code != 202 {
		t.Fatalf("approve: %d %v", code, out)
	}
	d := get(id).Spec.Decision
	if d == nil || d.Decision != v1alpha1.DecisionApproved || d.By != "user:default/pe" || d.Rule != "platform" ||
		d.Comment != "looks good" || d.CommitSHA != "abc123" || d.At.IsZero() {
		t.Errorf("decision %+v", d)
	}
	if code, out := call(pe, id, "approve", nil); code != 409 || !strings.Contains(errOf(out), "approved by user:default/pe already") {
		t.Errorf("twice: %d %v", code, out)
	}
	if got := approvable(pe); len(got) != 0 {
		t.Errorf("approvable after the approval: %v", got)
	}

	// Reject: a reason is required; the orderer may reject (a cancel), also
	// after an approval while the PR is still open.
	if code, out := call(alice, id, "reject", nil); code != 400 || !strings.Contains(errOf(out), "reason is required") {
		t.Errorf("no reason: %d %v", code, out)
	}
	if code, out := call(alice, id, "reject", map[string]any{"reason": "not needed any more"}); code != 202 {
		t.Fatalf("orderer rejects: %d %v", code, out)
	}
	d = get(id).Spec.Decision
	if d.Decision != v1alpha1.DecisionRejected || d.By != "user:default/alice" || d.Rule != "" || d.Comment != "not needed any more" {
		t.Errorf("rejected %+v", d)
	}
	if code, out := call(pe, id, "reject", map[string]any{"reason": "again"}); code != 409 || !strings.Contains(errOf(out), "rejected by user:default/alice") {
		t.Errorf("reject twice: %d %v", code, out)
	}

	// An approver rejects someone else's order under the rule.
	id2 := order(dave, map[string]any{"name": "d1", "owner": "group:default/platform"})
	open(id2)
	if code, out := call(admin, id2, "reject", map[string]any{"reason": "no"}); code != 403 || !strings.Contains(errOf(out), "you may not reject") {
		t.Errorf("admin rejects without a rule: %d %v", code, out)
	}
	if code, out := call(pe, id2, "reject", map[string]any{"reason": "too large"}); code != 202 {
		t.Fatalf("pe rejects: %d %v", code, out)
	}
	if d := get(id2).Spec.Decision; d.By != "user:default/pe" || d.Rule != "platform" {
		t.Errorf("rejected by pe %+v", d)
	}

	// Ordered for pe (owner pe): pe may not approve it either.
	id3 := order(dave, map[string]any{"name": "d2", "owner": "user:default/pe"})
	open(id3)
	if code, out := call(pe, id3, "approve", nil); code != 403 || !strings.Contains(errOf(out), "this order is yours") {
		t.Errorf("owner approves: %d %v", code, out)
	}

	// A rule limited to other templates.
	mc = &v1alpha1.ManagementCluster{}
	_ = s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc)
	mc.Spec.Approval.Rules[0].Templates = []string{"other"}
	_ = s.c.Update(ctx, mc)
	id4 := order(dave, map[string]any{"name": "d3", "owner": "group:default/platform"})
	open(id4)
	if code, out := call(pe, id4, "approve", nil); code != 403 || !strings.Contains(errOf(out), "template native-vm-labda-vsphere not in [other]") {
		t.Errorf("template outside the rule: %d %v", code, out)
	}

	// The clusters list shows the rules.
	_, out = s.do(t, "GET", "/api/v1/management-clusters", pe, nil)
	found := false
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		if m["name"] == "machinery" && m["approval"] != nil {
			found = true
		}
	}
	if !found {
		t.Errorf("clusters without approval: %v", out)
	}
}

// TestApproveRejectTeardown: approve and reject act on the teardown pull
// request in TeardownPROpen (#101), under rules with actions: [teardown].
func TestApproveRejectTeardown(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	alice := s.token(t, "alice", "backstage-team-platform")
	pe := s.token(t, "pe", "backstage-team-platform")
	carol := s.token(t, "carol", "backstage-team-platform")

	get := func(id string) *v1alpha1.Order {
		t.Helper()
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	call := func(token, id, what string, body map[string]any) (int, map[string]any) {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders/"+id+"/"+what, token, body)
		return rec.Code, out
	}
	errOf := func(out map[string]any) string { s, _ := out["error"].(string); return s }
	approvable := func(token string) []any {
		t.Helper()
		rec, out := s.do(t, "GET", "/api/v1/orders?approvable=true", token, nil)
		if rec.Code != 200 {
			t.Fatalf("approvable: %d %v", rec.Code, out)
		}
		return out["items"].([]any)
	}
	// tornDown is an order of alice whose teardown (asked for by
	// requester) has its pull request open.
	tornDown := func(name, requester string) string {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders", alice, map[string]any{
			"template": "native-vm-labda-vsphere", "managementCluster": "machinery",
			"parameters": map[string]any{"name": name, "owner": "group:default/platform"},
		})
		if rec.Code != 201 {
			t.Fatalf("order: %d %v", rec.Code, out)
		}
		id := out["metadata"].(map[string]any)["name"].(string)
		o := get(id)
		now := metav1.Now()
		o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: requester, RequestedAt: &now, Reason: "done"}
		if err := s.c.Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		o = get(id)
		o.Status.Phase = v1alpha1.PhaseTeardownPROpen
		o.Status.Delivery = &v1alpha1.DeliveryStatus{CommitSHA: "abc123", PullRequest: &v1alpha1.PullRequest{Number: 1, State: "merged"}}
		o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, FromPhase: v1alpha1.PhaseReady, Delivery: &v1alpha1.DeliveryStatus{
			CommitSHA: "def456", PullRequest: &v1alpha1.PullRequest{Number: 2, State: "open"},
		}}
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		return id
	}

	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{Name: "platform", Groups: []string{"group:default/platform"}}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	id := tornDown("t1", "user:default/carol")

	// A rule without actions covers orders only.
	if code, out := call(pe, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "actions: [teardown]") {
		t.Errorf("no teardown rule: %d %v", code, out)
	}
	if got := approvable(pe); len(got) != 0 {
		t.Errorf("approvable without a teardown rule: %v", got)
	}

	_ = s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc)
	mc.Spec.Approval.Rules = append(mc.Spec.Approval.Rules, v1alpha1.ApprovalRule{
		Name: "deletes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionTeardown},
	})
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// Nobody approves the teardown of their own order, nor one they asked
	// for.
	if code, out := call(alice, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "you placed this order") {
		t.Errorf("orderer approves: %d %v", code, out)
	}
	if code, out := call(carol, id, "approve", nil); code != 403 || !strings.Contains(errOf(out), "you asked for this teardown") {
		t.Errorf("requester approves: %d %v", code, out)
	}
	if got := approvable(pe); len(got) != 1 || got[0].(map[string]any)["metadata"].(map[string]any)["name"] != id {
		t.Errorf("pe approvable: %v", got)
	}
	if got := approvable(carol); len(got) != 0 {
		t.Errorf("carol approvable: %v", got)
	}

	if code, out := call(pe, id, "approve", map[string]any{"comment": "go"}); code != 202 {
		t.Fatalf("approve: %d %v", code, out)
	}
	o := get(id)
	if o.Spec.Decision != nil {
		t.Errorf("the order's own decision was set: %+v", o.Spec.Decision)
	}
	d := o.Spec.Teardown.Decision
	if d == nil || d.Decision != v1alpha1.DecisionApproved || d.By != "user:default/pe" || d.Rule != "deletes" || d.CommitSHA != "def456" {
		t.Errorf("teardown decision %+v", d)
	}
	if code, out := call(pe, id, "approve", nil); code != 409 || !strings.Contains(errOf(out), "teardown was approved by user:default/pe already") {
		t.Errorf("twice: %d %v", code, out)
	}

	// Whoever asked for the teardown may reject (withdraw) it without a
	// rule, also after the approval.
	if code, out := call(carol, id, "reject", map[string]any{"reason": "still needed"}); code != 202 {
		t.Fatalf("requester rejects: %d %v", code, out)
	}
	if d := get(id).Spec.Teardown.Decision; d.Decision != v1alpha1.DecisionRejected || d.By != "user:default/carol" || d.Rule != "" {
		t.Errorf("rejected %+v", d)
	}
	if code, out := call(pe, id, "reject", map[string]any{"reason": "again"}); code != 409 || !strings.Contains(errOf(out), "teardown was rejected") {
		t.Errorf("reject twice: %d %v", code, out)
	}

	// A teardown whose pull request is no longer open: 409.
	id2 := tornDown("t2", "user:default/alice")
	o = get(id2)
	o.Status.Teardown.Outcome = v1alpha1.TeardownWithdrawn
	_ = s.c.Status().Update(ctx, o)
	if code, out := call(pe, id2, "approve", nil); code != 409 || !strings.Contains(errOf(out), "not open") {
		t.Errorf("closed teardown: %d %v", code, out)
	}
}

// A rule with selfApproval lets its approvers approve their own order and
// the teardown they asked for; without it they are refused as before.
func TestApproveSelfApprovalRule(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	alice := s.token(t, "alice", "backstage-team-platform")
	dave := s.token(t, "dave", "backstage-team-other")

	get := func(id string) *v1alpha1.Order {
		t.Helper()
		o := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	call := func(token, id, what string) (int, map[string]any) {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders/"+id+"/"+what, token, nil)
		return rec.Code, out
	}
	errOf := func(out map[string]any) string { s, _ := out["error"].(string); return s }
	approvable := func(token string) int {
		t.Helper()
		rec, out := s.do(t, "GET", "/api/v1/orders?approvable=true", token, nil)
		if rec.Code != 200 {
			t.Fatalf("approvable: %d %v", rec.Code, out)
		}
		return len(out["items"].([]any))
	}
	order := func(token, name string) string {
		t.Helper()
		rec, out := s.do(t, "POST", "/api/v1/orders", token, map[string]any{
			"template": "native-vm-labda-vsphere", "managementCluster": "machinery",
			"parameters": map[string]any{"name": name},
		})
		if rec.Code != 201 {
			t.Fatalf("order: %d %v", rec.Code, out)
		}
		id := out["metadata"].(map[string]any)["name"].(string)
		o := get(id)
		o.Status.Phase = v1alpha1.PhasePROpen
		o.Status.Delivery = &v1alpha1.DeliveryStatus{CommitSHA: "abc123", PullRequest: &v1alpha1.PullRequest{Number: 1, State: "open"}}
		if err := s.c.Status().Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		return id
	}
	rules := func(r ...v1alpha1.ApprovalRule) {
		t.Helper()
		mc := &v1alpha1.ManagementCluster{}
		if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
			t.Fatal(err)
		}
		mc.Spec.Approval = &v1alpha1.Approval{Rules: r}
		if err := s.c.Update(ctx, mc); err != nil {
			t.Fatal(err)
		}
	}
	both := []v1alpha1.AutoMergeAction{v1alpha1.ActionOrder, v1alpha1.ActionTeardown}
	platform := []string{"group:default/platform"}

	// Without selfApproval: refused, and not in alice's approvable list.
	rules(v1alpha1.ApprovalRule{Name: "platform", Groups: platform, Actions: both})
	id := order(alice, "s1")
	if code, out := call(alice, id, "approve"); code != 403 || !strings.Contains(errOf(out), "you placed this order") {
		t.Errorf("without selfApproval: %d %v", code, out)
	}
	if n := approvable(alice); n != 0 {
		t.Errorf("approvable without selfApproval: %d", n)
	}

	// With it: alice approves her own order under that rule.
	rules(v1alpha1.ApprovalRule{Name: "platform", Groups: platform, Actions: both, SelfApproval: true})
	if n := approvable(alice); n != 1 {
		t.Errorf("approvable with selfApproval: %d", n)
	}
	if code, out := call(alice, id, "approve"); code != 202 {
		t.Fatalf("self-approve: %d %v", code, out)
	}
	if d := get(id).Spec.Decision; d == nil || d.By != "user:default/alice" || d.Rule != "platform" || d.Decision != v1alpha1.DecisionApproved {
		t.Errorf("decision: %+v", d)
	}

	// The teardown she asked for of her own order, too.
	id2 := order(alice, "s2")
	o := get(id2)
	now := metav1.Now()
	o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/alice", RequestedAt: &now, Reason: "done"}
	if err := s.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	o = get(id2)
	o.Status.Phase = v1alpha1.PhaseTeardownPROpen
	o.Status.Delivery.PullRequest.State = "merged"
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, FromPhase: v1alpha1.PhaseReady, Delivery: &v1alpha1.DeliveryStatus{
		CommitSHA: "def456", PullRequest: &v1alpha1.PullRequest{Number: 2, State: "open"},
	}}
	if err := s.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	if code, out := call(alice, id2, "approve"); code != 202 {
		t.Fatalf("self-approve teardown: %d %v", code, out)
	}

	// selfApproval does not make anyone an approver.
	id3 := order(dave, "s3")
	if code, out := call(dave, id3, "approve"); code != 403 || !strings.Contains(errOf(out), "you placed this order") {
		t.Errorf("dave: %d %v", code, out)
	}
}
