package controller_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
)

func approvalCond(reason, contains string) func(*v1alpha1.Order) bool {
	return func(o *v1alpha1.Order) bool {
		c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionApproval)
		return c != nil && c.Reason == reason && strings.Contains(c.Message, contains)
	}
}

// decide sets spec.decision as the API does.
func (e *env) decide(t *testing.T, name, decision, by, rule, comment string) {
	t.Helper()
	ctx := context.Background()
	o := &v1alpha1.Order{}
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, o); err != nil {
		t.Fatal(err)
	}
	d := &v1alpha1.OrderDecision{Decision: decision, By: by, At: metav1.Now(), Rule: rule, Comment: comment}
	if decision == v1alpha1.DecisionApproved {
		d.CommitSHA = o.Status.Delivery.CommitSHA
	}
	o.Spec.Decision = d
	if err := e.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
}

func prOf(t *testing.T, e *env, head string) githubfake.PR {
	t.Helper()
	for _, p := range e.git.Pulls() {
		if p.Head == head {
			return p
		}
	}
	t.Fatalf("no pull request of %s", head)
	return githubfake.PR{}
}

// TestApproval: an approved order is merged by the service once its checks
// pass, pinned to the approved head and with the cluster's method; a
// rejected one is closed and Cancelled (docs/adr/0007-approval.md).
func TestApproval(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Method: "squash", Rules: []v1alpha1.ApprovalRule{{Name: "platform", Groups: []string{"group:default/platform"}}}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// Approve: awaiting approval, then the comment, the note, the merge.
	e.order(t, "ord-00000000ap01", `{"name":"ap-ok"}`)
	o := e.wait(t, "ord-00000000ap01", "PROpen", phase(v1alpha1.PhasePROpen))
	last := o.Status.History[len(o.Status.History)-1]
	if last.Event != v1alpha1.EventAwaitingApproval || !strings.HasSuffix(last.Message, "awaiting approval") {
		t.Errorf("PROpen entry %+v", last)
	}
	pr := prOf(t, e, "vm-ap-ok")
	if !strings.Contains(pr.Body, "**Approval:**") {
		t.Errorf("PR body:\n%s", pr.Body)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "in_progress"})
	e.decide(t, "ord-00000000ap01", v1alpha1.DecisionApproved, "user:default/pe", "platform", "fine")
	o = e.wait(t, "ord-00000000ap01", "waiting for checks", approvalCond("Waiting", "validate"))
	if !strings.HasSuffix(o.Status.Message, "; approval: waiting for checks: validate") {
		t.Errorf("message %q", o.Status.Message)
	}
	if p := prOf(t, e, "vm-ap-ok"); p.Merged || len(p.Comments) != 1 || !strings.Contains(p.Comments[0], "**Approved** by `user:default/pe`") ||
		!strings.Contains(p.Comments[0], "> fine") {
		t.Errorf("before the checks passed: merged %v, comments %q", p.Merged, p.Comments)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "completed", Conclusion: "success"})
	o = e.wait(t, "ord-00000000ap01", "Merged", phase(v1alpha1.PhaseMerged))
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionApproval); c == nil || c.Reason != "Merged" ||
		!strings.Contains(c.Message, "merged after approval by user:default/pe (squash, rule platform, 1 checks passed)") {
		t.Errorf("condition %+v", c)
	}
	if m := e.git.MergeMethods(); len(m) != 1 || m[0] != "squash" {
		t.Errorf("merge methods %v", m)
	}
	notes := 0
	for _, h := range o.Status.History {
		if h.Event == v1alpha1.EventApproved {
			notes++
			if h.Phase != v1alpha1.PhasePROpen || h.Message != "approved by user:default/pe (rule platform): fine" {
				t.Errorf("approved entry %+v", h)
			}
		}
	}
	if notes != 1 {
		t.Errorf("approved entries: %d in %+v", notes, o.Status.History)
	}
	if p := prOf(t, e, "vm-ap-ok"); len(p.Comments) != 1 {
		t.Errorf("comments %q", p.Comments)
	}
	// The messages: awaiting approval and approved, for the orderer.
	var titles []string
	for _, m := range e.sent.For("ord-00000000ap01") {
		titles = append(titles, m.Title)
	}
	if got := strings.Join(titles, "|"); !strings.Contains(got, "waits for approval") || !strings.Contains(got, "approved") {
		t.Errorf("messages %q", got)
	}

	// An approval of another commit than the PR's head is not merged.
	e.order(t, "ord-00000000ap02", `{"name":"ap-moved"}`)
	e.wait(t, "ord-00000000ap02", "PROpen", phase(v1alpha1.PhasePROpen))
	e.decide(t, "ord-00000000ap02", v1alpha1.DecisionApproved, "user:default/pe", "platform", "")
	o = &v1alpha1.Order{}
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "ord-00000000ap02"}, o); err != nil {
		t.Fatal(err)
	}
	o.Spec.Decision.CommitSHA = "0123456789abcdef"
	if err := e.c.Update(ctx, o); err == nil {
		t.Fatal("the CRD let an approval change")
	}
	o.Spec.Decision = nil
	e.order(t, "ord-00000000ap04", `{"name":"ap-other"}`)
	e.wait(t, "ord-00000000ap04", "PROpen", phase(v1alpha1.PhasePROpen))
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "ord-00000000ap04"}, o); err != nil {
		t.Fatal(err)
	}
	o.Spec.Decision = &v1alpha1.OrderDecision{Decision: v1alpha1.DecisionApproved, By: "user:default/pe", At: metav1.Now(), Rule: "platform", CommitSHA: "0123456789abcdef"}
	if err := e.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	o = e.wait(t, "ord-00000000ap04", "head moved", approvalCond("HeadMoved", "approved 0123456"))
	if !strings.HasSuffix(o.Status.Message, "approval: stopped, the pull request changed since the approval; a human decides") {
		t.Errorf("message %q", o.Status.Message)
	}
	if p := prOf(t, e, "vm-ap-other"); p.Merged {
		t.Error("merged a head that was not approved")
	}
	// ap-moved (approved as delivered, no checks) is merged once settled.
	e.wait(t, "ord-00000000ap02", "Merged", phase(v1alpha1.PhaseMerged))

	// Reject: comment, closed, branch gone, Cancelled with the reason.
	e.order(t, "ord-00000000ap03", `{"name":"ap-no"}`)
	e.wait(t, "ord-00000000ap03", "PROpen", phase(v1alpha1.PhasePROpen))
	e.decide(t, "ord-00000000ap03", v1alpha1.DecisionRejected, "user:default/pe", "platform", "too large")
	o = e.wait(t, "ord-00000000ap03", "Cancelled", phase(v1alpha1.PhaseCancelled))
	last = o.Status.History[len(o.Status.History)-1]
	if last.Event != v1alpha1.EventRejected || last.Message != "rejected by user:default/pe (rule platform): too large; pull request closed" {
		t.Errorf("Cancelled entry %+v", last)
	}
	p := prOf(t, e, "vm-ap-no")
	if p.State != "closed" || p.Merged || len(p.Comments) != 1 || !strings.Contains(p.Comments[0], "**Rejected** by `user:default/pe`") ||
		!strings.Contains(p.Comments[0], "too large") {
		t.Errorf("rejected PR %+v", p)
	}
	for _, b := range e.git.Branches() {
		if b == "vm-ap-no" {
			t.Error("the branch of the rejected order is still there")
		}
	}
	rejected := false
	for _, m := range e.sent.For("ord-00000000ap03") {
		if strings.Contains(m.Title, "rejected") && strings.Contains(m.Message.Message, "too large") {
			rejected = true
		}
	}
	if !rejected {
		t.Errorf("no rejected message: %+v", e.sent.For("ord-00000000ap03"))
	}
}

