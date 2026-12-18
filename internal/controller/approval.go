package controller

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/approval"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
)

// decided acts on spec.decision while the pull request is open
// (docs/adr/0007-approval.md): a rejection closes it, an approval merges it
// once its checks pass.
func (r *OrderReconciler) decided(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState) (ctrl.Result, error) {
	if o.Spec.Decision.Decision == v1alpha1.DecisionRejected {
		return r.reject(ctx, o)
	}
	return r.approved(ctx, o, pr)
}

// decisionText is "<verb> by <who>[ (rule <r>)][: <comment>]".
func decisionText(verb string, dec *v1alpha1.OrderDecision) string {
	s := verb + " by " + dec.By
	if dec.Rule != "" {
		s += " (rule " + dec.Rule + ")"
	}
	if dec.Comment != "" {
		s += ": " + dec.Comment
	}
	return s
}

// reject comments on the pull request, closes it and deletes its branch as
// a cancel does; the order ends Cancelled with the reason in its history.
func (r *OrderReconciler) reject(ctx context.Context, o *v1alpha1.Order) (ctrl.Result, error) {
	dec, d := o.Spec.Decision, o.Status.Delivery
	body := fmt.Sprintf("**Rejected** by `%s` through machinery-order-service: %s\n\nThe pull request is closed and order `%s` is cancelled.\n",
		dec.By, dec.Comment, o.Name)
	if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Git.Close(ctx, d.Repository, d.PullRequest.Number, d.Branch); err != nil {
		return ctrl.Result{}, fmt.Errorf("closing the pull request: %w", err)
	}
	d.PullRequest.State = "closed"
	msg := decisionText("rejected", dec)
	meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{
		Type: ConditionApproval, Status: metav1.ConditionFalse, Reason: "Rejected", Message: msg, ObservedGeneration: o.Generation,
	})
	SetPhaseEvent(o, v1alpha1.PhaseCancelled, v1alpha1.EventRejected, msg+"; pull request closed")
	log.FromContext(ctx).Info("order rejected", "order", o.Name, "by", dec.By, "pr", d.PullRequest.URL)
	return ctrl.Result{}, nil
}

// approved records the approval of the order's pull request once (a pull
// request comment and a note in the history), then merges it the way
// auto-merge does.
func (r *OrderReconciler) approved(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState) (ctrl.Result, error) {
	return r.approvedPR(ctx, o, pr, approvedJob{
		dec: o.Spec.Decision, action: v1alpha1.ActionOrder, event: v1alpha1.EventApproved,
		merge: mergeJob{d: o.Status.Delivery, condition: ConditionApproval, opened: v1alpha1.PhasePROpen, what: "pull request", label: "approval"},
		verb:  "approved", after: "merged after approval",
		effect: "The service merges this pull request once its checks pass.",
	})
}

// approvedJob is one approved pull request: the order's or its teardown's.
type approvedJob struct {
	dec    *v1alpha1.OrderDecision
	action v1alpha1.AutoMergeAction
	event  string
	merge  mergeJob
	// verb starts the history note ("approved", "teardown approved");
	// after starts the merge message.
	verb, after string
	// effect is the last line of the pull request comment.
	effect string
}

