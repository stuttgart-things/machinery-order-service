// Package capacity decides whether an order fits into its capacity pool
// (docs/adr/0010-wait-for-capacity.md). A pool is configured on the
// ManagementCluster (spec.capacity). The service adds up the demand of its
// own orders and compares it with the pool's total; it measures nothing.
// Orders that do not fit queue per pool, strictly first come, first served.
package capacity

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/targetclusters"
)

// DefaultMaxWait is how long an order waits in a pool without maxWait.
const DefaultMaxWait = 24 * time.Hour

// MaxWait is how long an order waits in p at most.
func MaxWait(p *v1alpha1.CapacityPool) time.Duration {
	if p.MaxWait == nil || p.MaxWait.Duration <= 0 {
		return DefaultMaxWait
	}
	return p.MaxWait.Duration
}

// Pool is the first pool of mc for an order of template with the rendered
// parameters rd; nil when none applies.
func Pool(mc *v1alpha1.ManagementCluster, template string, rd *v1alpha1.Rendered) *v1alpha1.CapacityPool {
	if mc == nil || mc.Spec.Capacity == nil || rd == nil {
		return nil
	}
	params := targetclusters.Params(rd)
	for i := range mc.Spec.Capacity.Pools {
		p := &mc.Spec.Capacity.Pools[i]
		if !slices.Contains(p.Match.Templates, template) {
			continue
		}
		ok := true
		for k, want := range p.Match.Parameters {
			if got, has := params[k]; !has || fmt.Sprint(got) != want {
				ok = false
				break
			}
		}
		if ok {
			return p
		}
	}
	return nil
}

// Demand is what an order with the rendered parameters rd takes from p. An
// error is a gap in the pool's configuration.
func Demand(p *v1alpha1.CapacityPool, rd *v1alpha1.Rendered) (v1alpha1.Resources, error) {
	name := p.Demand.Parameter
	v, ok := targetclusters.Params(rd)[name]
	if !ok || v == nil {
		return nil, fmt.Errorf("capacity pool %s: the order has no parameter %s to tell its size", p.Name, name)
	}
	d, ok := p.Demand.Values[fmt.Sprint(v)]
	if !ok {
		return nil, fmt.Errorf("capacity pool %s has no demand for %s=%v (spec.capacity of the ManagementCluster)", p.Name, name, v)
	}
	for _, r := range names(d) {
		if _, ok := p.Total[r]; !ok {
			return nil, fmt.Errorf("capacity pool %s: the demand of %s=%v names %s, its total does not", p.Name, name, v, r)
		}
	}
	return d, nil
}

// Holds reports whether o takes its place in a pool: from the moment it was
// admitted until what it built is gone. An order from before the pool, a
// recovered and an adopted one count without having been admitted: what
// they stand for exists.
func Holds(o *v1alpha1.Order) bool {
	switch o.Status.Phase {
	case v1alpha1.PhaseCancelled, v1alpha1.PhaseDismissed, v1alpha1.PhaseDeleted:
		return false
	case v1alpha1.PhaseFailed:
		// failed after its merge: its files are in git
		return o.Status.Delivery != nil && o.Status.Delivery.MergeSHA != "" && !o.TornDown()
	case "":
		// no status: rebuilt from git (recovered), or lost in a restore,
		// where nobody knows yet what it built
		return o.Spec.Recovered != nil || o.Spec.Adopted != nil || (o.Annotations[v1alpha1.UIDKey] != "" && o.Annotations[v1alpha1.UIDKey] != string(o.UID))
	case v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhaseWaitingForCapacity:
		return o.Spec.Adopted != nil || Admitted(o)
	}
	return true
}

// Admitted reports whether o was given its place in a pool.
func Admitted(o *v1alpha1.Order) bool {
	return o.Status.Capacity != nil && o.Status.Capacity.AdmittedAt != nil
}

// queued reports whether o still wants a place: before its delivery, not
// admitted, and not about to be cancelled.
func queued(o *v1alpha1.Order, now time.Time) bool {
	switch o.Status.Phase {
	case "", v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhaseWaitingForCapacity:
		return !Holds(o) && !o.Spec.Cancel && !o.ExpiredAt(now) && o.DeletionTimestamp.IsZero()
	}
	return false
}

// before orders the queue: by intake, then by name.
func before(a, b *v1alpha1.Order) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

// Usage is what the orders do to a pool now.
type Usage struct {
	// Used is the demand of the orders that hold a place.
	Used v1alpha1.Resources
	// Queue are the orders that wait for one, in their order.
	Queue []*v1alpha1.Order
	// Err says why the pool cannot be counted: an order that holds a place
	// has no demand in the configuration.
	Err error
}

