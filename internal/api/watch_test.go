package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
)

// watchStream is an open REST watch (#90).
type watchStream struct {
	t    *testing.T
	resp *http.Response
	sc   *bufio.Scanner
}

// openWatch opens GET /orders/api/v1/orders/watch?query and reads the
// ": watching orders" comment; a non-200 answer is returned unread.
func openWatch(t *testing.T, ts *httptest.Server, query, token string) *watchStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/orders/api/v1/orders/watch"+query, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	w := &watchStream{t: t, resp: resp, sc: bufio.NewScanner(resp.Body)}
	if resp.StatusCode == http.StatusOK {
		if !w.sc.Scan() || w.sc.Text() != ": watching orders" || !w.sc.Scan() || w.sc.Text() != "" {
			t.Fatalf("no \": watching orders\" comment: %q", w.sc.Text())
		}
	}
	return w
}

// next returns the next event; ok is false when the stream ended.
func (w *watchStream) next() (e api.Event, ok bool) {
	w.t.Helper()
	for w.sc.Scan() {
		data, found := strings.CutPrefix(w.sc.Text(), "data: ")
		if !found {
			continue
		}
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			w.t.Fatalf("%v: %q", err, data)
		}
		return e, true
	}
	if err := w.sc.Err(); err != nil {
		w.t.Fatalf("stream: %v", err)
	}
	return e, false
}

// want reads the next event and checks its type and order.
func (w *watchStream) want(typ, name string, phase v1alpha1.Phase) api.Event {
	w.t.Helper()
	e, ok := w.next()
	if !ok {
		w.t.Fatalf("stream ended, want %s %s", typ, name)
	}
	got := ""
	var gotPhase v1alpha1.Phase
	if e.Order != nil {
		got, gotPhase = e.Order.Name, e.Order.Status.Phase
	}
	if e.Type != typ || got != name || (phase != "" && gotPhase != phase) {
		w.t.Fatalf("event %s %s %s, want %s %s %s", e.Type, got, gotPhase, typ, name, phase)
	}
	return e
}

// ended checks that the stream ends with no further event.
func (w *watchStream) ended() {
	w.t.Helper()
	if e, ok := w.next(); ok {
		w.t.Fatalf("stream goes on: %s %v", e.Type, e.Order)
	}
}

func watchOrder(name, owner string, p v1alpha1.Phase) *v1alpha1.Order {
	return &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "orders"},
		Spec:       v1alpha1.OrderSpec{RequestedBy: "user:default/someone", Placement: v1alpha1.Placement{ManagementCluster: "machinery"}},
		Status:     v1alpha1.OrderStatus{Phase: p, Owner: owner},
	}
}

// store creates the orders with their status.
func (s *setup) store(t *testing.T, orders ...*v1alpha1.Order) {
	t.Helper()
	for _, o := range orders {
		st := o.Status
		if err := s.c.Create(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		o.Status = st
		if err := s.c.Status().Update(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
}

// fire publishes the events once the watcher is subscribed.
func fire(f func()) {
	go func() { time.Sleep(100 * time.Millisecond); f() }()
}

func TestWatchOrderIDFilters(t *testing.T) {
	s := newSetup(t, false)
	s.store(t, watchOrder("ord-a", "", v1alpha1.PhasePlaced), watchOrder("ord-b", "", v1alpha1.PhasePlaced))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	w := openWatch(t, ts, "?order_id=ord-a", "")
	fire(func() {
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-b", "", v1alpha1.PhasePROpen))
		s.srv.Hub.OnAdd(watchOrder("ord-c", "", v1alpha1.PhaseOrdered), false)
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhasePROpen))
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-b", "", v1alpha1.PhaseReady))
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhaseMerged))
	})
	w.want("MODIFIED", "ord-a", v1alpha1.PhasePROpen)
	w.want("MODIFIED", "ord-a", v1alpha1.PhaseMerged)
}

