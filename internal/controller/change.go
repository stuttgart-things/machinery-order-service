package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"sort"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/approval"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
)

func (r *OrderReconciler) setChange(o *v1alpha1.Order, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{
		Type: ConditionChange, Status: status, Reason: reason, Message: msg, ObservedGeneration: o.Generation,
	})
}

// changeLines are "param: old -> new" for the parameters the revision
// changes against what is in git.
func changeLines(o *v1alpha1.Order, rv *v1alpha1.Revision) []string {
	cur := map[string]any{}
	if eff := o.EffectiveRendered(); eff != nil && eff.Parameters != nil {
		cur, _ = intake.Decode(eff.Parameters)
	}
	var lines []string
	if o.Spec.Change == nil || o.Spec.Change.Parameters == nil {
		return nil
	}
	asked, _ := intake.Decode(o.Spec.Change.Parameters)
	next, _ := intake.Decode(rv.Rendered.Parameters)
	keys := make([]string, 0, len(asked))
	for k := range asked {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if reflect.DeepEqual(cur[k], next[k]) {
			continue
		}
		old := "(default)"
		if v, ok := cur[k]; ok {
			old = fmt.Sprint(v)
		}
		lines = append(lines, fmt.Sprintf("%s: %s -> %v", k, old, next[k]))
	}
	return lines
}

// startChange opens the change-claim pull request of spec.change with the
// files of its revision (docs/adr/0009-change-an-order.md). Each file must
// still be on the base branch as the order last wrote it. A change that
// cannot be delivered does not fail the order: it stays where it is and
// the condition says why.
func (r *OrderReconciler) startChange(ctx context.Context, o *v1alpha1.Order) (ctrl.Result, error) {
	c := o.Spec.Change
	cs := &v1alpha1.ChangeStatus{Attempt: c.Attempt, FromPhase: o.Status.Phase}
	failed := func(msg string) (ctrl.Result, error) {
		cs.Outcome = v1alpha1.ChangeFailed
		o.Status.Change = cs
		r.setChange(o, metav1.ConditionFalse, "Failed", msg)
		o.Status.Message = "change failed: " + msg
		return ctrl.Result{}, nil
	}
	d, x, eff := o.Status.Delivery, o.Status.XRRef, o.EffectiveRendered()
	if d == nil || x == nil || eff == nil {
		return failed("the order has no delivery, XR or files to change")
	}
	rv := o.RevisionFor(c.Attempt)
	if rv == nil {
		return failed(fmt.Sprintf("spec.revisions has no revision for change %d", c.Attempt))
	}
	base := map[string]string{}
	for _, f := range eff.Files {
		base[f.Path] = f.Content
	}
	req := delivery.Request{
		Repository: d.Repository, BaseBranch: d.BaseBranch, OrderID: o.Name, Labels: []string{intake.ChangeLabel},
		Attempt: fmt.Sprintf("change-%d", c.Attempt),
	}
	var paths []string
	for _, f := range rv.Rendered.Files {
		old, ok := base[f.Path]
		if !ok {
			return failed(fmt.Sprintf("%s is not one of the order's files", f.Path))
		}
		if old == f.Content {
			continue
		}
		sum := sha256.Sum256([]byte(old))
		req.Files = append(req.Files, delivery.File{Path: f.Path, Content: f.Content, Replace: true, BaseSHA256: hex.EncodeToString(sum[:])})
		paths = append(paths, f.Path)
	}
	if len(req.Files) == 0 {
		return failed("the revision changes no file")
	}
	conv := intake.ChangeConventionFor(o, paths, changeLines(o, rv))
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	body := conv.Body
	if am := c.AutoMerge; am != nil {
		body += fmt.Sprintf("\n**Auto-merge:** the service merges this pull request once its checks pass "+
			"(rule `%s` of ManagementCluster %s, asked for by %s). Close it to stop the change.\n",
			am.Rule, mc.Name, c.RequestedBy)
	}
	approvable := approval.EnabledFor(mc, v1alpha1.ActionChange)
	if approvable {
		body += fmt.Sprintf("\n**Approval:** approve or reject the change of order `%s` through machinery-order-service "+
			"(rules of ManagementCluster %s with `actions: [change]`); the service then merges or closes this pull request. Merging or closing it here works as well.\n",
			o.Name, mc.Name)
	}
	req.Branch, req.Title, req.Body = conv.Branch, conv.Title, body
	res, err := r.Git.Open(ctx, req)
	if err != nil {
		var ce *delivery.ConflictError
		if errors.As(err, &ce) {
			return failed(ce.Msg)
		}
		return ctrl.Result{}, fmt.Errorf("change delivery: %w", err)
	}
	cs.Delivery = &v1alpha1.DeliveryStatus{
		Repository: d.Repository, BaseBranch: d.BaseBranch, Branch: conv.Branch, CommitSHA: res.CommitSHA,
		PullRequest: &v1alpha1.PullRequest{Number: res.PRNumber, URL: res.PRURL, State: "open"},
	}
	o.Status.Change = cs
	// a decision or merge on an earlier attempt says nothing about this one
	meta.RemoveStatusCondition(&o.Status.Conditions, ConditionChangeApproval)
	meta.RemoveStatusCondition(&o.Status.Conditions, ConditionChangeAutoMerge)
	msg := "change pull request " + res.PRURL
	r.setChange(o, metav1.ConditionUnknown, "PROpen", msg)
	if approvable && c.AutoMerge == nil {
		SetPhaseEvent(o, v1alpha1.PhaseChangePROpen, v1alpha1.EventChangeAwaitingApproval, msg+"; awaiting approval")
	} else {
		SetPhase(o, v1alpha1.PhaseChangePROpen, msg)
	}
	return ctrl.Result{RequeueAfter: r.PRPoll}, nil
}

