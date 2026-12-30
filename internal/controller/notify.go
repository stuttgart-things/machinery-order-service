package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/notify"
	"github.com/stuttgart-things/machinery-order-service/internal/usage"
)

// notifyTimeout bounds one pitch; the reconcile waits for it.
const notifyTimeout = 5 * time.Second

// notify puts the messages for the timeline entries of o from index from
// on into the inbox (#73) and pitches them to homerun2 (#72). Best effort:
// a failure is logged, the order goes on.
func (r *OrderReconciler) notify(ctx context.Context, o *v1alpha1.Order, from int) {
	r.settleMessages(ctx, o, from)
	msgs := notify.Messages(o, from, r.PublicURL)
	if len(msgs) == 0 {
		return
	}
	logger := log.FromContext(ctx)
	for _, m := range msgs {
		if err := r.store(ctx, o, m); err != nil {
			logger.Error(err, "order message not stored in the inbox", "title", m.Title)
		}
	}
	if r.Notify == nil {
		return
	}
	t, ok, err := r.notifyTarget(ctx, o)
	if err != nil {
		logger.Error(err, "order messages not sent")
		return
	}
	if !ok {
		return
	}
	for _, m := range msgs {
		sctx, cancel := context.WithTimeout(ctx, notifyTimeout)
		err := r.Notify.Send(sctx, t, m)
		cancel()
		if err != nil {
			logger.Error(err, "order message not sent", "title", m.Title)
			continue
		}
		logger.Info("order message sent", "title", m.Title, "to", m.AssigneeName)
	}
}

// store writes m as a Message owned by o, named after the timeline entry,
// so a repeated step does not store it twice.
func (r *OrderReconciler) store(ctx context.Context, o *v1alpha1.Order, m notify.Message) error {
	msg := &v1alpha1.Message{
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-%d", o.Name, m.Seq), Namespace: o.Namespace,
			Labels: map[string]string{v1alpha1.OrderIDKey: o.Name},
		},
		Spec: v1alpha1.MessageSpec{
			OrderID: o.Name, Recipient: m.AssigneeName, RequestedBy: o.Spec.RequestedBy,
			Phase: m.Phase, Event: m.Event, Title: m.Title, Text: m.Message, Severity: m.Severity, URL: m.URL,
			Time: o.Status.History[m.Seq].Time,
		},
	}
	if len(msg.Spec.Text) > 20000 {
		msg.Spec.Text = msg.Spec.Text[:20000]
	}
	if err := controllerutil.SetControllerReference(o, msg, r.Scheme()); err != nil {
		return err
	}
	err := r.Create(ctx, msg)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	// The same entry stored before (a repeated step), or one of the
	// timeline the Order had before a restore (#100): its history starts
	// again at 0, the restored Messages keep their names.
	old := &v1alpha1.Message{}
	if gerr := r.Get(ctx, client.ObjectKeyFromObject(msg), old); gerr != nil {
		return gerr
	}
	if old.Spec.Phase == msg.Spec.Phase && old.Spec.Time.Equal(&msg.Spec.Time) {
		return nil
	}
	msg.Name = fmt.Sprintf("%s-%d-%s", o.Name, m.Seq, shortUID(o))
	msg.ResourceVersion = ""
	if err := r.Create(ctx, msg); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// settleMessages marks the order's "waiting for approval" messages done once the
// order no longer waits for that decision (#113): approved, rejected,
// cancelled, merged or closed. Without it the message stayed unread in the
// inbox of an order that had long ended. from is the first timeline entry
// the status update added; nothing is listed when none of them can end a
// wait. Best effort, like the rest of notify.
func (r *OrderReconciler) settleMessages(ctx context.Context, o *v1alpha1.Order, from int) {
	if !waited(o.Status.History) || from >= len(o.Status.History) {
		return
	}
	var list v1alpha1.MessageList
	if err := r.List(ctx, &list, client.InNamespace(o.Namespace), client.MatchingLabels{v1alpha1.OrderIDKey: o.Name}); err != nil {
		log.FromContext(ctx).Error(err, "order messages not settled")
		return
	}
	now := metav1.Now()
	for i := range list.Items {
		m := &list.Items[i]
		if m.Status.DoneAt != nil || m.Spec.OrderID != o.Name || !settled(o, m.Spec.Event) {
			continue
		}
		m.Status.DoneAt = &now
		if err := r.Status().Update(ctx, m); err != nil {
			log.FromContext(ctx).Error(err, "order message not settled", "message", m.Name)
		}
	}
}