func TestWatchOrderIDNotFound(t *testing.T) {
	s := newSetup(t, true)
	dave := s.token(t, "dave", "backstage-team-other")
	s.store(t, watchOrder("ord-hidden", "", v1alpha1.PhasePlaced), watchOrder("ord-team", "group:default/other", v1alpha1.PhasePlaced))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	for _, id := range []string{"ord-hidden", "ord-missing"} {
		if rec, _ := s.do(t, "GET", "/api/v1/orders/"+id, dave, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: %d", id, rec.Code)
		}
		w := openWatch(t, ts, "?order_id="+id, dave)
		body, _ := io.ReadAll(w.resp.Body)
		if w.resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "order not found") {
			t.Errorf("watch %s: %d %s", id, w.resp.StatusCode, body)
		}
		if ct := w.resp.Header.Get("Content-Type"); ct == "text/event-stream" {
			t.Errorf("watch %s: started a stream", id)
		}
	}
	// the one dave's group owns streams
	w := openWatch(t, ts, "?order_id=ord-team&send_initial=true", dave)
	if w.resp.StatusCode != http.StatusOK {
		t.Fatalf("ord-team: %d", w.resp.StatusCode)
	}
	w.want("ADDED", "ord-team", v1alpha1.PhasePlaced)
	w.want(api.Synced, "", "")
}

func TestWatchSendInitial(t *testing.T) {
	s := newSetup(t, false)
	a, b := watchOrder("ord-a", "", v1alpha1.PhasePlaced), watchOrder("ord-b", "", v1alpha1.PhaseReady)
	s.store(t, a, b, watchOrder("ord-gone", "", v1alpha1.PhaseDismissed))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	w := openWatch(t, ts, "?send_initial=true", "")
	seen := map[string]bool{}
	for range 2 {
		e, ok := w.next()
		if !ok || e.Type != "ADDED" {
			t.Fatalf("initial: %v %+v", ok, e)
		}
		if e.Order.Spec.Rendered != nil {
			t.Error("initial order carries rendered files")
		}
		seen[e.Order.Name] = true
	}
	if !seen["ord-a"] || !seen["ord-b"] {
		t.Errorf("initial %v, want ord-a and ord-b (Dismissed left out)", seen)
	}
	w.want(api.Synced, "", "")
	fire(func() { s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhasePROpen)) })
	w.want("MODIFIED", "ord-a", v1alpha1.PhasePROpen)

	// resource_version: only orders changed after it
	b.Status.Phase = v1alpha1.PhaseDeleted
	if err := s.c.Status().Update(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	cur := &v1alpha1.Order{}
	_ = s.c.Get(context.Background(), client.ObjectKeyFromObject(a), cur)
	w = openWatch(t, ts, "?send_initial=true&resource_version="+cur.ResourceVersion, "")
	w.want("ADDED", "ord-b", v1alpha1.PhaseDeleted)
	w.want(api.Synced, "", "")

	// with order_id: that order, then SYNCED
	w = openWatch(t, ts, "?order_id=ord-a&send_initial=true", "")
	w.want("ADDED", "ord-a", v1alpha1.PhasePlaced)
	w.want(api.Synced, "", "")
}

func TestWatchSendInitialPlatformParts(t *testing.T) {
	s := newSetup(t, true)
	dave := s.token(t, "dave", "backstage-team-other")
	o := watchOrder("ord-team", "group:default/other", v1alpha1.PhaseReady)
	o.Status.Usage = &v1alpha1.UsageStatus{Parts: []v1alpha1.UsagePart{
		{Kind: "template", Audience: "user", Text: "for you"},
		{Kind: "cluster", Audience: "platform", Text: "for the platform"},
	}}
	s.store(t, o)
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	for _, q := range []string{"?send_initial=true", "?order_id=ord-team&send_initial=true"} {
		w := openWatch(t, ts, q, dave)
		e := w.want("ADDED", "ord-team", v1alpha1.PhaseReady)
		if u := e.Order.Status.Usage; u == nil || len(u.Parts) != 1 || u.Parts[0].Audience != "user" {
			t.Errorf("%s: usage %+v", q, u)
		}
	}
}