// changeBack ends the change without a merge and returns the order to the
// phase it came from, with event (EventChangeWithdrawn or
// EventChangeRejected) on that entry.
func changeBack(o *v1alpha1.Order, outcome, reason, event, msg string, r *OrderReconciler) {
	cs := o.Status.Change
	from := v1alpha1.PhaseReady
	if cs != nil {
		cs.Outcome = outcome
		if cs.FromPhase != "" {
			from = cs.FromPhase
		}
	}
	r.setChange(o, metav1.ConditionFalse, reason, msg)
	SetPhaseEvent(o, from, event, msg)
}

// followChangePR follows the open change pull request: merged moves on to
// Changing with the revision in effect, closed withdraws the change.
func (r *OrderReconciler) followChangePR(ctx context.Context, o *v1alpha1.Order) (ctrl.Result, error) {
	cs := o.Status.Change
	if cs == nil || cs.Delivery == nil || cs.Delivery.PullRequest == nil {
		// Lost track (status edited): the change cannot be reopened blindly,
		// a branch may hold it. Back to where it came from; a person asks again.
		changeBack(o, v1alpha1.ChangeFailed, "Lost", v1alpha1.EventChangeWithdrawn, "change pull request unknown; request the change again", r)
		return ctrl.Result{}, nil
	}
	d := cs.Delivery
	pr, err := r.Git.PullRequest(ctx, d.Repository, d.PullRequest.Number)
	if err != nil {
		return ctrl.Result{}, err
	}
	d.PullRequest.State = pr.State
	switch pr.State {
	case "merged":
		d.MergeSHA = pr.MergeSHA
		r.deleteBranch(ctx, d)
		o.Status.Revision = cs.Attempt
		msg := fmt.Sprintf("change merged as %s; waiting for Flux and %s %s", short(pr.MergeSHA), o.Status.XRRef.Kind, o.Status.XRRef.Name)
		r.setChange(o, metav1.ConditionUnknown, "Applying", msg)
		SetPhase(o, v1alpha1.PhaseChanging, msg)
		return ctrl.Result{}, nil
	case "closed":
		r.deleteBranch(ctx, d)
		changeBack(o, v1alpha1.ChangeWithdrawn, "Withdrawn", v1alpha1.EventChangeWithdrawn, "change withdrawn: pull request closed without a merge", r)
		return ctrl.Result{}, nil
	}
	c := o.Spec.Change
	if c != nil && c.Decision != nil && c.Attempt == cs.Attempt {
		return r.changeDecided(ctx, o, pr)
	}
	if c != nil && c.AutoMerge != nil && c.Attempt == cs.Attempt {
		return r.autoMerge(ctx, o, pr, mergeJob{
			d: d, rule: c.AutoMerge.Rule, action: v1alpha1.ActionChange, rendered: revisionRendered(o, cs.Attempt),
			condition: ConditionChangeAutoMerge, opened: v1alpha1.PhaseChangePROpen, what: "change pull request",
		})
	}
	o.Status.Message = "change pull request " + d.PullRequest.URL + "; a human merges"
	if mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster); err == nil && approval.EnabledFor(mc, v1alpha1.ActionChange) {
		o.Status.Message = "change pull request " + d.PullRequest.URL + "; awaiting approval (or a human merges or closes it)"
	}
	return ctrl.Result{RequeueAfter: r.PRPoll}, nil
}

