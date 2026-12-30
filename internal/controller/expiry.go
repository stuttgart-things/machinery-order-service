package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/automerge"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
)

// ServiceRequester is the requester of what the service asks for itself:
// the teardown of an expired order (#27, #30).
const ServiceRequester = v1alpha1.ServiceRequester

// MaxExpiryReminders is how often the service reminds about the open
// teardown pull request of an expired order (#30).
const MaxExpiryReminders = 3

// ExpiryReminderEvery is how long it waits between them.
const ExpiryReminderEvery = 24 * time.Hour

func rfc(t metav1.Time) string { return t.UTC().Format(time.RFC3339) }

// expiredNote says when and why the order ran out.
func expiredNote(o *v1alpha1.Order) string {
	if o.ExpiresByLifetime() {
		return fmt.Sprintf("expired: the order's lifetime ran out at %s", rfc(*o.ExpiresAt()))
	}
	return fmt.Sprintf("expired: the lifetime under auto-merge rule %s ran out at %s",
		o.Spec.AutoMerge.Rule, rfc(*o.ExpiresAt()))
}

// cancelNote says why an order before its merge is to be cancelled: asked
// for, or ran out. "" when neither.
func cancelNote(o *v1alpha1.Order) string {
	switch {
	case o.Spec.Cancel:
		return "cancelled"
	case o.ExpiredAt(time.Now()):
		return expiredNote(o)
	}
	return ""
}

// expiryTeardown reports whether o's current teardown is the one the
// service asked for when the order ran out.
func expiryTeardown(o *v1alpha1.Order) bool {
	t := o.Spec.Teardown
	return t != nil && t.RequestedBy == ServiceRequester
}

// expiryArmed reports whether o's expiry still applies: it has one, the
// order is not over or torn down, and no teardown stands in its way. A
// running teardown does; a withdrawn or failed one only when it was asked
// for at or after the current expiry (a human closed it on purpose, #27).
// One asked for before it (an extension came since, or the orderer changed
// their mind early) does not (#30).
func expiryArmed(o *v1alpha1.Order) bool {
	e := o.ExpiresAt()
	if e == nil || o.Status.Phase.Terminal() || o.TornDown() || o.Status.Phase == v1alpha1.PhaseTearingDown {
		return false
	}
	t := o.Spec.Teardown
	if t == nil {
		return true
	}
	if o.TeardownRunning() {
		return false
	}
	return t.RequestedAt != nil && t.RequestedAt.Before(e)
}

// expire asks for the teardown of a merged order whose lifetime ran out
// (spec.lifetime.expiresAt or spec.autoMerge.expiresAt), as the service.
// A lifetime teardown is never auto-merged: a human (or an approver,
// ADR 0007) decides it, whatever the order's auto-merge rule allows. Only
// the maxLifetime of an auto-merge rule (ADR 0002, persona test VMs) is
// still merged under that rule while it allows teardowns. It reports
// whether it changed the order.
func (r *OrderReconciler) expire(ctx context.Context, o *v1alpha1.Order) (bool, error) {
	// A running change is decided first (docs/adr/0009-change-an-order.md):
	// the expiry teardown follows once the order is back.
	if !o.ExpiredAt(time.Now()) || !expiryArmed(o) || !o.Status.Phase.Teardownable() || o.ChangeRunning() {
		return false, nil
	}
	now := metav1.Now()
	attempt := 1
	if o.Spec.Teardown != nil {
		attempt = o.Spec.Teardown.Attempt + 1
	}
	t := &v1alpha1.TeardownRequest{Attempt: attempt, RequestedBy: ServiceRequester, RequestedAt: &now, Reason: expiredNote(o)}
	if am := o.Spec.AutoMerge; am != nil && !o.ExpiresByLifetime() {
		mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
		if err != nil {
			return false, err
		}
		// Without the rule (removed, or no longer for teardowns) a human
		// merges; autoMerge checks the rule again while the PR is open.
		if rule := automerge.Rule(mc.Spec.AutoMerge, am.Rule); rule != nil && automerge.AllowsAction(*rule, v1alpha1.ActionTeardown) {
			t.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: rule.Name}
		}
	}
	o.Spec.Teardown = t
	if err := r.Update(ctx, o); err != nil {
		return false, err
	}
	return true, nil
}