// Count adds up pool p of mc over orders, leaving out the order named
// except.
func Count(mc *v1alpha1.ManagementCluster, p *v1alpha1.CapacityPool, orders []v1alpha1.Order, except string, now time.Time) Usage {
	u := Usage{Used: v1alpha1.Resources{}}
	for i := range orders {
		o := &orders[i]
		if o.Name == except || o.Spec.Placement.ManagementCluster != mc.Name {
			continue
		}
		if queued(o, now) {
			if q := Pool(mc, o.Spec.Template, o.EffectiveRendered()); q != nil && q.Name == p.Name {
				u.Queue = append(u.Queue, o)
			}
			continue
		}
		if !Holds(o) {
			continue
		}
		d, err := held(mc, p, o)
		if err != nil {
			u.Err = fmt.Errorf("order %s: %w", o.Name, err)
			continue
		}
		add(u.Used, d)
	}
	sort.Slice(u.Queue, func(i, j int) bool { return before(u.Queue[i], u.Queue[j]) })
	return u
}

// held is what o takes from p: as it is in git, or as its running change
// will make it, whichever is more.
func held(mc *v1alpha1.ManagementCluster, p *v1alpha1.CapacityPool, o *v1alpha1.Order) (v1alpha1.Resources, error) {
	rds := []*v1alpha1.Rendered{o.EffectiveRendered()}
	if o.ChangeRunning() && o.Spec.Change != nil {
		if rv := o.RevisionFor(o.Spec.Change.Attempt); rv != nil {
			rds = append(rds, &rv.Rendered)
		}
	}
	out := v1alpha1.Resources{}
	for _, rd := range rds {
		if q := Pool(mc, o.Spec.Template, rd); q == nil || q.Name != p.Name {
			continue
		}
		d, err := Demand(p, rd)
		if err != nil {
			return nil, err
		}
		for r, q := range d {
			if have, ok := out[r]; !ok || q.Cmp(have) > 0 {
				out[r] = q.DeepCopy()
			}
		}
	}
	return out, nil
}

func add(sum, d v1alpha1.Resources) {
	for r, q := range d {
		s := sum[r]
		s.Add(q)
		sum[r] = s
	}
}

// Free is what is left of p's total, never less than nothing.
func Free(p *v1alpha1.CapacityPool, used v1alpha1.Resources) v1alpha1.Resources {
	out := v1alpha1.Resources{}
	for r, t := range p.Total {
		f := t.DeepCopy()
		f.Sub(used[r])
		if f.Sign() < 0 {
			f = *resource.NewQuantity(0, t.Format)
		}
		out[r] = f
	}
	return out
}

// Never says why demand d can never fit into p; "" when it can.
func Never(p *v1alpha1.CapacityPool, d v1alpha1.Resources) string {
	var over []string
	for _, r := range names(d) {
		q, t := d[r], p.Total[r]
		if q.Cmp(t) > 0 {
			over = append(over, fmt.Sprintf("%s %s of %s", r, q.String(), t.String()))
		}
	}
	if len(over) == 0 {
		return ""
	}
	return fmt.Sprintf("the order is larger than capacity pool %s: %s", p.Name, strings.Join(over, ", "))
}