func TestWatchUntilPhases(t *testing.T) {
	s := newSetup(t, false)
	s.store(t, watchOrder("ord-a", "", v1alpha1.PhasePlaced))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	w := openWatch(t, ts, "?order_id=ord-a&send_initial=true&until_phases=PROpen,Ready", "")
	w.want("ADDED", "ord-a", v1alpha1.PhasePlaced)
	w.want(api.Synced, "", "")
	fire(func() {
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhasePlaced))
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhasePROpen))
		s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhaseMerged))
	})
	w.want("MODIFIED", "ord-a", v1alpha1.PhasePlaced)
	w.want("MODIFIED", "ord-a", v1alpha1.PhasePROpen)
	w.ended()

	// terminal phases and deletion end it without until_phases
	for name, ev := range map[string]func(){
		"failed":  func() { s.srv.Hub.OnUpdate(nil, watchOrder("ord-a", "", v1alpha1.PhaseFailed)) },
		"deleted": func() { s.srv.Hub.OnDelete(watchOrder("ord-a", "", v1alpha1.PhasePlaced)) },
	} {
		w := openWatch(t, ts, "?order_id=ord-a", "")
		fire(ev)
		if e, ok := w.next(); !ok || (e.Type != "DELETED" && e.Order.Status.Phase != v1alpha1.PhaseFailed) {
			t.Fatalf("%s: %v %+v", name, ok, e)
		}
		w.ended()
	}
}

func TestWatchAlreadyThere(t *testing.T) {
	s := newSetup(t, false)
	s.store(t, watchOrder("ord-open", "", v1alpha1.PhasePROpen), watchOrder("ord-failed", "", v1alpha1.PhaseFailed),
		watchOrder("ord-dismissed", "", v1alpha1.PhaseDismissed))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	for _, c := range []struct {
		query string
		name  string
		phase v1alpha1.Phase
	}{
		{"?order_id=ord-open&until_phases=PROpen", "ord-open", v1alpha1.PhasePROpen},
		{"?order_id=ord-open&until_phases=PROpen&send_initial=true", "ord-open", v1alpha1.PhasePROpen},
		{"?order_id=ord-failed", "ord-failed", v1alpha1.PhaseFailed},
		{"?order_id=ord-dismissed&send_initial=true", "ord-dismissed", v1alpha1.PhaseDismissed},
	} {
		w := openWatch(t, ts, c.query, "")
		w.want("ADDED", c.name, c.phase) // once, no SYNCED
		w.ended()
	}
}

func TestWatchBadOptions(t *testing.T) {
	s := newSetup(t, false)
	s.store(t, watchOrder("ord-a", "", v1alpha1.PhasePlaced))
	for _, q := range []string{
		"?order_id=ord-a&until_phases=Done",
		"?order_id=ord-a&until_phases=PROpen,ready",
		"?until_phases=PROpen",
		"?send_initial=yes",
	} {
		if rec, out := s.do(t, "GET", "/api/v1/orders/watch"+q, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", q, rec.Code, out)
		}
	}
}

// TestWatchWithoutOptions: the plain watch is what it was: the comment,
// no initial orders and no SYNCED, then "event: order" frames.
func TestWatchWithoutOptions(t *testing.T) {
	s := newSetup(t, false)
	s.store(t, watchOrder("ord-a", "", v1alpha1.PhaseReady))
	ts := httptest.NewServer(s.h)
	t.Cleanup(ts.Close)

	w := openWatch(t, ts, "", "")
	fire(func() { s.srv.Hub.OnUpdate(nil, watchOrder("ord-b", "", v1alpha1.PhaseFailed)) })
	var lines []string
	for len(lines) < 3 && w.sc.Scan() {
		lines = append(lines, w.sc.Text())
	}
	if len(lines) != 3 || lines[0] != "event: order" || !strings.HasPrefix(lines[1], `data: {"type":"MODIFIED","order":{"kind":"Order",`) || lines[2] != "" {
		t.Fatalf("frame %q", lines)
	}
	var e api.Event
	_ = json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &e)
	if e.Order == nil || e.Order.Name != "ord-b" || e.Order.Status.Phase != v1alpha1.PhaseFailed {
		t.Errorf("event %+v", e)
	}
	// a terminal phase does not end a watch without order_id
	fire(func() { s.srv.Hub.OnUpdate(nil, watchOrder("ord-c", "", v1alpha1.PhaseReady)) })
	w.want("MODIFIED", "ord-c", v1alpha1.PhaseReady)
}