// decideTeardown sets spec.teardown.decision as the API does (#101).
func (e *env) decideTeardown(t *testing.T, name, decision, by, rule, comment string) {
	t.Helper()
	ctx := context.Background()
	o := &v1alpha1.Order{}
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, o); err != nil {
		t.Fatal(err)
	}
	// the controller writes the order too: retry on a conflict
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, o); err != nil {
			return err
		}
		d := &v1alpha1.OrderDecision{Decision: decision, By: by, At: metav1.Now(), Rule: rule, Comment: comment}
		if decision == v1alpha1.DecisionApproved {
			d.CommitSHA = o.Status.Teardown.Delivery.CommitSHA
		}
		o.Spec.Teardown.Decision = d
		return e.c.Update(ctx, o)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTeardownApproval: an approved teardown is merged by the service once
// its checks pass; a rejected one is closed and the order goes back to
// Ready (#101).
func TestTeardownApproval(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	readyOrder(t, e, "ord-00000000td01", "td-ok")
	readyOrder(t, e, "ord-00000000td02", "td-no")
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "platform", Groups: []string{"group:default/platform"}},
		{Name: "deletes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionTeardown}},
	}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	tdCond := func(reason, contains string) func(*v1alpha1.Order) bool {
		return func(o *v1alpha1.Order) bool {
			c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionTeardownApproval)
			return c != nil && c.Reason == reason && strings.Contains(c.Message, contains)
		}
	}

	// Approve: awaiting approval, then the comment, the note, the merge.
	requestTeardown(t, e, "ord-00000000td01", 1, nil)
	o := e.wait(t, "ord-00000000td01", "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
	last := o.Status.History[len(o.Status.History)-1]
	if last.Event != v1alpha1.EventTeardownAwaitingApproval || !strings.HasSuffix(last.Message, "awaiting approval") {
		t.Errorf("TeardownPROpen entry %+v", last)
	}
	pr := pullOn(e, "delete-claim/td-ok-vm")
	if !strings.Contains(pr.Body, "**Approval:**") || !strings.Contains(pr.Body, "actions: [teardown]") {
		t.Errorf("PR body:\n%s", pr.Body)
	}
	e.wait(t, "ord-00000000td01", "awaiting approval message", func(o *v1alpha1.Order) bool {
		return strings.HasSuffix(o.Status.Message, "; awaiting approval (or a human merges or closes it)")
	})
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "in_progress"})
	e.decideTeardown(t, "ord-00000000td01", v1alpha1.DecisionApproved, "user:default/pe", "deletes", "bye")
	o = e.wait(t, "ord-00000000td01", "waiting for checks", tdCond("Waiting", "validate"))
	if !strings.HasPrefix(o.Status.Message, "teardown pull request ") || !strings.HasSuffix(o.Status.Message, "; approval: waiting for checks: validate") {
		t.Errorf("message %q", o.Status.Message)
	}
	if p := pullOn(e, "delete-claim/td-ok-vm"); p.Merged || len(p.Comments) != 1 || !strings.Contains(p.Comments[0], "**Approved** by `user:default/pe`") ||
		!strings.Contains(p.Comments[0], "**deletes**") {
		t.Errorf("before the checks passed: merged %v, comments %q", p.Merged, p.Comments)
	}
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionApproval); c != nil {
		t.Errorf("the order's own approval condition was set: %+v", c)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "completed", Conclusion: "success"})
	o = e.wait(t, "ord-00000000td01", "TearingDown", phase(v1alpha1.PhaseTearingDown))
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionTeardownApproval); c == nil || c.Reason != "Merged" ||
		!strings.Contains(c.Message, "teardown merged after approval by user:default/pe (merge, rule deletes, 1 checks passed)") {
		t.Errorf("condition %+v", c)
	}
	notes := 0
	for _, h := range o.Status.History {
		if h.Event == v1alpha1.EventTeardownApproved {
			notes++
			if h.Phase != v1alpha1.PhaseTeardownPROpen || h.Message != "teardown approved by user:default/pe (rule deletes): bye" {
				t.Errorf("approved entry %+v", h)
			}
		}
	}
	if notes != 1 {
		t.Errorf("approved entries: %d in %+v", notes, o.Status.History)
	}
	var titles []string
	for _, m := range e.sent.For("ord-00000000td01") {
		titles = append(titles, m.Title)
	}
	if got := strings.Join(titles, "|"); !strings.Contains(got, "Teardown of order ord-00000000td01 waits for approval") ||
		!strings.Contains(got, "Teardown of order ord-00000000td01 approved") {
		t.Errorf("messages %q", got)
	}

	// Reject: comment, closed, branch gone, back to Ready with the reason.
	requestTeardown(t, e, "ord-00000000td02", 1, nil)
	e.wait(t, "ord-00000000td02", "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
	// a check that never ends keeps the approved teardown from merging
	e.git.SetChecks(pullOn(e, "delete-claim/td-no-vm").HeadSHA, githubfake.Check{Name: "validate", Status: "in_progress"})
	e.decideTeardown(t, "ord-00000000td02", v1alpha1.DecisionApproved, "user:default/pe", "deletes", "")
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		o = &v1alpha1.Order{}
		if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "ord-00000000td02"}, o); err != nil {
			return err
		}
		o.Spec.Teardown.Decision.CommitSHA = "0123456789abcdef"
		return e.c.Update(ctx, o)
	})
	if err == nil || !strings.Contains(err.Error(), "teardown.decision is immutable") {
		t.Fatalf("the CRD let a teardown approval change: %v", err)
	}
	e.decideTeardown(t, "ord-00000000td02", v1alpha1.DecisionRejected, "user:default/pe", "deletes", "still needed")
	o = e.wait(t, "ord-00000000td02", "rejected", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Teardown != nil && o.Status.Teardown.Outcome == v1alpha1.TeardownWithdrawn
	})
	last = o.Status.History[len(o.Status.History)-1]
	if last.Event != v1alpha1.EventTeardownRejected || last.Message != "teardown rejected by user:default/pe (rule deletes): still needed; teardown pull request closed" {
		t.Errorf("Ready entry %+v", last)
	}
	p := pullOn(e, "delete-claim/td-no-vm")
	if p.State != "closed" || p.Merged || !slices.ContainsFunc(p.Comments, func(c string) bool {
		return strings.Contains(c, "**Rejected** by `user:default/pe`") && strings.Contains(c, "still needed")
	}) {
		t.Errorf("rejected PR %+v", p)
	}
	if slices.Contains(e.git.Branches(), "delete-claim/td-no-vm") {
		t.Error("the branch of the rejected teardown is still there")
	}

	// A new attempt starts without the old decision.
	requestTeardown(t, e, "ord-00000000td02", 2, nil)
	o = e.wait(t, "ord-00000000td02", "TeardownPROpen again", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseTeardownPROpen && o.Status.Teardown.Attempt == 2
	})
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionTeardownApproval); c != nil {
		t.Errorf("attempt 2 carries the old decision's condition: %+v", c)
	}
}