// revisionRendered is the render of change attempt n, nil without one.
func revisionRendered(o *v1alpha1.Order, n int) *v1alpha1.Rendered {
	if rv := o.RevisionFor(n); rv != nil {
		return &rv.Rendered
	}
	return nil
}

// changeDecided acts on spec.change.decision while the change pull request
// is open: a rejection closes it and the order goes back to where the
// change started, an approval merges it once its checks pass.
func (r *OrderReconciler) changeDecided(ctx context.Context, o *v1alpha1.Order, pr *delivery.PRState) (ctrl.Result, error) {
	dec, cs := o.Spec.Change.Decision, o.Status.Change
	d := cs.Delivery
	if dec.Decision == v1alpha1.DecisionRejected {
		body := fmt.Sprintf("**Rejected** by `%s` through machinery-order-service: %s\n\nThe change pull request is closed; order `%s` stays as it is.\n",
			dec.By, dec.Comment, o.Name)
		if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Git.Close(ctx, d.Repository, d.PullRequest.Number, d.Branch); err != nil {
			return ctrl.Result{}, fmt.Errorf("closing the change pull request: %w", err)
		}
		d.PullRequest.State = "closed"
		msg := decisionText("change rejected", dec)
		meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{
			Type: ConditionChangeApproval, Status: metav1.ConditionFalse, Reason: "Rejected", Message: msg, ObservedGeneration: o.Generation,
		})
		changeBack(o, v1alpha1.ChangeWithdrawn, "Rejected", v1alpha1.EventChangeRejected, msg+"; change pull request closed", r)
		log.FromContext(ctx).Info("change rejected", "order", o.Name, "by", dec.By, "pr", d.PullRequest.URL)
		return ctrl.Result{}, nil
	}
	return r.approvedPR(ctx, o, pr, approvedJob{
		dec: dec, action: v1alpha1.ActionChange, event: v1alpha1.EventChangeApproved,
		merge: mergeJob{d: d, condition: ConditionChangeApproval, opened: v1alpha1.PhaseChangePROpen, what: "change pull request", label: "approval",
			rendered: revisionRendered(o, cs.Attempt)},
		verb: "change approved", after: "change merged after approval",
		effect: "The service merges this pull request once its checks pass; Flux then applies the change in place.",
	})
}

// followChanging waits until Flux applied the change and machinery reports
// the XR ready again; then the order is Ready.
func (r *OrderReconciler) followChanging(ctx context.Context, o *v1alpha1.Order) (ctrl.Result, error) {
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	mcl, err := r.machineryFor(ctx, mc)
	if err != nil {
		return ctrl.Result{}, err
	}
	if mcl == nil {
		o.Status.Message = fmt.Sprintf("change merged; ManagementCluster %s names no machinery, so whether it is applied is unknown", mc.Name)
		return ctrl.Result{RequeueAfter: r.ReadyPoll}, nil
	}
	d := o.Status.Change.Delivery
	if mc.Spec.Flux != nil {
		applied, _, msg, err := r.fluxApplied(ctx, o, mc, mcl, d.Repository, d.MergeSHA)
		if err != nil || !applied {
			if msg != "" {
				o.Status.Message = "change merged; " + msg
			}
			return ctrl.Result{RequeueAfter: r.PRPoll}, err
		}
	}
	res, err := r.lookup(ctx, o, mcl)
	if err != nil {
		return ctrl.Result{}, err
	}
	x := o.Status.XRRef
	now := metav1.Now()
	if res.Found {
		ownerFromXR(o, res)
		o.Status.Live = &v1alpha1.LiveStatus{
			Found: true, Ready: res.Ready, StatusMessage: res.StatusMessage,
			Address: res.Address, Info: res.Info, ObservedAt: &now, LastSeenAt: &now,
		}
	}
	if !res.Found || !res.Ready {
		state := "not found"
		if res.Found {
			state = "not ready: " + res.StatusMessage
		}
		o.Status.Message = fmt.Sprintf("change applied; %s %s is %s", x.Kind, x.Name, state)
		return ctrl.Result{RequeueAfter: r.LivePoll}, nil
	}
	o.Status.Change.Outcome = v1alpha1.ChangeChanged
	msg := fmt.Sprintf("changed: %s %s is Ready", x.Kind, x.Name)
	r.setChange(o, metav1.ConditionTrue, "Changed", msg)
	SetPhaseEvent(o, v1alpha1.PhaseReady, v1alpha1.EventChanged, msg)
	return ctrl.Result{RequeueAfter: r.ReadyPoll}, nil
}
