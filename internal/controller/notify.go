package controller

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/notify"
)

// notifyTimeout bounds one pitch; the reconcile waits for it.
const notifyTimeout = 5 * time.Second

// notify pitches the messages for the timeline entries of o from index from
// on (#72). Best effort: a failure is logged, the order goes on.
func (r *OrderReconciler) notify(ctx context.Context, o *v1alpha1.Order, from int) {
	if r.Notify == nil {
		return
	}
	msgs := notify.Messages(o, from, r.PublicURL)
	if len(msgs) == 0 {
		return
	}
	logger := log.FromContext(ctx)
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