// waitDone waits for the order's message of event to be marked done (#113).
func waitDone(t *testing.T, e *env, order, event string) *v1alpha1.Message {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var list v1alpha1.MessageList
		if err := e.c.List(context.Background(), &list, client.InNamespace("default"), client.MatchingLabels{v1alpha1.OrderIDKey: order}); err == nil {
			for i := range list.Items {
				if m := &list.Items[i]; m.Spec.Event == event && m.Status.DoneAt != nil {
					return m
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: no done %s message", order, event)
	return nil
}

// TestApprovalMessagesSettled: a cancelled order tells the orderer, and its
// "waiting for approval" message is done once nothing waits, as after a
// decision (#113). One that still waits stays open.
func TestApprovalMessagesSettled(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{Name: "platform", Groups: []string{"group:default/platform"}}}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// still waiting: the message is open
	e.order(t, "ord-00000000st01", `{"name":"st-wait"}`)
	e.wait(t, "ord-00000000st01", "PROpen", phase(v1alpha1.PhasePROpen))
	if m := waitMessage(t, e, "ord-00000000st01", v1alpha1.PhasePROpen); m.Spec.Event != v1alpha1.EventAwaitingApproval || m.Status.DoneAt != nil {
		t.Errorf("waiting message %+v", m)
	}

	// cancelled: a Cancelled message, the wait is done
	e.order(t, "ord-00000000st02", `{"name":"st-cancel"}`)
	e.wait(t, "ord-00000000st02", "PROpen", phase(v1alpha1.PhasePROpen))
	waitMessage(t, e, "ord-00000000st02", v1alpha1.PhasePROpen)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		o := &v1alpha1.Order{}
		if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "ord-00000000st02"}, o); err != nil {
			return err
		}
		o.Spec.Cancel = true
		return e.c.Update(ctx, o)
	}); err != nil {
		t.Fatal(err)
	}
	e.wait(t, "ord-00000000st02", "Cancelled", phase(v1alpha1.PhaseCancelled))
	c := waitMessage(t, e, "ord-00000000st02", v1alpha1.PhaseCancelled)
	if c.Spec.Title != "Order ord-00000000st02 cancelled" || c.Spec.Text != "NativeVsphereVM st-cancel-vm (order ord-00000000st02): cancelled: pull request closed. Nothing was built." {
		t.Errorf("cancelled message %+v", c.Spec)
	}
	waitDone(t, e, "ord-00000000st02", v1alpha1.EventAwaitingApproval)

	// rejected and approved: the wait is done too
	e.order(t, "ord-00000000st03", `{"name":"st-reject"}`)
	e.wait(t, "ord-00000000st03", "PROpen", phase(v1alpha1.PhasePROpen))
	e.decide(t, "ord-00000000st03", v1alpha1.DecisionRejected, "user:default/pe", "platform", "no")
	e.wait(t, "ord-00000000st03", "Cancelled", phase(v1alpha1.PhaseCancelled))
	waitDone(t, e, "ord-00000000st03", v1alpha1.EventAwaitingApproval)

	e.order(t, "ord-00000000st04", `{"name":"st-approve"}`)
	e.wait(t, "ord-00000000st04", "PROpen", phase(v1alpha1.PhasePROpen))
	e.decide(t, "ord-00000000st04", v1alpha1.DecisionApproved, "user:default/pe", "platform", "")
	waitDone(t, e, "ord-00000000st04", v1alpha1.EventAwaitingApproval)

	// the one still waiting was left alone
	if m := waitMessage(t, e, "ord-00000000st01", v1alpha1.PhasePROpen); m.Status.DoneAt != nil {
		t.Errorf("a waiting order's message is done: %+v", m.Status)
	}
}