// approvedPR records an approval once (a pull request comment and a note in
// the history), then merges the pull request the way auto-merge does: once
// its checks pass, pinned to the head SHA, with the cluster's method. The
// approval rule must still be there and still cover the action and the
// template, and the head must still be the commit that was approved;
// otherwise a human decides.
func (r *OrderReconciler) approvedPR(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState, job approvedJob) (ctrl.Result, error) {
	dec, d := job.dec, job.merge.d
	wait := ctrl.Result{RequeueAfter: r.PRPoll}
	set, note := job.merge.notes(o)
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if meta.FindStatusCondition(o.Status.Conditions, job.merge.condition) == nil {
		body := fmt.Sprintf("**Approved** by `%s` (rule `%s` of ManagementCluster %s) through machinery-order-service.",
			dec.By, dec.Rule, mc.Name)
		if approval.Self(o, job.action, dec.By) != "" {
			body += " This is a self-approval: the rule has `selfApproval`."
		}
		if dec.Comment != "" {
			body += "\n\n> " + dec.Comment
		}
		body += "\n\n" + job.effect + "\n"
		if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
			return ctrl.Result{}, err
		}
		msg := decisionText(job.verb, dec)
		if approval.Self(o, job.action, dec.By) != "" {
			msg += " (self-approval)"
		}
		o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{
			Phase: o.Status.Phase, Time: metav1.Now(), Message: msg, Event: job.event,
		})
		set(metav1.ConditionUnknown, "Approved", msg)
		log.FromContext(ctx).Info(job.verb, "order", o.Name, "by", dec.By, "rule", dec.Rule)
	}
	rule := approval.Rule(mc, dec.Rule)
	switch {
	case rule == nil:
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s is no longer on ManagementCluster %s; a human merges", dec.Rule, mc.Name))
		note(fmt.Sprintf("stopped, rule %s is gone; a human merges", dec.Rule))
		return wait, nil
	case !approval.AllowsAction(*rule, job.action):
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s no longer covers %ss; a human merges", rule.Name, job.action))
		note(fmt.Sprintf("stopped, rule %s no longer covers %ss; a human merges", rule.Name, job.action))
		return wait, nil
	case !approval.Covers(*rule, o.Spec.Template):
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s no longer covers template %s; a human merges", rule.Name, o.Spec.Template))
		note(fmt.Sprintf("stopped, rule %s no longer covers the order; a human merges", rule.Name))
		return wait, nil
	case !rule.SelfApproval && approval.Self(o, job.action, dec.By) != "":
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s no longer allows self-approval; a human merges", rule.Name))
		note(fmt.Sprintf("stopped, rule %s no longer allows self-approval; a human merges", rule.Name))
		return wait, nil
	case dec.CommitSHA != "" && pr.HeadSHA != dec.CommitSHA:
		set(metav1.ConditionFalse, "HeadMoved", fmt.Sprintf("the pull request changed since the approval (approved %s, head %s); a human decides",
			short(dec.CommitSHA), short(pr.HeadSHA)))
		note("stopped, the pull request changed since the approval; a human decides")
		return wait, nil
	}
	method := approval.Method(mc)
	return r.mergeWhenGreen(ctx, o, pr, job.merge, method, func(passed string) string {
		return fmt.Sprintf("%s by %s (%s, rule %s, %s)", job.after, dec.By, method, rule.Name, passed)
	})
}

// teardownDecided acts on spec.teardown.decision while the teardown pull
// request is open (#101): a rejection closes it and the order goes back
// to where the teardown started, an approval merges it once its checks
// pass.
func (r *OrderReconciler) teardownDecided(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState) (ctrl.Result, error) {
	dec, ts := o.Spec.Teardown.Decision, o.Status.Teardown
	d := ts.Delivery
	if dec.Decision == v1alpha1.DecisionRejected {
		body := fmt.Sprintf("**Rejected** by `%s` through machinery-order-service: %s\n\nThe teardown pull request is closed; order `%s` and what it built stay.\n",
			dec.By, dec.Comment, o.Name)
		if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Git.Close(ctx, d.Repository, d.PullRequest.Number, d.Branch); err != nil {
			return ctrl.Result{}, fmt.Errorf("closing the teardown pull request: %w", err)
		}
		d.PullRequest.State = "closed"
		ts.Outcome = v1alpha1.TeardownWithdrawn
		msg := decisionText("teardown rejected", dec)
		meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{
			Type: ConditionTeardownApproval, Status: metav1.ConditionFalse, Reason: "Rejected", Message: msg, ObservedGeneration: o.Generation,
		})
		r.setTeardown(o, metav1.ConditionFalse, "Rejected", msg)
		from := ts.FromPhase
		if from == "" {
			from = v1alpha1.PhaseReady
		}
		SetPhaseEvent(o, from, v1alpha1.EventTeardownRejected, msg+"; teardown pull request closed")
		log.FromContext(ctx).Info("teardown rejected", "order", o.Name, "by", dec.By, "pr", d.PullRequest.URL)
		return ctrl.Result{}, nil
	}
	return r.approvedPR(ctx, o, pr, approvedJob{
		dec: dec, action: v1alpha1.ActionTeardown, event: v1alpha1.EventTeardownApproved,
		merge: mergeJob{d: d, condition: ConditionTeardownApproval, opened: v1alpha1.PhaseTeardownPROpen, what: "teardown pull request", label: "approval"},
		verb:  "teardown approved", after: "teardown merged after approval",
		effect: "The service merges this pull request once its checks pass; the fleet repo's delete-claim-xr.yaml then **deletes** the resource.",
	})
}
