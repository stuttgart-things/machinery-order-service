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

// approved records the approval once (a pull request comment and a note in
// the history), then merges the pull request the way auto-merge does: once
// its checks pass, pinned to the head SHA, with the cluster's method. The
// approval rule must still be there, and the head must still be the commit
// that was approved; otherwise a human decides.
func (r *OrderReconciler) approved(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState) (ctrl.Result, error) {
	dec, d := o.Spec.Decision, o.Status.Delivery
	wait := ctrl.Result{RequeueAfter: r.PRPoll}
	job := mergeJob{d: d, condition: ConditionApproval, opened: v1alpha1.PhasePROpen, what: "pull request", label: "approval"}
	set, note := job.notes(o)
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if meta.FindStatusCondition(o.Status.Conditions, ConditionApproval) == nil {
		body := fmt.Sprintf("**Approved** by `%s` (rule `%s` of ManagementCluster %s) through machinery-order-service.",
			dec.By, dec.Rule, mc.Name)
		if dec.Comment != "" {
			body += "\n\n> " + dec.Comment
		}
		body += "\n\nThe service merges this pull request once its checks pass.\n"
		if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
			return ctrl.Result{}, err
		}
		msg := decisionText("approved", dec)
		o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{
			Phase: o.Status.Phase, Time: metav1.Now(), Message: msg, Event: v1alpha1.EventApproved,
		})
		set(metav1.ConditionUnknown, "Approved", msg)
		log.FromContext(ctx).Info("order approved", "order", o.Name, "by", dec.By, "rule", dec.Rule)
	}
	rule := approval.Rule(mc, dec.Rule)
	switch {
	case rule == nil:
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s is no longer on ManagementCluster %s; a human merges", dec.Rule, mc.Name))
		note(fmt.Sprintf("stopped, rule %s is gone; a human merges", dec.Rule))
		return wait, nil
	case !approval.Covers(*rule, o.Spec.Template):
		set(metav1.ConditionFalse, "RuleGone", fmt.Sprintf("rule %s no longer covers template %s; a human merges", rule.Name, o.Spec.Template))
		note(fmt.Sprintf("stopped, rule %s no longer covers the order; a human merges", rule.Name))
		return wait, nil
	case dec.CommitSHA != "" && pr.HeadSHA != dec.CommitSHA:
		set(metav1.ConditionFalse, "HeadMoved", fmt.Sprintf("the pull request changed since the approval (approved %s, head %s); a human decides",
			short(dec.CommitSHA), short(pr.HeadSHA)))
		note("stopped, the pull request changed since the approval; a human decides")
		return wait, nil
	}
	method := approval.Method(mc)
	return r.mergeWhenGreen(ctx, o, pr, job, method, func(passed string) string {
		return fmt.Sprintf("merged after approval by %s (%s, rule %s, %s)", dec.By, method, rule.Name, passed)
	})
}
