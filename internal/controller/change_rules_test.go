package controller_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
)

// decideChange sets spec.change.decision as the API does (#67).
func (e *env) decideChange(t *testing.T, name, decision, by, rule, comment string) {
	t.Helper()
	ctx := context.Background()
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		o := &v1alpha1.Order{}
		if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, o); err != nil {
			return err
		}
		d := &v1alpha1.OrderDecision{Decision: decision, By: by, At: metav1.Now(), Rule: rule, Comment: comment}
		if decision == v1alpha1.DecisionApproved {
			d.CommitSHA = o.Status.Change.Delivery.CommitSHA
		}
		o.Spec.Change.Decision = d
		return e.c.Update(ctx, o)
	}); err != nil {
		t.Fatal(err)
	}
}

func titlesOf(e *env, id string) string {
	var titles []string
	for _, m := range e.sent.For(id) {
		titles = append(titles, m.Title)
	}
	return strings.Join(titles, "|")
}

// TestChangeRules: a change under an approval rule with actions: [change]
// waits for a decision, an approved one is merged once its checks pass, a
// rejected one is closed; under an auto-merge rule with actions: [change]
// the service merges it (#67, docs/adr/0009-change-an-order.md).
func TestChangeRules(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "changes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange}},
	}}
	mc.Spec.AutoMerge = &v1alpha1.AutoMerge{Rules: []v1alpha1.AutoMergeRule{
		{Name: "resize", Users: []string{"user:default/persona-developer"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange}},
	}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	chCond := func(reason, contains string) func(*v1alpha1.Order) bool {
		return func(o *v1alpha1.Order) bool {
			c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChangeApproval)
			return c != nil && c.Reason == reason && strings.Contains(c.Message, contains)
		}
	}

	// Approved: awaiting approval, the comment and the note, merged after
	// the checks, then Changing and Ready with event Changed.
	const ok = "ord-0000000c0a01"
	readyOrder(t, e, ok, "ch-ok")
	e.wait(t, ok, "Ready", phase(v1alpha1.PhaseReady))
	requestChange(t, e, ok, 1, "    name: ch-ok\n", "    name: ch-ok\n    cpu: 8\n")
	o := e.wait(t, ok, "ChangePROpen", phase(v1alpha1.PhaseChangePROpen))
	if last := o.Status.History[len(o.Status.History)-1]; last.Event != v1alpha1.EventChangeAwaitingApproval || !strings.HasSuffix(last.Message, "awaiting approval") {
		t.Errorf("ChangePROpen entry %+v", last)
	}
	pr := pullOn(e, "change-claim/ch-ok-vm")
	if !strings.Contains(pr.Body, "**Approval:**") || !strings.Contains(pr.Body, "actions: [change]") || strings.Contains(pr.Body, "**Auto-merge:**") {
		t.Errorf("PR body:\n%s", pr.Body)
	}
	if m := waitMessage(t, e, ok, v1alpha1.PhaseChangePROpen); m.Spec.Event != v1alpha1.EventChangeAwaitingApproval || m.Status.DoneAt != nil {
		t.Errorf("waiting message %+v", m)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "in_progress"})
	e.decideChange(t, ok, v1alpha1.DecisionApproved, "user:default/pe", "changes", "fine")
	e.wait(t, ok, "waiting for checks", chCond("Waiting", "validate"))
	if p := pullOn(e, "change-claim/ch-ok-vm"); p.Merged || len(p.Comments) != 1 || !strings.Contains(p.Comments[0], "**Approved** by `user:default/pe`") {
		t.Errorf("before the checks passed: merged %v, comments %q", p.Merged, p.Comments)
	}
	waitDone(t, e, ok, v1alpha1.EventChangeAwaitingApproval)
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "completed", Conclusion: "success"})
	o = e.wait(t, ok, "changed", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeChanged
	})
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChangeApproval); c == nil || c.Reason != "Merged" ||
		!strings.Contains(c.Message, "change merged after approval by user:default/pe") {
		t.Errorf("condition %+v", c)
	}
	if last := o.Status.History[len(o.Status.History)-1]; last.Event != v1alpha1.EventChanged {
		t.Errorf("Ready entry %+v", last)
	}
	if !slices.ContainsFunc(o.Status.History, func(h v1alpha1.PhaseTransition) bool {
		return h.Event == v1alpha1.EventChangeApproved && h.Message == "change approved by user:default/pe (rule changes): fine"
	}) {
		t.Errorf("no approved entry in %+v", o.Status.History)
	}
	got := titlesOf(e, ok)
	for _, want := range []string{"Change of order " + ok + " waits for approval", "Change of order " + ok + " approved", "Order " + ok + " changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}

	// Rejected: comment, closed, back to Ready; the next attempt starts
	// without the old decision.
	const no = "ord-0000000c0a02"
	readyOrder(t, e, no, "ch-no")
	e.wait(t, no, "Ready", phase(v1alpha1.PhaseReady))
	requestChange(t, e, no, 1, "    name: ch-no\n", "    name: ch-no\n    cpu: 8\n")
	e.wait(t, no, "ChangePROpen", phase(v1alpha1.PhaseChangePROpen))
	e.decideChange(t, no, v1alpha1.DecisionRejected, "user:default/pe", "changes", "too big")
	o = e.wait(t, no, "rejected", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeWithdrawn
	})
	last := o.Status.History[len(o.Status.History)-1]
	if last.Event != v1alpha1.EventChangeRejected || last.Message != "change rejected by user:default/pe (rule changes): too big; change pull request closed" {
		t.Errorf("Ready entry %+v", last)
	}
	if o.Status.Revision != 0 {
		t.Errorf("revision %d after a rejected change", o.Status.Revision)
	}
	p := pullOn(e, "change-claim/ch-no-vm")
	if p.State != "closed" || p.Merged || !slices.ContainsFunc(p.Comments, func(c string) bool { return strings.Contains(c, "**Rejected** by `user:default/pe`") }) {
		t.Errorf("rejected PR %+v", p)
	}
	waitDone(t, e, no, v1alpha1.EventChangeAwaitingApproval)
	if got := titlesOf(e, no); !strings.Contains(got, "Change of order "+no+" rejected") {
		t.Errorf("messages %q", got)
	}
	requestChange(t, e, no, 2, "    name: ch-no\n", "    name: ch-no\n    cpu: 4\n")
	o = e.wait(t, no, "ChangePROpen 2", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseChangePROpen && o.Status.Change.Attempt == 2
	})
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChangeApproval); c != nil {
		t.Errorf("attempt 2 carries the old decision's condition: %+v", c)
	}

	// Auto-merge: no approval wait, the service merges once checks pass.
	const am = "ord-0000000c0a03"
	readyOrder(t, e, am, "ch-am")
	e.wait(t, am, "Ready", phase(v1alpha1.PhaseReady))
	requestChange(t, e, am, 1, "    name: ch-am\n", "    name: ch-am\n    cpu: 8\n", func(c *v1alpha1.ChangeRequest) {
		c.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: "resize"}
	})
	o = e.wait(t, am, "ChangePROpen", phase(v1alpha1.PhaseChangePROpen))
	if last := o.Status.History[len(o.Status.History)-1]; last.Event != "" {
		t.Errorf("auto-merged change waits for approval: %+v", last)
	}
	if pr := pullOn(e, "change-claim/ch-am-vm"); !strings.Contains(pr.Body, "**Auto-merge:**") || !strings.Contains(pr.Body, "rule `resize`") {
		t.Errorf("PR body:\n%s", pr.Body)
	}
	o = e.wait(t, am, "changed", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeChanged
	})
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChangeAutoMerge); c == nil || c.Reason != "Merged" {
		t.Errorf("auto-merge condition %+v", c)
	}
	if got := titlesOf(e, am); strings.Contains(got, "waits for approval") || !strings.Contains(got, "change pull request open") {
		t.Errorf("messages %q", got)
	}
}