// warnAt is when o is warned about its expiry, nil when it is not: only
// an order whose spec.lifetime is what runs out, once per expiry.
func warnAt(o *v1alpha1.Order, warnBefore time.Duration) *time.Time {
	if o.Status.Capacity != nil && firstReady(o) == nil {
		// Its lifetime counts anew once it is Ready (startLifetime).
		return nil
	}
	if o.Spec.Lifetime == nil || !o.ExpiresByLifetime() || warnBefore <= 0 || !expiryArmed(o) {
		return nil
	}
	e := o.ExpiresAt()
	if st := o.Status.Lifetime; st != nil && st.WarnedFor != nil && st.WarnedFor.Equal(e) {
		return nil
	}
	w := e.Add(-warnBefore)
	return &w
}

func lifetimeStatus(o *v1alpha1.Order) *v1alpha1.LifetimeStatus {
	if o.Status.Lifetime == nil {
		o.Status.Lifetime = &v1alpha1.LifetimeStatus{}
	}
	return o.Status.Lifetime
}

// AddNote records an event within the current phase in the timeline (a
// warning, an extension, a reminder). An entry with an event is announced
// (notify.Messages), unlike a plain note.
func AddNote(o *v1alpha1.Order, event, msg string) {
	o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{
		Phase: o.Status.Phase, Time: metav1.Now(), Message: msg, Event: event,
	})
}

// lifetimeNotes keeps the timeline in step with spec.lifetime (#30): an
// entry per extension, the warning before the expiry. It returns when to
// look again for the warning (zero: no need).
func (r *OrderReconciler) lifetimeNotes(ctx context.Context, o *v1alpha1.Order) time.Duration {
	lt := o.Spec.Lifetime
	if lt == nil || o.Status.Phase == "" || o.Status.Phase.Terminal() {
		return 0
	}
	st := lifetimeStatus(o)
	extended := st.Extensions < len(lt.Extensions)
	for ; st.Extensions < len(lt.Extensions); st.Extensions++ {
		x := lt.Extensions[st.Extensions]
		by := x.By
		if by == "" {
			by = "someone"
		}
		AddNote(o, v1alpha1.EventExtended, fmt.Sprintf("lifetime extended by %s to %s (was %s)", by, rfc(x.To), rfc(x.From)))
	}
	wb := lifetime.DefaultWarnBefore
	if mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster); err == nil {
		wb = lifetime.WarnBefore(mc.Spec.Lifetime)
	}
	now := time.Now()
	if extended && o.ExpiresByLifetime() && !now.Before(o.ExpiresAt().Add(-wb)) {
		// Extended, but the new expiry is still within warnBefore: the
		// "extended" message already names it, a second "expires soon"
		// would only repeat it (#117). A later expiry, outside the
		// window, is warned about again when it comes close.
		st.WarnedFor = o.ExpiresAt().DeepCopy()
	}
	w := warnAt(o, wb)
	if w == nil {
		return 0
	}
	if now.Before(*w) {
		return w.Sub(now)
	}
	e := *o.ExpiresAt()
	if now.Before(e.Time) {
		AddNote(o, v1alpha1.EventExpiryWarning, fmt.Sprintf("expires at %s (in %s); extend it to keep it, else its teardown is asked for then",
			rfc(e), lifetime.Format(e.Sub(now).Round(time.Minute))))
	}
	st.WarnedFor = e.DeepCopy()
	return 0
}

// withdrawExpiry closes the service's own teardown pull request of an
// order whose lifetime was extended since (#30). It reports whether it
// did.
func (r *OrderReconciler) withdrawExpiry(ctx context.Context, o *v1alpha1.Order, d *v1alpha1.DeliveryStatus) (bool, error) {
	if !expiryTeardown(o) || o.Spec.Lifetime == nil || o.ExpiredAt(time.Now()) {
		return false, nil
	}
	ts := o.Status.Teardown
	e := rfc(*o.ExpiresAt())
	if d != nil && d.PullRequest != nil && d.PullRequest.State == "open" {
		body := fmt.Sprintf("The lifetime of order `%s` was extended to %s: the service closes its teardown pull request; what the order built stays.\n", o.Name, e)
		if err := r.Git.Comment(ctx, d.Repository, d.PullRequest.Number, body); err != nil {
			return false, err
		}
		if err := r.Git.Close(ctx, d.Repository, d.PullRequest.Number, d.Branch); err != nil {
			return false, fmt.Errorf("closing the teardown pull request: %w", err)
		}
		d.PullRequest.State = "closed"
	}
	ts.Outcome = v1alpha1.TeardownWithdrawn
	msg := "teardown withdrawn: the lifetime was extended to " + e
	r.setTeardown(o, metav1.ConditionFalse, "Extended", msg)
	meta.RemoveStatusCondition(&o.Status.Conditions, ConditionTeardownApproval)
	from := ts.FromPhase
	if from == "" {
		from = v1alpha1.PhaseReady
	}
	SetPhaseEvent(o, from, v1alpha1.EventExpiryWithdrawn, msg)
	log.FromContext(ctx).Info("expiry teardown withdrawn", "order", o.Name, "until", e)
	return true, nil
}

