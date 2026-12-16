package controller

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/layout"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/recovery"
)

// Restored reports whether o lost its status (#100): a backup tool (K10,
// Velero) restores an Order's spec, labels, annotations and finalizer, but
// neither its status (a subresource) nor its UID. Only the controller adds
// the finalizer, together with v1alpha1.UIDKey, so an Order with the
// finalizer, no phase and another UID in that annotation is not new. An
// Order whose first status update after the finalizer was lost carries its
// own UID and is not taken for one.
func Restored(o *v1alpha1.Order) bool {
	return o.Status.Phase == "" && controllerutil.ContainsFinalizer(o, v1alpha1.Finalizer) &&
		o.Annotations[v1alpha1.UIDKey] != string(o.UID)
}

// markUID records o's UID in v1alpha1.UIDKey; true when that changed o.
func markUID(o *v1alpha1.Order) bool {
	if o.Annotations[v1alpha1.UIDKey] == string(o.UID) {
		return false
	}
	if o.Annotations == nil {
		o.Annotations = map[string]string{}
	}
	o.Annotations[v1alpha1.UIDKey] = string(o.UID)
	return true
}

// restoredPrefix starts the timeline entry of a rebuilt status.
const restoredPrefix = "status lost (restored from a backup?), rebuilt from git: "

// restore rebuilds the status of a restored Order (Restored) from git, as
// recovery does for a missing Order (#4823), instead of replaying its
// phases: a replay announces every phase again and, for an order whose pull
// request was closed, opens a new one. The pass that calls it announces
// nothing (Reconcile).
//
//   - an open pull request of the order: PROpen, followed from there;
//   - the order's commit on the base branch and its XR file still there:
//     Recovered (notify.Rebuilt), then the live XR decides; an open teardown
//     pull request is followed (TeardownPROpen), a teardown without one is
//     taken as withdrawn;
//   - the commit, but the file is gone: Deleted;
//   - neither: Failed (cancelled, rejected or failed before its merge).
func (r *OrderReconciler) restore(ctx context.Context, o *v1alpha1.Order) (ctrl.Result, error) {
	if o.Spec.Recovered != nil || r.Repo == nil {
		// spec.recovered rebuilds the status anyway; without a repository
		// reader the order is replayed (its pull request is found again by
		// its Order-Id trailer).
		return r.step(ctx, o)
	}
	o.Status.OrderID = o.Name
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	rd := o.EffectiveRendered()
	if rd == nil {
		// an Order created with kubectl: its files were in the status
		if rd, err = intake.Render(ctx, r.Renderer, o, mc, ""); err != nil {
			return ctrl.Result{}, fmt.Errorf("rendering the restored order: %w", err)
		}
		o.Status.Rendered = rd
	}
	xr, err := intake.XRRef(rd)
	if err != nil {
		return fail(o, "restore", &intake.InvalidError{Msg: err.Error()})
	}
	if a := o.Spec.Adopted; a != nil {
		machinery.WithScope(xr, a.XRScope)
	}
	p := o.Spec.Placement
	o.Status.Placement = &p
	o.Status.XRRef = xr
	o.Status.Files = intake.Paths(rd)
	repo, base := recovery.Repository(mc)
	file := xrFile(rd, o.Name)

	pulls, err := r.Repo.OpenPulls(ctx, repo, base)
	if err != nil {
		return ctrl.Result{}, err
	}
	var own, teardown *delivery.OpenPR
	for i := range pulls {
		switch {
		case pulls[i].OrderID != o.Name:
		case strings.HasPrefix(pulls[i].Branch, recovery.TeardownBranchPrefix):
			teardown = &pulls[i]
		default:
			own = &pulls[i]
		}
	}
	if own != nil {
		o.Status.Delivery = &v1alpha1.DeliveryStatus{Repository: repo, BaseBranch: base, Branch: own.Branch,
			CommitSHA: own.HeadSHA, PullRequest: &v1alpha1.PullRequest{Number: own.Number, URL: own.URL, State: "open"}}
		meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{
			Type: ConditionDelivered, Status: metav1.ConditionTrue, Reason: "PullRequestOpened", Message: own.URL,
			ObservedGeneration: o.Generation,
		})
		SetPhase(o, v1alpha1.PhasePROpen, restoredPrefix+"pull request "+own.URL)
		return r.step(ctx, o)
	}

	origin, err := r.Repo.Origin(ctx, repo, base, file, o.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if origin == nil {
		SetPhase(o, v1alpha1.PhaseFailed, fmt.Sprintf("status lost (restored from a backup?): no open pull request of the order "+
			"and no commit of it on %s for %s, so it was cancelled, rejected or failed before its merge; order it again if it is still wanted",
			base, file))
		return ctrl.Result{}, nil
	}
	d := &v1alpha1.DeliveryStatus{Repository: repo, BaseBranch: base, MergeSHA: origin.CommitSHA}
	where := file
	if pr := origin.PullRequest; pr != nil {
		d.PullRequest = &v1alpha1.PullRequest{Number: origin.PRNumber, URL: pr.URL, State: "merged"}
		if pr.MergeSHA != "" {
			d.MergeSHA = pr.MergeSHA
		}
		where += " (" + pr.URL + ")"
	} else {
		where += " (commit " + short(origin.CommitSHA) + ")"
	}
	o.Status.Delivery = d
	text, ok, err := r.Repo.File(ctx, repo, base, file)
	if err != nil {
		return ctrl.Result{}, err
	}
	SetPhase(o, v1alpha1.PhaseRecovered, restoredPrefix+where)
	t := o.Spec.Teardown
	switch {
	case !ok || !carries(text, o.Name):
		if t != nil {
			o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: t.Attempt, FromPhase: v1alpha1.PhaseRecovered, Outcome: v1alpha1.TeardownDeleted}
		}
		SetPhase(o, v1alpha1.PhaseDeleted, fmt.Sprintf("%s no longer holds the order on %s: torn down", file, base))
	case t != nil && teardown != nil:
		o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: t.Attempt, FromPhase: v1alpha1.PhaseRecovered,
			Delivery: &v1alpha1.DeliveryStatus{Repository: repo, BaseBranch: base, Branch: teardown.Branch, CommitSHA: teardown.HeadSHA,
				PullRequest: &v1alpha1.PullRequest{Number: teardown.Number, URL: teardown.URL, State: "open"}}}
		msg := "restored with its open teardown pull request " + teardown.URL
		r.setTeardown(o, metav1.ConditionUnknown, "PROpen", msg)
		SetPhase(o, v1alpha1.PhaseTeardownPROpen, msg)
	case t != nil:
		// Closed unmerged or not opened yet: git cannot tell. Opening it
		// again could undo a rejection, so ask for a new attempt instead.
		o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: t.Attempt, FromPhase: v1alpha1.PhaseRecovered, Outcome: v1alpha1.TeardownWithdrawn}
		r.setTeardown(o, metav1.ConditionFalse, "Withdrawn",
			fmt.Sprintf("teardown attempt %d has no open pull request after the restore; ask for the teardown again if it is still wanted", t.Attempt))
	}
	return r.step(ctx, o)
}

