package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
)

// pool gives cluster machinery a pool with room for two small orders.
func (e *env) pool(t *testing.T, mut func(*v1alpha1.CapacityPool)) {
	t.Helper()
	mem := func(s string) v1alpha1.Resources { return v1alpha1.Resources{"memory": resource.MustParse(s)} }
	p := v1alpha1.CapacityPool{
		Name: "p", Match: v1alpha1.CapacityMatch{Templates: []string{"native-vm-labda-vsphere"}}, Total: mem("8Gi"),
		Demand: v1alpha1.CapacityDemand{Parameter: "size", Values: map[string]v1alpha1.Resources{
			"small": mem("4Gi"), "large": mem("8Gi"), "huge": mem("16Gi"),
		}},
	}
	if mut != nil {
		mut(&p)
	}
	e.updateCluster(t, func(mc *v1alpha1.ManagementCluster) {
		mc.Spec.Capacity = &v1alpha1.Capacity{Pools: []v1alpha1.CapacityPool{p}}
	})
}

func (e *env) updateCluster(t *testing.T, mut func(*v1alpha1.ManagementCluster)) {
	t.Helper()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mut(mc)
	if err := e.c.Update(context.Background(), mc); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the controller's cache
}

func (e *env) cancel(t *testing.T, id string) {
	t.Helper()
	o := &v1alpha1.Order{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Patch(context.Background(), o, client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"cancel":true}}`))); err != nil {
		t.Fatal(err)
	}
}

func position(n int) func(*v1alpha1.Order) bool {
	return func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseWaitingForCapacity && o.Status.Capacity != nil && o.Status.Capacity.Position == n
	}
}

// TestCapacityQueue: orders that do not fit wait in their order, without
// anything in git; a small one does not pass a large one; a freed place
// goes to the first.
func TestCapacityQueue(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	e.pool(t, nil)
	const a, b, large, small = "ord-0000000000a1", "ord-0000000000a2", "ord-0000000000a3", "ord-0000000000a4"
	e.order(t, a, `{"name":"a","size":"small"}`)
	o := e.wait(t, a, "PROpen", phase(v1alpha1.PhasePROpen))
	if c := o.Status.Capacity; c == nil || c.Pool != "p" || c.AdmittedAt == nil || c.WaitingSince != nil {
		t.Errorf("capacity of an order that fits: %+v", c)
	}
	if countEvent(o, v1alpha1.EventWaitingForCapacity) != 0 {
		t.Error("an order that fits waited")
	}
	time.Sleep(1100 * time.Millisecond) // creationTimestamp has seconds
	e.order(t, large, `{"name":"large","size":"large"}`)
	o = e.wait(t, large, "position 1", position(1))
	if !strings.Contains(o.Status.Message, "needs memory 8Gi (4Gi free); position 1") {
		t.Errorf("message %q", o.Status.Message)
	}
	if o.Status.Delivery != nil {
		t.Errorf("a waiting order has a delivery: %+v", o.Status.Delivery)
	}
	time.Sleep(1100 * time.Millisecond)
	e.order(t, small, `{"name":"small","size":"small"}`)
	e.wait(t, small, "position 2", position(2)) // 4Gi are free
	time.Sleep(500 * time.Millisecond)
	if n := len(e.git.Pulls()); n != 1 {
		t.Errorf("%d pull requests while two orders wait, want 1", n)
	}

	// a goes: all of the pool is free, for the large one alone
	e.cancel(t, a)
	o = e.wait(t, large, "PROpen", phase(v1alpha1.PhasePROpen))
	if countEvent(o, v1alpha1.EventCapacityAvailable) != 1 || o.Status.Capacity.WaitingSince == nil || o.Status.Capacity.AdmittedAt == nil {
		t.Errorf("after the wait: %+v %+v", o.Status.Capacity, o.Status.History)
	}
	e.wait(t, small, "position 1", position(1))

	// cancelling the first of the queue lets nobody else wait for it
	time.Sleep(1100 * time.Millisecond)
	e.order(t, b, `{"name":"b","size":"small"}`)
	e.wait(t, b, "position 2", position(2))
	e.cancel(t, small)
	o = e.wait(t, small, "Cancelled", phase(v1alpha1.PhaseCancelled))
	if o.Status.Delivery != nil {
		t.Error("a cancelled wait left something in git")
	}
	e.wait(t, b, "position 1", position(1))

	// the inbox: told once, settled when it went on
	waits := 0
	for _, m := range e.sent.For(large) {
		if strings.Contains(m.Title, "waits for capacity") {
			waits++
		}
	}
	if waits != 1 {
		t.Errorf("%d messages about the wait, want 1", waits)
	}
	var msgs v1alpha1.MessageList
	if err := e.c.List(context.Background(), &msgs, client.MatchingLabels{v1alpha1.OrderIDKey: large}); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs.Items {
		if m.Spec.Event == v1alpha1.EventWaitingForCapacity && m.Status.DoneAt == nil {
			t.Error("the message about the wait is still open")
		}
	}
}

// TestCapacityBurst: many orders at once never take more than there is.
func TestCapacityBurst(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	e.pool(t, nil)
	ids := []string{"ord-0000000000b1", "ord-0000000000b2", "ord-0000000000b3", "ord-0000000000b4", "ord-0000000000b5", "ord-0000000000b6"}
	for i, id := range ids {
		e.order(t, id, `{"name":"b`+string(rune('1'+i))+`","size":"small"}`)
	}
	settledIn := func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhasePROpen || o.Status.Phase == v1alpha1.PhaseWaitingForCapacity
	}
	for _, id := range ids {
		e.wait(t, id, "open or waiting", settledIn)
	}
	time.Sleep(time.Second)
	open := 0
	for _, id := range ids {
		if e.wait(t, id, "open or waiting", settledIn).Status.Phase == v1alpha1.PhasePROpen {
			open++
		}
	}
	if open != 2 || len(e.git.Pulls()) != 2 {
		t.Errorf("%d orders and %d pull requests open, want 2", open, len(e.git.Pulls()))
	}
}

// TestCapacityEnds: too large, a full pool that rejects, and maxWait.
func TestCapacityEnds(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	e.pool(t, func(p *v1alpha1.CapacityPool) { p.MaxWait = &metav1.Duration{Duration: 2 * time.Second} })
	const huge, first, late, refused, back = "ord-0000000000c1", "ord-0000000000c2", "ord-0000000000c3", "ord-0000000000c4", "ord-0000000000c5"
	e.order(t, huge, `{"name":"huge","size":"huge"}`)
	if o := e.wait(t, huge, "Failed", phase(v1alpha1.PhaseFailed)); !strings.Contains(o.Status.Message, "larger than capacity pool p") {
		t.Errorf("too large: %q", o.Status.Message)
	}
	e.order(t, first, `{"name":"first","size":"large"}`)
	e.wait(t, first, "PROpen", phase(v1alpha1.PhasePROpen))
	e.order(t, late, `{"name":"late","size":"small"}`)
	e.wait(t, late, "waiting", phase(v1alpha1.PhaseWaitingForCapacity))
	if o := e.wait(t, late, "Cancelled", phase(v1alpha1.PhaseCancelled)); !strings.Contains(o.Status.Message, "no capacity in pool p within 2s") {
		t.Errorf("maxWait: %q", o.Status.Message)
	}

	e.pool(t, func(p *v1alpha1.CapacityPool) { p.WhenFull = v1alpha1.WhenFullReject })
	e.order(t, refused, `{"name":"refused","size":"small"}`)
	if o := e.wait(t, refused, "Failed", phase(v1alpha1.PhaseFailed)); !strings.Contains(o.Status.Message, "no capacity in pool p: needs memory 4Gi") {
		t.Errorf("reject: %q", o.Status.Message)
	}

	// a pool that goes lets its orders go
	e.pool(t, nil)
	e.order(t, back, `{"name":"back","size":"small"}`)
	e.wait(t, back, "waiting", phase(v1alpha1.PhaseWaitingForCapacity))
	e.updateCluster(t, func(mc *v1alpha1.ManagementCluster) { mc.Spec.Capacity = nil })
	e.wait(t, back, "PROpen", phase(v1alpha1.PhasePROpen))
}

// TestCapacityLifetime: neither the wait nor the build uses up the
// lifetime, and an order whose lifetime is shorter than its wait is not
// cancelled by it.
func TestCapacityLifetime(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	e.pool(t, nil)
	ctx := context.Background()
	const first, id = "ord-0000000000d1", "ord-0000000000d2"
	e.order(t, first, `{"name":"first","size":"large"}`)
	e.wait(t, first, "PROpen", phase(v1alpha1.PhasePROpen))
	intake := time.Now().Truncate(time.Second)
	const life = 5 * time.Second
	limit := metav1.NewTime(intake.Add(time.Hour))
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "default"},
		Spec: v1alpha1.OrderSpec{
			Template: "native-vm-labda-vsphere", Parameters: &runtime.RawExtension{Raw: []byte(`{"name":"life","size":"small"}`)},
			Placement: v1alpha1.Placement{ManagementCluster: "machinery"}, RequestedBy: "user:default/persona-developer",
			Lifetime: &v1alpha1.OrderLifetime{Requested: metav1.Duration{Duration: life}, Source: "orderer",
				ExpiresAt: metav1.NewTime(intake.Add(life)), Limit: &limit},
		},
	}
	if err := e.c.Create(ctx, o); err != nil {
		t.Fatal(err)
	}
	e.wait(t, id, "waiting", phase(v1alpha1.PhaseWaitingForCapacity))
	time.Sleep(time.Until(intake.Add(life + time.Second)))
	o = e.wait(t, id, "still waiting", phase(v1alpha1.PhaseWaitingForCapacity))
	if o.ExpiresAt() != nil {
		t.Errorf("a waiting order expires at %s", o.ExpiresAt())
	}
	e.cancel(t, first)
	o = e.wait(t, id, "PROpen", phase(v1alpha1.PhasePROpen))
	lt := o.Spec.Lifetime
	if lt.StartedAt == nil || !lt.StartedAt.Equal(o.Status.Capacity.AdmittedAt) || !lt.ExpiresAt.Equal(&metav1.Time{Time: lt.StartedAt.Add(life)}) {
		t.Errorf("lifetime after the wait: %+v", lt)
	}
	if moved := lt.StartedAt.Sub(intake); lt.Limit.Sub(limit.Time) != moved {
		t.Errorf("limit moved by %s, the start by %s", lt.Limit.Sub(limit.Time), moved)
	}
	open := *lt.StartedAt
	e.git.Merge(o.Status.Delivery.PullRequest.Number)
	time.Sleep(1200 * time.Millisecond)
	e.machinery.Set("NativeVsphereVM", "default", "life-vm", machinery.Resource{Ready: true, Address: "10.0.0.8"})
	o = e.wait(t, id, "started anew at Ready", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Spec.Lifetime.StartedAt.After(open.Time)
	})
	at := *o.Spec.Lifetime.StartedAt
	if !o.Spec.Lifetime.ExpiresAt.Equal(&metav1.Time{Time: at.Add(life)}) {
		t.Errorf("lifetime at Ready: %+v", o.Spec.Lifetime)
	}

	// the CRD: limit does not move without a later start
	bad := o.DeepCopy()
	bad.Spec.Lifetime.Limit = &metav1.Time{Time: bad.Spec.Lifetime.Limit.Add(time.Hour)}
	if err := e.c.Patch(ctx, bad, client.MergeFrom(o)); err == nil || !strings.Contains(err.Error(), "limit moves only with a later startedAt") {
		t.Errorf("limit moved alone: %v", err)
	}
	e.wait(t, id, "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
}
