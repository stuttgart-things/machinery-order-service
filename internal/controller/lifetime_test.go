package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
)

// hasEvent reports whether the order's timeline has an entry with event.
func hasEvent(event string) func(*v1alpha1.Order) bool {
	return func(o *v1alpha1.Order) bool { return countEvent(o, event) > 0 }
}

func countEvent(o *v1alpha1.Order, event string) int {
	n := 0
	for _, h := range o.Status.History {
		if h.Event == event {
			n++
		}
	}
	return n
}

// extend moves the order's expiry to to, as the API does.
func extend(t *testing.T, e *env, id string, to time.Time) error {
	t.Helper()
	o := &v1alpha1.Order{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	lt := o.Spec.Lifetime
	lt.Extensions = append(lt.Extensions, v1alpha1.LifetimeExtension{
		By: "user:default/patrick", At: metav1.Now(), From: lt.ExpiresAt, To: metav1.NewTime(to),
	})
	lt.ExpiresAt = metav1.NewTime(to)
	return e.c.Update(context.Background(), o)
}

// TestLifetime: an order with spec.lifetime (#30) is warned, its teardown
// is asked for once it runs out and waits for a human, reminded about,
// withdrawn by an extension (inside warnBefore: no second warning) and
// asked for again at the new expiry. A human
// who closes the expiry teardown keeps the order.
func TestLifetime(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Lifetime = &v1alpha1.Lifetime{WarnBefore: &metav1.Duration{Duration: 4 * time.Second}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	// the CRD refuses a default above the max
	bad := mc.DeepCopy()
	bad.Spec.Lifetime = &v1alpha1.Lifetime{Default: &metav1.Duration{Duration: 2 * time.Hour}, Max: &metav1.Duration{Duration: time.Hour}}
	if err := e.c.Update(ctx, bad); err == nil || !strings.Contains(err.Error(), "default must not exceed max") {
		t.Errorf("default > max: %v", err)
	}

	const id = "ord-00000000001f"
	now := time.Now().Truncate(time.Second)
	limit := metav1.NewTime(now.Add(time.Hour))
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "default"},
		Spec: v1alpha1.OrderSpec{
			Template:    "native-vm-labda-vsphere",
			Parameters:  &runtime.RawExtension{Raw: []byte(`{"name":"life","size":"small"}`)},
			Placement:   v1alpha1.Placement{ManagementCluster: "machinery"},
			RequestedBy: "user:default/patrick",
			Lifetime: &v1alpha1.OrderLifetime{
				Requested: metav1.Duration{Duration: 8 * time.Second}, Source: "orderer",
				ExpiresAt: metav1.NewTime(now.Add(8 * time.Second)), Limit: &limit,
			},
		},
	}
	if err := e.c.Create(ctx, o); err != nil {
		t.Fatal(err)
	}
	o = e.wait(t, id, "PROpen", phase(v1alpha1.PhasePROpen))
	if pr := pullOn(e, "vm-life"); !strings.Contains(pr.Body, "**Lifetime:** 8s, until ") {
		t.Errorf("order PR body:\n%s", pr.Body)
	}
	if o.Status.ExpiresAt == nil || !o.Status.ExpiresAt.Equal(&o.Spec.Lifetime.ExpiresAt) {
		t.Errorf("status.expiresAt %v", o.Status.ExpiresAt)
	}
	// the CRD: no shorter lifetime, none past the limit
	short := o.DeepCopy()
	short.Spec.Lifetime.ExpiresAt = metav1.NewTime(now)
	if err := e.c.Update(ctx, short); err == nil || !strings.Contains(err.Error(), "lifetime is fixed at intake") {
		t.Errorf("shortened: %v", err)
	}
	past := o.DeepCopy()
	past.Spec.Lifetime.ExpiresAt = metav1.NewTime(now.Add(2 * time.Hour))
	if err := e.c.Update(ctx, past); err == nil || !strings.Contains(err.Error(), "expiresAt must not be after limit") {
		t.Errorf("past the limit: %v", err)
	}

	e.git.Merge(o.Status.Delivery.PullRequest.Number)
	e.machinery.Set("NativeVsphereVM", "default", "life-vm", machinery.Resource{Ready: true, Address: "10.0.0.9"})
	o = e.wait(t, id, "warned", hasEvent(v1alpha1.EventExpiryWarning))
	if o.Status.Phase != v1alpha1.PhaseReady && o.Status.Phase != v1alpha1.PhaseBuilding && o.Status.Phase != v1alpha1.PhaseApplied && o.Status.Phase != v1alpha1.PhaseMerged {
		t.Errorf("warned in %s", o.Status.Phase)
	}

	// Runs out: the service asks for the teardown, a human merges.
	o = e.wait(t, id, "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
	if td := o.Spec.Teardown; td == nil || td.RequestedBy != controller.ServiceRequester || td.AutoMerge != nil ||
		!strings.HasPrefix(td.Reason, "expired: the order's lifetime ran out") {
		t.Fatalf("teardown %+v", td)
	}
	pr := pullOn(e, "delete-claim/life-vm")
	if !strings.Contains(pr.Body, "**Lifetime:** order `"+id+"` ran out") {
		t.Errorf("teardown PR body:\n%s", pr.Body)
	}
	e.wait(t, id, "reminded twice", func(o *v1alpha1.Order) bool { return countEvent(o, v1alpha1.EventExpiryReminder) >= 2 })

	// Extended: the service closes its teardown PR, the order stays. The
	// new expiry is within warnBefore (4s): the "extended" message names
	// it, no second "expires soon" (#117).
	if err := extend(t, e, id, time.Now().Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	o = e.wait(t, id, "withdrawn", hasEvent(v1alpha1.EventExpiryWithdrawn))
	if o.Status.Phase != v1alpha1.PhaseReady || o.Status.Teardown.Outcome != v1alpha1.TeardownWithdrawn || countEvent(o, v1alpha1.EventExtended) != 1 {
		t.Errorf("phase %s teardown %+v history %+v", o.Status.Phase, o.Status.Teardown, o.Status.History)
	}
	if p := pullOn(e, "delete-claim/life-vm"); p.State != "closed" || p.Merged || len(p.Comments) == 0 || !strings.Contains(p.Comments[len(p.Comments)-1], "was extended") {
		t.Errorf("teardown PR %+v", p)
	}

	// Runs out again: attempt 2, without another warning.
	o = e.wait(t, id, "second teardown", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseTeardownPROpen && o.Spec.Teardown.Attempt == 2
	})
	if n := countEvent(o, v1alpha1.EventExpiryWarning); n != 1 {
		t.Errorf("%d warnings", n)
	}
	// A human closes it without an extension: the order stays, no third try.
	e.git.ClosePR(pullOn(e, "delete-claim/life-vm").Number)
	o = e.wait(t, id, "closed by a human", phase(v1alpha1.PhaseReady))
	time.Sleep(2 * time.Second)
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	if o.Spec.Teardown.Attempt != 2 || o.Status.Phase != v1alpha1.PhaseReady {
		t.Errorf("after the human closed it: attempt %d phase %s", o.Spec.Teardown.Attempt, o.Status.Phase)
	}

	var titles []string
	for _, m := range e.sent.For(id) {
		titles = append(titles, m.Title)
	}
	all := strings.Join(titles, "\n")
	for _, want := range []string{"expires soon", "expired, its teardown waits", "extended"} {
		if !strings.Contains(all, want) {
			t.Errorf("no message %q in:\n%s", want, all)
		}
	}
}
