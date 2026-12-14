package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// WatchOptions are what a watch can do beyond its Filter (#90); the REST
// watch and gRPC WatchOrders take the same.
type WatchOptions struct {
	// OrderID follows one order only.
	OrderID string
	// UntilPhases end a watch on OrderID once the order reaches one of
	// them. Cancelled, Failed, Dismissed and deletion always end it; an
	// order that is there already is sent once and the watch ends.
	UntilPhases []string
	// SendInitial sends the matching orders as they are now (ADDED), then
	// SYNCED, then the changes.
	SendInitial bool
	// ResourceVersion resumes a watch: with SendInitial, only orders
	// changed after it are sent first. Deletions are not replayed.
	ResourceVersion string
}

// Synced is the type of the event that ends the initial orders.
const Synced = "SYNCED"

var (
	// ErrWatchUnavailable: there is no Hub.
	ErrWatchUnavailable = errors.New("watch unavailable")
	// ErrOrderNotFound: the OrderID does not exist or the caller may not
	// see it (GET /api/v1/orders/{id} answers 404 then).
	ErrOrderNotFound = errors.New("order not found")
)

// Watcher is one running watch: its initial events, then the Hub's events
// passed through Next. Close it.
type Watcher struct {
	f       Filter
	opts    WatchOptions
	ch      <-chan Event
	cancel  func()
	initial []Event
	ended   bool
}

// Watch starts a watch for caller c (nil only without OrderID) with filter
// f. It subscribes to the Hub before it reads the current state, so no
// change falls in between; a change may come twice.
func (s *Server) Watch(ctx context.Context, c *Caller, f Filter, opts WatchOptions) (*Watcher, error) {
	if s.Hub == nil {
		return nil, ErrWatchUnavailable
	}
	id := opts.OrderID
	if id != "" {
		visible := f.Visible
		f.Visible = func(o *v1alpha1.Order) bool { return o.Name == id && (visible == nil || visible(o)) }
	}
	w := &Watcher{f: f, opts: opts}
	w.ch, w.cancel = s.Hub.Subscribe()

	if id != "" {
		o, err := s.Get(ctx, id)
		if apierrors.IsNotFound(err) || (err == nil && (c == nil || !s.MaySee(c, o))) {
			w.Close()
			return nil, ErrOrderNotFound
		}
		if err != nil {
			w.Close()
			return nil, err
		}
		if f.Match(o) && (opts.SendInitial || w.done(o)) {
			w.initial = append(w.initial, Event{Type: "ADDED", Order: ForAudience(o, f.Platform)})
		}
		if w.done(o) {
			w.ended = true
			return w, nil
		}
	}
	if opts.SendInitial {
		if id == "" {
			items, err := s.List(ctx, f)
			if err != nil {
				w.Close()
				return nil, err
			}
			// Oldest first, as they happened.
			for i := len(items) - 1; i >= 0; i-- {
				if rv := opts.ResourceVersion; rv != "" && !newer(items[i].ResourceVersion, rv) {
					continue
				}
				w.initial = append(w.initial, Event{Type: "ADDED", Order: ForAudience(&items[i], f.Platform)})
			}
		}
		w.initial = append(w.initial, Event{Type: Synced})
	}
	return w, nil
}

// Initial are the events to send before the changes: the current orders
// and SYNCED with SendInitial, an OrderID's order that is done already.
func (w *Watcher) Initial() []Event { return w.initial }

// Ended reports whether the watch ends after its initial events.
func (w *Watcher) Ended() bool { return w.ended }

// Events are the Hub's events; give each to Next. Closed when the Hub
// drops the watcher.
func (w *Watcher) Events() <-chan Event { return w.ch }

// Close leaves the Hub.
func (w *Watcher) Close() { w.cancel() }

// Next turns a Hub event into what the watcher sends: send is false for an
// event outside the filter; an order that left the caller's view (#50:
// owner taken away) comes as DELETED. end: the watch ends after it
// (OrderID reached an until phase, a terminal one, or was deleted).
func (w *Watcher) Next(e Event) (out Event, send, end bool) {
	e.Order = ForAudience(e.Order, w.f.Platform)
	if !w.f.Match(e.Order) {
		if !w.f.Left(e) {
			return e, false, false
		}
		e = Event{Type: "DELETED", Order: e.Order}
	}
	return e, true, w.opts.OrderID != "" && (e.Type == "DELETED" || w.done(e.Order))
}

// done reports whether a watch on OrderID ends at o's phase.
func (w *Watcher) done(o *v1alpha1.Order) bool {
	return w.opts.OrderID != "" && (o.Status.Phase.Terminal() || slices.Contains(w.opts.UntilPhases, string(o.Status.Phase)))
}

// newer reports whether resource version rv is after since; versions that
// are not numbers count as newer (sent rather than lost).
func newer(rv, since string) bool {
	a, errA := strconv.ParseUint(rv, 10, 64)
	b, errB := strconv.ParseUint(since, 10, 64)
	return errA != nil || errB != nil || a > b
}

// watchOptions reads the REST watch's options from the query: order_id,
// until_phases (comma-separated, known phases, only with order_id),
// send_initial=true and resource_version, the names of gRPC WatchOrders.
func watchOptions(q url.Values) (WatchOptions, error) {
	get := q.Get
	opts := WatchOptions{OrderID: get("order_id"), ResourceVersion: get("resource_version")}
	switch v := get("send_initial"); v {
	case "", "false":
	case "true":
		opts.SendInitial = true
	default:
		return opts, fmt.Errorf("send_initial must be true or false, not %q", v)
	}
	for _, p := range strings.Split(get("until_phases"), ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if !slices.Contains(v1alpha1.Phases, v1alpha1.Phase(p)) {
			return opts, fmt.Errorf("until_phases: unknown phase %q", p)
		}
		opts.UntilPhases = append(opts.UntilPhases, p)
	}
	if len(opts.UntilPhases) > 0 && opts.OrderID == "" {
		return opts, errors.New("until_phases needs order_id")
	}
	return opts, nil
}
