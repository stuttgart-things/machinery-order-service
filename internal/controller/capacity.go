package controller

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/capacity"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
)

// admit decides whether o may be delivered now
// (docs/adr/0010-wait-for-capacity.md). done is true when it may. Else the
// order waits (WaitingForCapacity), ended, or got its place just now: that
// is stored before anything is written to git, and the next pass delivers.
//
// Two orders never take the same place: orders are reconciled one at a
// time, by the leader only, and the others are read past the cache, so a
// place given in the pass before is seen.
func (r *OrderReconciler) admit(ctx context.Context, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) (done bool, res ctrl.Result, err error) {
	if o.Spec.Adopted != nil || capacity.Admitted(o) {
		return true, ctrl.Result{}, nil
	}
	waiting := o.Status.Phase == v1alpha1.PhaseWaitingForCapacity
	if mc.Spec.Capacity == nil && !waiting {
		return true, ctrl.Result{}, nil
	}
	rd := o.EffectiveRendered()
	if rd == nil {
		if rd, err = intake.Render(ctx, r.Renderer, o, mc, ""); err != nil {
			res, err = fail(o, "render", err)
			return false, res, err
		}
		o.Status.Rendered = rd
	}
	p := capacity.Pool(mc, o.Spec.Template, rd)
	if p == nil {
		if waiting {
			// the pool went while the order waited
			return false, r.admitted(ctx, o, "no capacity pool applies any more"), nil
		}
		return true, ctrl.Result{}, nil
	}
	d, err := capacity.Demand(p, rd)
	if err != nil {
		// Configuration: it can be put right while the order waits.
		return false, r.waitForCapacity(o, p, nil, capacity.Decision{Reason: err.Error()}), nil
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var list v1alpha1.OrderList
	if err := reader.List(ctx, &list, client.InNamespace(o.Namespace)); err != nil {
		return false, ctrl.Result{}, fmt.Errorf("reading the orders of capacity pool %s: %w", p.Name, err)
	}
	for i := range list.Items {
		if f := &list.Items[i]; f.Name == o.Name && f.ResourceVersion != o.ResourceVersion {
			// o is from a cache that is behind: decide on the current one
			return false, ctrl.Result{RequeueAfter: conflictRetry}, nil
		}
	}
	dec := capacity.Decide(mc, p, o, d, list.Items, time.Now())
	switch {
	case dec.Never != "":
		SetPhase(o, v1alpha1.PhaseFailed, dec.Never)
		return false, ctrl.Result{}, nil
	case dec.Admit:
		o.Status.Capacity = capacityStatus(o, p, d)
		return false, r.admitted(ctx, o, "capacity in pool "+p.Name), nil
	case !waiting && capacity.WhenFull(p) == v1alpha1.WhenFullReject:
		if !dec.Full {
			// only its turn is missing: that is a matter of moments
			o.Status.Message = fmt.Sprintf("capacity pool %s: %s", p.Name, dec.Reason)
			return false, ctrl.Result{RequeueAfter: r.PRPoll}, nil
		}
		SetPhase(o, v1alpha1.PhaseFailed, fmt.Sprintf("no capacity in pool %s: %s", p.Name, dec.Reason))
		return false, ctrl.Result{}, nil
	}
	return false, r.waitForCapacity(o, p, d, dec), nil
}

// capacityStatus is o's status.capacity for pool p, with the start of its
// wait kept.
func capacityStatus(o *v1alpha1.Order, p *v1alpha1.CapacityPool, d v1alpha1.Resources) *v1alpha1.CapacityStatus {
	c := &v1alpha1.CapacityStatus{Pool: p.Name, Demand: d.DeepCopy()}
	if old := o.Status.Capacity; old != nil {
		c.WaitingSince = old.WaitingSince
	}
	return c
}

// admitted gives o its place. An order that waited goes back to Placed.
func (r *OrderReconciler) admitted(ctx context.Context, o *v1alpha1.Order, why string) ctrl.Result {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	c := o.Status.Capacity
	c.AdmittedAt, c.Position, c.Reason, c.Deadline = &now, 0, "", nil
	if c.WaitingSince == nil {
		o.Status.Message = why
	} else {
		SetPhaseEvent(o, v1alpha1.PhasePlaced, v1alpha1.EventCapacityAvailable, fmt.Sprintf("%s after waiting %s; the pull request follows",
			why, lifetime.Format(now.Sub(c.WaitingSince.Time).Round(time.Second))))
	}
	log.FromContext(ctx).Info("order admitted", "order", o.Name, "pool", c.Pool)
	return ctrl.Result{RequeueAfter: conflictRetry}
}

// waitForCapacity keeps o in the queue of p, or cancels it once it waited
// for the pool's maxWait.
func (r *OrderReconciler) waitForCapacity(o *v1alpha1.Order, p *v1alpha1.CapacityPool, d v1alpha1.Resources, dec capacity.Decision) ctrl.Result {
	c := capacityStatus(o, p, d)
	now := time.Now()
	if c.WaitingSince == nil {
		since := metav1.NewTime(now.Truncate(time.Second))
		c.WaitingSince = &since
	}
	deadline := metav1.NewTime(c.WaitingSince.Add(capacity.MaxWait(p)))
	c.Deadline, c.Position, c.Reason = &deadline, dec.Position, dec.Reason
	o.Status.Capacity = c
	if o.Status.XRRef == nil {
		// for the messages: "MicroVM demo waits"
		if x, err := intake.XRRef(o.EffectiveRendered()); err == nil {
			o.Status.XRRef = x
		}
	}
	if gaveUp(o, now) {
		return ctrl.Result{}
	}
	msg := fmt.Sprintf("waiting for capacity in pool %s: %s", p.Name, dec.Reason)
	if dec.Position > 0 {
		msg += fmt.Sprintf("; position %d", dec.Position)
	}
	SetPhaseEvent(o, v1alpha1.PhaseWaitingForCapacity, v1alpha1.EventWaitingForCapacity, msg)
	return r.untilDeadline(o, now)
}

// gaveUp cancels an order that waited past its deadline.
func gaveUp(o *v1alpha1.Order, now time.Time) bool {
	c := o.Status.Capacity
	if c == nil || c.WaitingSince == nil || c.Deadline == nil || now.Before(c.Deadline.Time) {
		return false
	}
	SetPhase(o, v1alpha1.PhaseCancelled, fmt.Sprintf("no capacity in pool %s within %s (%s)",
		c.Pool, lifetime.Format(c.Deadline.Sub(c.WaitingSince.Time)), c.Reason))
	return true
}

func (r *OrderReconciler) untilDeadline(o *v1alpha1.Order, now time.Time) ctrl.Result {
	after := r.PRPoll
	if c := o.Status.Capacity; c != nil && c.Deadline != nil {
		if d := c.Deadline.Sub(now); d < after {
			after = max(d, time.Second)
		}
	}
	return ctrl.Result{RequeueAfter: after}
}

// changeCapacity says why the running change of o does not fit into its
// pool, "" when it does. The API checked the same; this is for what
// happened since.
func (r *OrderReconciler) changeCapacity(ctx context.Context, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, next *v1alpha1.Rendered) (string, error) {
	if capacity.Pool(mc, o.Spec.Template, next) == nil {
		return "", nil
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var list v1alpha1.OrderList
	if err := reader.List(ctx, &list, client.InNamespace(o.Namespace)); err != nil {
		return "", err
	}
	return capacity.ChangeRefused(mc, o, next, list.Items, time.Now()), nil
}

// startLifetime counts the lifetime of an order in a capacity pool anew
// when it left the queue, and once more when it is Ready for the first
// time, so neither the wait nor the build uses it up
// (docs/adr/0010-wait-for-capacity.md). It reports whether it changed the
// order.
func (r *OrderReconciler) startLifetime(ctx context.Context, o *v1alpha1.Order) (bool, error) {
	c, lt := o.Status.Capacity, o.Spec.Lifetime
	if c == nil || lt == nil || c.AdmittedAt == nil || o.Status.Phase.Terminal() || o.TornDown() || o.TeardownRunning() {
		return false, nil
	}
	var at *metav1.Time
	if c.WaitingSince != nil {
		at = c.AdmittedAt
	}
	if t := firstReady(o); t != nil {
		at = t
	}
	if at == nil || !lifetime.Start(lt, at.Time) {
		return false, nil
	}
	if err := r.Update(ctx, o); err != nil {
		return false, err
	}
	log.FromContext(ctx).Info("lifetime started anew", "order", o.Name, "from", rfc(*at), "until", rfc(lt.ExpiresAt))
	return true, nil
}

// firstReady is when o was Ready for the first time, nil when it was not.
func firstReady(o *v1alpha1.Order) *metav1.Time {
	for i := range o.Status.History {
		if o.Status.History[i].Phase == v1alpha1.PhaseReady {
			return &o.Status.History[i].Time
		}
	}
	return nil
}
