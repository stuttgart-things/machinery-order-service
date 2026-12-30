package web_test

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func TestCapacityShown(t *testing.T) {
	now := metav1.Now()
	hist := []v1alpha1.PhaseTransition{{Phase: v1alpha1.PhaseOrdered, Time: now}, {Phase: v1alpha1.PhasePlaced, Time: now}}
	w := order("ord-w", "user:default/alice", v1alpha1.PhaseWaitingForCapacity)
	w.Status.History = append(hist, v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseWaitingForCapacity, Time: now, Message: "waiting"})
	w.Status.Capacity = &v1alpha1.CapacityStatus{Pool: "kata", Position: 2, Reason: "needs memory 8Gi (2Gi free)", WaitingSince: &now, Deadline: &now}
	p := order("ord-p", "user:default/alice", v1alpha1.PhasePlaced)
	p.Status.History = hist
	h, _ := handler(t, nil, w, p)

	_, d := get(t, h, "/orders/ui/orders/ord-w", nil)
	for _, want := range []string{
		`<li class="current"><strong>WaitingForCapacity</strong>`, "position 2", "needs memory 8Gi (2Gi free)",
		`<li class="todo"><strong>PROpen</strong>`, "Cancel order",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("waiting order without %q:\n%s", want, d)
		}
	}
	if _, d = get(t, h, "/orders/ui/orders/ord-p", nil); strings.Contains(d, "WaitingForCapacity") {
		t.Errorf("an order that never waited shows the phase:\n%s", d)
	}
}