// waited: the timeline has a wait that ends: for an approval (of the order,
// a teardown or a change) or for capacity.
func waited(history []v1alpha1.PhaseTransition) bool {
	for _, h := range history {
		switch h.Event {
		case v1alpha1.EventAwaitingApproval, v1alpha1.EventTeardownAwaitingApproval, v1alpha1.EventChangeAwaitingApproval,
			v1alpha1.EventWaitingForCapacity:
			return true
		}
	}
	return false
}

// settled reports whether a message of event asked for an approval the
// order no longer waits for: it has a decision, or it left the phase that
// waits (merged, closed, cancelled, failed). Messages of other events ask
// for nothing.
func settled(o *v1alpha1.Order, event string) bool {
	switch event {
	case v1alpha1.EventWaitingForCapacity:
		return o.Status.Phase != v1alpha1.PhaseWaitingForCapacity
	case v1alpha1.EventAwaitingApproval:
		return o.Status.Phase != v1alpha1.PhasePROpen || o.Spec.Decision != nil
	case v1alpha1.EventTeardownAwaitingApproval:
		return o.Status.Phase != v1alpha1.PhaseTeardownPROpen || (o.Spec.Teardown != nil && o.Spec.Teardown.Decision != nil)
	case v1alpha1.EventChangeAwaitingApproval:
		// every change attempt waits anew; a message of an earlier attempt
		// was settled when that attempt left ChangePROpen
		return o.Status.Phase != v1alpha1.PhaseChangePROpen || (o.Spec.Change != nil && o.Spec.Change.Decision != nil)
	}
	return false
}

// shortUID is the first part of o's UID, for names that must differ from
// those of an Order of the same name before.
func shortUID(o *v1alpha1.Order) string {
	u := string(o.UID)
	if i := strings.IndexByte(u, '-'); i > 0 {
		return u[:i]
	}
	return u
}

// notifyTarget is the order's cluster's omni-pitcher, else the global one;
// ok is false when nothing is to be sent.
func (r *OrderReconciler) notifyTarget(ctx context.Context, o *v1alpha1.Order) (notify.Target, bool, error) {
	global := r.Homerun
	name := o.Spec.Placement.ManagementCluster
	if name == "" {
		return global, global.URL != "", nil
	}
	mc, err := r.cluster(ctx, name)
	if err != nil || mc.Spec.Notifications == nil {
		// a cluster that is gone has no settings of its own
		return global, global.URL != "", nil
	}
	n := mc.Spec.Notifications
	switch {
	case n.Disabled:
		return notify.Target{}, false, nil
	case n.Homerun == nil:
		return global, global.URL != "", nil
	}
	t := notify.Target{URL: n.Homerun.URL}
	if ref := n.Homerun.TokenSecretRef; ref != nil {
		ns, key := ref.Namespace, ref.Key
		if ns == "" {
			ns = r.Namespace
		}
		if key == "" {
			key = "token"
		}
		sec := &corev1.Secret{}
		if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, sec); err != nil {
			return t, false, err
		}
		t.Token = strings.TrimSpace(string(sec.Data[key]))
	}
	return t, true, nil
}

// refreshUsage keeps status.usage in step with the order (#72): rendered
// while it is Ready, gone once the XR is. RenderedAt moves only when the
// text does.
func (r *OrderReconciler) refreshUsage(ctx context.Context, o *v1alpha1.Order) {
	if o.Status.Phase != v1alpha1.PhaseReady {
		if o.Status.Phase == v1alpha1.PhaseDeleted {
			o.Status.Usage = nil
		}
		return
	}
	mc, err := r.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		// the runtime part does without the cluster
		mc = nil
	}
	ps, rerr := usage.Parts(o, mc)
	why := ""
	if rerr != nil {
		why = rerr.Error()
	}
	text := usage.Join(ps)
	parts := make([]v1alpha1.UsagePart, len(ps))
	for i, p := range ps {
		parts[i] = v1alpha1.UsagePart{Kind: p.Kind, Audience: p.Audience, Title: p.Title, Text: p.Text}
	}
	// An order rendered before status.usage.parts existed gets them on its
	// next reconcile; RenderedAt stays, the text did not change.
	if u := o.Status.Usage; u != nil && u.Text == text && u.Error == why {
		if !slices.Equal(u.Parts, parts) {
			u.Parts = parts
		}
		return
	}
	o.Status.Usage = &v1alpha1.UsageStatus{Text: text, Error: why, Parts: parts, RenderedAt: metav1.Now()}
}