// lacks says what is missing for demand d; "" when it fits.
func lacks(p *v1alpha1.CapacityPool, used, d v1alpha1.Resources) string {
	free := Free(p, used)
	var out []string
	for _, r := range names(d) {
		q, f := d[r], free[r]
		if q.Cmp(f) > 0 {
			out = append(out, fmt.Sprintf("%s %s (%s free)", r, q.String(), f.String()))
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "needs " + strings.Join(out, ", ")
}

// Decision is what happens to an order that wants a place.
type Decision struct {
	// Admit: it fits and it is its turn.
	Admit bool
	// Never: it can never fit (the reason).
	Never string
	// Full: what it takes is not free. False for an order that only has
	// others before it.
	Full bool
	// Reason is what it waits for, Position its place in the queue.
	Reason   string
	Position int
}

// Decide is the decision for an order with demand d in pool p. o is the
// order itself (its place in the queue), nil for one that does not exist
// yet and would come last.
func Decide(mc *v1alpha1.ManagementCluster, p *v1alpha1.CapacityPool, o *v1alpha1.Order, d v1alpha1.Resources, orders []v1alpha1.Order, now time.Time) Decision {
	if why := Never(p, d); why != "" {
		return Decision{Never: why}
	}
	name := ""
	if o != nil {
		name = o.Name
	}
	u := Count(mc, p, orders, name, now)
	ahead := 0
	for _, q := range u.Queue {
		if o == nil || before(q, o) {
			ahead++
		}
	}
	dec := Decision{Position: ahead + 1}
	if u.Err != nil {
		dec.Reason = "the pool cannot be counted: " + u.Err.Error()
		return dec
	}
	dec.Reason = lacks(p, u.Used, d)
	dec.Full = dec.Reason != ""
	switch {
	case ahead == 0 && dec.Reason == "":
		return Decision{Admit: true}
	case dec.Reason == "":
		dec.Reason = "orders before it wait for more"
	}
	return dec
}

// ChangeRefused says why order o cannot be changed to next: it would take
// more, and that does not fit or others wait for it. A change does not
// queue. "" when it can.
func ChangeRefused(mc *v1alpha1.ManagementCluster, o *v1alpha1.Order, next *v1alpha1.Rendered, orders []v1alpha1.Order, now time.Time) string {
	p := Pool(mc, o.Spec.Template, next)
	if p == nil {
		return ""
	}
	d, err := Demand(p, next)
	if err != nil {
		return err.Error()
	}
	have := v1alpha1.Resources{}
	if q := Pool(mc, o.Spec.Template, o.EffectiveRendered()); q != nil && q.Name == p.Name {
		if have, err = Demand(p, o.EffectiveRendered()); err != nil {
			return err.Error()
		}
	}
	more := false
	for r, q := range d {
		if q.Cmp(have[r]) > 0 {
			more = true
		}
	}
	if !more {
		return ""
	}
	u := Count(mc, p, orders, o.Name, now)
	if u.Err != nil {
		return fmt.Sprintf("capacity pool %s cannot be counted: %s", p.Name, u.Err)
	}
	if why := lacks(p, u.Used, d); why != "" {
		return fmt.Sprintf("no capacity in pool %s: %s", p.Name, why)
	}
	if n := len(u.Queue); n > 0 {
		return fmt.Sprintf("capacity pool %s: other orders wait for it (%d)", p.Name, n)
	}
	return ""
}

// Info is a pool as the API lists it.
type Info struct {
	Name       string            `json:"name"`
	Templates  []string          `json:"templates"`
	Parameters map[string]string `json:"parameters,omitempty"`
	// Total, Used and Free: what the orders may take together, what they
	// take now, and the rest.
	Total v1alpha1.Resources `json:"total"`
	Used  v1alpha1.Resources `json:"used"`
	Free  v1alpha1.Resources `json:"free"`
	// Waiting is how many orders wait.
	Waiting  int             `json:"waiting"`
	WhenFull string          `json:"whenFull"`
	MaxWait  metav1.Duration `json:"maxWait"`
	// Ready is false when the pool cannot be counted (Message says why); its
	// orders are refused until the configuration is right.
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
}

// Infos are the pools of mc with what orders take from them.
func Infos(mc *v1alpha1.ManagementCluster, orders []v1alpha1.Order, now time.Time) []Info {
	if mc.Spec.Capacity == nil {
		return nil
	}
	out := make([]Info, 0, len(mc.Spec.Capacity.Pools))
	for i := range mc.Spec.Capacity.Pools {
		p := &mc.Spec.Capacity.Pools[i]
		u := Count(mc, p, orders, "", now)
		used := v1alpha1.Resources{}
		for r, t := range p.Total {
			used[r] = *resource.NewQuantity(0, t.Format)
		}
		add(used, u.Used)
		in := Info{
			Name: p.Name, Templates: p.Match.Templates, Parameters: p.Match.Parameters,
			Total: p.Total, Used: used, Free: Free(p, u.Used), Waiting: len(u.Queue),
			WhenFull: WhenFull(p), MaxWait: metav1.Duration{Duration: MaxWait(p)}, Ready: u.Err == nil,
		}
		if u.Err != nil {
			in.Message = u.Err.Error()
		}
		out = append(out, in)
	}
	return out
}

// WhenFull is what p does with an order that does not fit now.
func WhenFull(p *v1alpha1.CapacityPool) string {
	if p.WhenFull == v1alpha1.WhenFullReject {
		return v1alpha1.WhenFullReject
	}
	return v1alpha1.WhenFullWait
}

func names(r v1alpha1.Resources) []string {
	out := make([]string, 0, len(r))
	for n := range r {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