// xrFile is the path of the order's XR file: the file with a document of
// the order that lives in it (stuttgart-things.com/source-path), else the
// first one.
func xrFile(rd *v1alpha1.Rendered, id string) string {
	for _, f := range rd.Files {
		docs, _ := layout.SplitDocuments(f.Content)
		for _, d := range docs {
			if d.Annotations[layout.AnnotationSourcePath] == f.Path && d.Annotations[v1alpha1.OrderIDKey] == id {
				return f.Path
			}
		}
	}
	if len(rd.Files) > 0 {
		return rd.Files[0].Path
	}
	return ""
}

// carries reports whether a document of text is annotated with order-id id.
func carries(text, id string) bool {
	docs, _ := layout.SplitDocuments(text)
	for _, d := range docs {
		if d.Annotations[v1alpha1.OrderIDKey] == id {
			return true
		}
	}
	return false
}

// adoptMessages makes o the owner of its inbox Messages that lost their
// owner in the restore (a backup tool restores them without
// ownerReferences, or with the old Order's UID), so they go with it again.
func (r *OrderReconciler) adoptMessages(ctx context.Context, o *v1alpha1.Order) {
	var list v1alpha1.MessageList
	if err := r.List(ctx, &list, client.InNamespace(o.Namespace), client.MatchingLabels{v1alpha1.OrderIDKey: o.Name}); err != nil {
		log.FromContext(ctx).Error(err, "restored messages not adopted")
		return
	}
	for i := range list.Items {
		m := &list.Items[i]
		if metav1.IsControlledBy(m, o) {
			continue
		}
		refs := m.OwnerReferences[:0]
		for _, ref := range m.OwnerReferences {
			if ref.Kind == "Order" && ref.Name == o.Name {
				continue // the Order before the restore
			}
			refs = append(refs, ref)
		}
		m.OwnerReferences = refs
		if err := controllerutil.SetControllerReference(o, m, r.Scheme()); err != nil {
			log.FromContext(ctx).Error(err, "restored message not adopted", "message", m.Name)
			continue
		}
		if err := r.Update(ctx, m); err != nil {
			log.FromContext(ctx).Error(err, "restored message not adopted", "message", m.Name)
		}
	}
}