// remindExpiry reminds about the open teardown pull request of an expired
// order that waits for a human: every ExpiryReminderEvery, at most
// MaxExpiryReminders times per teardown.
func (r *OrderReconciler) remindExpiry(o *v1alpha1.Order, d *v1alpha1.DeliveryStatus) {
	t := o.Spec.Teardown
	if !expiryTeardown(o) || o.Spec.Lifetime == nil || t.AutoMerge != nil || d == nil || d.PullRequest == nil {
		return
	}
	st := lifetimeStatus(o)
	if st.ReminderAttempt != t.Attempt {
		st.ReminderAttempt, st.Reminders, st.RemindedAt = t.Attempt, 0, nil
	}
	if st.Reminders >= MaxExpiryReminders {
		return
	}
	every := r.ExpiryReminderEvery
	if every <= 0 {
		every = ExpiryReminderEvery
	}
	last := t.RequestedAt
	if st.RemindedAt != nil {
		last = st.RemindedAt
	}
	if last != nil && time.Since(last.Time) < every {
		return
	}
	now := metav1.Now()
	st.Reminders++
	st.RemindedAt = &now
	AddNote(o, v1alpha1.EventExpiryReminder, fmt.Sprintf("expired at %s; its teardown pull request #%d is still open (reminder %d of %d): merge it, or extend the order to keep it",
		rfc(*o.ExpiresAt()), d.PullRequest.Number, st.Reminders, MaxExpiryReminders))
}

// skipExpiryTeardown ends a pending expiry teardown without a pull request
// when the lifetime was extended before it was opened.
func skipExpiryTeardown(o *v1alpha1.Order) bool {
	if !expiryTeardown(o) || o.Spec.Lifetime == nil || o.ExpiredAt(time.Now()) {
		return false
	}
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: o.Spec.Teardown.Attempt, FromPhase: o.Status.Phase, Outcome: v1alpha1.TeardownWithdrawn}
	o.Status.Message = "teardown not opened: the lifetime was extended to " + rfc(*o.ExpiresAt())
	return true
}

// untilExpiry shortens res so the order is looked at again when it runs
// out, or when it is to be warned (warn > 0).
func untilExpiry(o *v1alpha1.Order, res ctrl.Result, warn time.Duration) ctrl.Result {
	shorten := func(d time.Duration) {
		if d <= 0 {
			d = time.Second
		}
		if res.RequeueAfter == 0 || d < res.RequeueAfter {
			res.RequeueAfter = d
		}
	}
	if warn > 0 {
		shorten(warn)
	}
	if e := o.ExpiresAt(); e != nil && expiryArmed(o) && !o.ChangeRunning() {
		shorten(time.Until(e.Time))
	}
	return res
}

// withExpiry adds the expiry to the message of an order that has one and
// has not run out yet, and keeps status.expiresAt.
func withExpiry(o *v1alpha1.Order) {
	e := o.ExpiresAt()
	if e == nil || o.Status.Phase.Terminal() || o.TornDown() {
		o.Status.ExpiresAt = nil
	} else if o.Status.ExpiresAt == nil || !o.Status.ExpiresAt.Equal(e) {
		o.Status.ExpiresAt = e.DeepCopy()
	}
	if e == nil || !expiryArmed(o) || o.ExpiredAt(time.Now()) {
		return
	}
	// Steps that keep the phase leave the message as it was, suffix included.
	if suffix := fmt.Sprintf(" (expires %s)", rfc(*e)); !strings.HasSuffix(o.Status.Message, suffix) {
		o.Status.Message = stripExpiry(o.Status.Message) + suffix
	}
}

// stripExpiry drops an earlier expiry suffix (before an extension).
func stripExpiry(msg string) string {
	if i := strings.LastIndex(msg, " (expires "); i >= 0 && strings.HasSuffix(msg, ")") {
		return msg[:i]
	}
	return msg
}
