package capacity

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

var t0 = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func res(memory, disk string) v1alpha1.Resources {
	return v1alpha1.Resources{"memory": resource.MustParse(memory), "disk": resource.MustParse(disk)}
}

func cluster() *v1alpha1.ManagementCluster {
	return &v1alpha1.ManagementCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "m"},
		Spec: v1alpha1.ManagementClusterSpec{Capacity: &v1alpha1.Capacity{Pools: []v1alpha1.CapacityPool{{
			Name:  "kata",
			Match: v1alpha1.CapacityMatch{Templates: []string{"micro-vm"}, Parameters: map[string]string{"cluster": "kata"}},
			Total: res("26Gi", "140Gi"),
			Demand: v1alpha1.CapacityDemand{Parameter: "size", Values: map[string]v1alpha1.Resources{
				"S": res("4Gi", "20Gi"), "M": res("8Gi", "40Gi"), "XL": res("64Gi", "40Gi"),
				"odd": {"gpu": resource.MustParse("1")},
			}},
		}}}},
	}
}

func rendered(size, cluster string) *v1alpha1.Rendered {
	return &v1alpha1.Rendered{Parameters: &runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"size":%q,"cluster":%q}`, size, cluster))}}
}

// order number n (its age) of size in phase.
func order(n int, size string, phase v1alpha1.Phase) v1alpha1.Order {
	o := v1alpha1.Order{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("o%02d", n), CreationTimestamp: metav1.NewTime(t0.Add(time.Duration(n) * time.Minute))}}
	o.Spec.Template = "micro-vm"
	o.Spec.Placement.ManagementCluster = "m"
	o.Spec.Rendered = rendered(size, "kata")
	o.Status.Phase = phase
	return o
}

func TestPoolMatches(t *testing.T) {
	mc := cluster()
	for _, tt := range []struct {
		name, template string
		rd             *v1alpha1.Rendered
		want           bool
	}{
		{"match", "micro-vm", rendered("S", "kata"), true},
		{"other template", "vm", rendered("S", "kata"), false},
		{"other parameter", "micro-vm", rendered("S", "else"), false},
		{"parameter missing", "micro-vm", &v1alpha1.Rendered{Parameters: &runtime.RawExtension{Raw: []byte(`{"size":"S"}`)}}, false},
		{"not rendered", "micro-vm", nil, false},
	} {
		if got := Pool(mc, tt.template, tt.rd) != nil; got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if Pool(&v1alpha1.ManagementCluster{}, "micro-vm", rendered("S", "kata")) != nil {
		t.Error("a cluster without capacity has a pool")
	}
}

func TestDemandGaps(t *testing.T) {
	p := &cluster().Spec.Capacity.Pools[0]
	if d, err := Demand(p, rendered("M", "kata")); err != nil || d["memory"] != resource.MustParse("8Gi") {
		t.Errorf("M: %v %v", d, err)
	}
	for size, want := range map[string]string{"L": "no demand for size=L", "odd": "names gpu"} {
		if _, err := Demand(p, rendered(size, "kata")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", size, err)
		}
	}
	if _, err := Demand(p, &v1alpha1.Rendered{}); err == nil || !strings.Contains(err.Error(), "no parameter size") {
		t.Errorf("no size: %v", err)
	}
}

func TestHolds(t *testing.T) {
	at := metav1.NewTime(t0)
	for _, tt := range []struct {
		name string
		mut  func(*v1alpha1.Order)
		want bool
	}{
		{"new", func(o *v1alpha1.Order) { o.Status.Phase = "" }, false},
		{"placed", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhasePlaced }, false},
		{"admitted", func(o *v1alpha1.Order) {
			o.Status.Phase = v1alpha1.PhasePlaced
			o.Status.Capacity = &v1alpha1.CapacityStatus{AdmittedAt: &at}
		}, true},
		{"waiting", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseWaitingForCapacity }, false},
		{"open, from before the pool", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhasePROpen }, true},
		{"ready", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseReady }, true},
		{"tearing down", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseTearingDown }, true},
		{"deleted", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseDeleted }, false},
		{"cancelled", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseCancelled }, false},
		{"dismissed", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseDismissed }, false},
		{"failed before the merge", func(o *v1alpha1.Order) { o.Status.Phase = v1alpha1.PhaseFailed }, false},
		{"failed after the merge", func(o *v1alpha1.Order) {
			o.Status.Phase = v1alpha1.PhaseFailed
			o.Status.Delivery = &v1alpha1.DeliveryStatus{MergeSHA: "abc"}
		}, true},
		{"recovered, no status yet", func(o *v1alpha1.Order) { o.Status.Phase = ""; o.Spec.Recovered = &v1alpha1.RecoveredFrom{} }, true},
		{"restored, no status yet", func(o *v1alpha1.Order) {
			o.Status.Phase = ""
			o.UID = "new"
			o.Annotations = map[string]string{v1alpha1.UIDKey: "old"}
		}, true},
	} {
		o := order(1, "S", "")
		tt.mut(&o)
		if got := Holds(&o); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestDecide(t *testing.T) {
	mc := cluster()
	p := &mc.Spec.Capacity.Pools[0]
	ready, waiting := v1alpha1.PhaseReady, v1alpha1.PhaseWaitingForCapacity
	three := []v1alpha1.Order{order(1, "M", ready), order(2, "M", ready), order(3, "M", ready)}
	decide := func(o v1alpha1.Order, others ...v1alpha1.Order) Decision {
		d, err := Demand(p, o.Spec.Rendered)
		if err != nil {
			t.Fatal(err)
		}
		return Decide(mc, p, &o, d, append(slices.Clone(others), o), t0)
	}

	if d := decide(order(9, "M", v1alpha1.PhasePlaced), three[:2]...); !d.Admit {
		t.Errorf("third M: %+v", d)
	}
	d := decide(order(9, "M", v1alpha1.PhasePlaced), three...)
	if d.Admit || !d.Full || d.Position != 1 || d.Reason != "needs memory 8Gi (2Gi free), disk 40Gi (20Gi free)" && d.Reason != "needs disk 40Gi (20Gi free), memory 8Gi (2Gi free)" {
		t.Errorf("fourth M: %+v", d)
	}
	if d := decide(order(9, "XL", v1alpha1.PhasePlaced)); d.Never == "" || !strings.Contains(d.Never, "memory 64Gi of 26Gi") {
		t.Errorf("XL: %+v", d)
	}
	// an S fits next to two M, but an older M waits: strictly in order
	small := order(9, "S", v1alpha1.PhasePlaced)
	// 2M+S = 20Gi: 6Gi free, enough for an S, not for the waiting M
	held := []v1alpha1.Order{three[0], three[1], order(3, "S", ready), order(5, "M", waiting)}
	if d := decide(small, held...); d.Admit || d.Full || d.Position != 2 {
		t.Errorf("S behind a waiting M: %+v", d)
	}
	// the older one goes first, whatever the list's order
	if d := decide(order(5, "M", waiting), order(6, "S", waiting), three[0], three[1]); !d.Admit {
		t.Errorf("first in the queue: %+v", d)
	}
	// neither a cancelled wait nor another cluster's orders count
	gone := order(4, "M", waiting)
	gone.Spec.Cancel = true
	other := order(4, "M", ready)
	other.Spec.Placement.ManagementCluster = "else"
	if d := decide(small, three[0], three[1], gone, other); !d.Admit {
		t.Errorf("cancelled and foreign orders count: %+v", d)
	}
	// an order that takes a place nobody can count blocks the pool
	if d := decide(small, order(1, "L", ready)); d.Admit || !strings.Contains(d.Reason, "order o01: ") {
		t.Errorf("uncounted order: %+v", d)
	}
	// one that does not exist yet comes last
	dem, _ := Demand(p, rendered("S", "kata"))
	if d := Decide(mc, p, nil, dem, []v1alpha1.Order{order(5, "S", "")}, t0); d.Admit || d.Full || d.Position != 2 {
		t.Errorf("new order: %+v", d)
	}
}

func TestChangeRefused(t *testing.T) {
	mc := cluster()
	ready := v1alpha1.PhaseReady
	o := order(1, "S", ready)
	full := []v1alpha1.Order{o, order(2, "M", ready), order(3, "M", ready), order(4, "S", ready)}
	if why := ChangeRefused(mc, &o, rendered("M", "kata"), full, t0); !strings.Contains(why, "memory 8Gi (6Gi free)") {
		t.Errorf("S to M in a full pool: %q", why)
	}
	if why := ChangeRefused(mc, &o, rendered("M", "kata"), full[:3], t0); why != "" {
		t.Errorf("S to M with room: %q", why)
	}
	if why := ChangeRefused(mc, &o, rendered("M", "kata"), append(full[:2:2], order(5, "M", v1alpha1.PhaseWaitingForCapacity)), t0); !strings.Contains(why, "other orders wait") {
		t.Errorf("S to M before a waiting order: %q", why)
	}
	m := order(2, "M", ready)
	if why := ChangeRefused(mc, &m, rendered("S", "kata"), full, t0); why != "" {
		t.Errorf("M to S: %q", why)
	}
}

// A running change holds the larger of both sizes.
func TestRunningChangeHoldsTheLarger(t *testing.T) {
	mc := cluster()
	o := order(1, "S", v1alpha1.PhaseChangePROpen)
	o.Spec.Change = &v1alpha1.ChangeRequest{Attempt: 1}
	o.Spec.Revisions = []v1alpha1.Revision{{Attempt: 1, Rendered: *rendered("M", "kata")}}
	u := Count(mc, &mc.Spec.Capacity.Pools[0], []v1alpha1.Order{o}, "", t0)
	if q := u.Used["memory"]; q.String() != "8Gi" {
		t.Errorf("used %s, want 8Gi", q.String())
	}
}

func TestInfos(t *testing.T) {
	mc := cluster()
	in := Infos(mc, []v1alpha1.Order{order(1, "M", v1alpha1.PhaseReady), order(2, "S", v1alpha1.PhaseWaitingForCapacity)}, t0)
	if len(in) != 1 {
		t.Fatalf("%+v", in)
	}
	free, used := in[0].Free["memory"], in[0].Used["memory"]
	if !in[0].Ready || in[0].Waiting != 1 || free.String() != "18Gi" || used.String() != "8Gi" || in[0].WhenFull != "wait" || in[0].MaxWait.Duration != 24*time.Hour {
		t.Errorf("%+v", in[0])
	}
	if in := Infos(mc, []v1alpha1.Order{order(1, "L", v1alpha1.PhaseReady)}, t0); in[0].Ready || in[0].Message == "" {
		t.Errorf("uncounted: %+v", in[0])
	}
}
