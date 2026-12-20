package api_test

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func message(t *testing.T, s *setup, name, recipient, requestedBy string, at time.Time) {
	t.Helper()
	if err := s.c.Create(context.Background(), &v1alpha1.Message{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "orders"},
		Spec: v1alpha1.MessageSpec{
			OrderID: "ord-" + name, Recipient: recipient, RequestedBy: requestedBy,
			Phase: v1alpha1.PhaseReady, Title: "t " + name, Text: "x", Time: metav1.NewTime(at),
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func ids(out map[string]any) []string {
	var got []string
	items, _ := out["items"].([]any)
	for _, it := range items {
		got = append(got, it.(map[string]any)["id"].(string))
	}
	return got
}

// #73: Mine (for me or about my orders), Group (for my groups), All
// (admins); read marks per user.
func TestInboxViewsAndReadMarks(t *testing.T) {
	s := newSetup(t, true)
	now := time.Now()
	message(t, s, "m1", "user:default/alice", "user:default/alice", now.Add(-3*time.Minute))
	message(t, s, "m2", "group:default/ai-personas", "user:default/bob", now.Add(-2*time.Minute))
	message(t, s, "m3", "group:default/ai-personas", "user:default/alice", now.Add(-time.Minute))
	message(t, s, "m4", "user:default/dave", "user:default/dave", now)

	alice := s.token(t, "alice", "backstage-team-ai-personas")
	carol := s.token(t, "carol", "backstage-team-ai-personas")
	admin := s.token(t, "root", "platform-admin")

	for name, tc := range map[string]struct {
		token, view string
		want        []string
	}{
		"alice mine":  {alice, "", []string{"m3", "m1"}},
		"alice group": {alice, "group", []string{"m3", "m2"}},
		"carol mine":  {carol, "mine", nil},
		"carol group": {carol, "group", []string{"m3", "m2"}},
		"admin all":   {admin, "all", []string{"m4", "m3", "m2", "m1"}},
	} {
		t.Run(name, func(t *testing.T) {
			rec, out := s.do(t, "GET", "/api/v1/messages?view="+tc.view, tc.token, nil)
			if got := ids(out); rec.Code != 200 || len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
				t.Fatalf("%d %v, want %v", rec.Code, got, tc.want)
			}
		})
	}
	if rec, _ := s.do(t, "GET", "/api/v1/messages?view=all", alice, nil); rec.Code != 403 {
		t.Fatalf("all for a non-admin: %d", rec.Code)
	}
	if rec, _ := s.do(t, "GET", "/api/v1/messages?view=nope", alice, nil); rec.Code != 400 {
		t.Fatalf("bad view: %d", rec.Code)
	}

	// alice reads the group message; carol still has it unread
	if rec, out := s.do(t, "POST", "/api/v1/messages/m2/read", alice, nil); rec.Code != 200 || out["read"] != true {
		t.Fatalf("read: %d %v", rec.Code, out)
	}
	if rec, _ := s.do(t, "POST", "/api/v1/messages/m2/read", alice, nil); rec.Code != 200 {
		t.Fatalf("read again: %d", rec.Code)
	}
	if _, out := s.do(t, "GET", "/api/v1/messages?view=group&unread=true", alice, nil); len(ids(out)) != 1 {
		t.Fatalf("alice unread %v", ids(out))
	}
	if _, out := s.do(t, "GET", "/api/v1/messages?view=group&unread=true", carol, nil); len(ids(out)) != 2 {
		t.Fatalf("carol unread %v", ids(out))
	}
	// someone else's message: not found, also for marking it read
	if rec, _ := s.do(t, "POST", "/api/v1/messages/m4/read", alice, nil); rec.Code != 404 {
		t.Fatalf("foreign read: %d", rec.Code)
	}
	if rec, _ := s.do(t, "POST", "/api/v1/messages/nope/read", alice, nil); rec.Code != 404 {
		t.Fatalf("missing: %d", rec.Code)
	}
	ctx := context.Background()
	m := &v1alpha1.Message{}
	if err := s.c.Get(ctx, keyOf("m2"), m); err != nil || len(m.Status.ReadBy) != 1 || m.Status.ReadBy[0] != "user:default/alice" {
		t.Fatalf("readBy %v %v", m.Status.ReadBy, err)
	}
}

func keyOf(name string) client.ObjectKey { return client.ObjectKey{Namespace: "orders", Name: name} }

// #113: a done message ("waiting for approval" of an order that no longer
// waits) is listed with done, and is unread for nobody.
func TestInboxDoneIsNotUnread(t *testing.T) {
	s := newSetup(t, true)
	now := time.Now()
	message(t, s, "w1", "group:default/ai-personas", "user:default/alice", now.Add(-time.Minute))
	message(t, s, "w2", "group:default/ai-personas", "user:default/alice", now)
	ctx := context.Background()
	m := &v1alpha1.Message{}
	if err := s.c.Get(ctx, keyOf("w1"), m); err != nil {
		t.Fatal(err)
	}
	at := metav1.Now()
	m.Status.DoneAt = &at
	if err := s.c.Status().Update(ctx, m); err != nil {
		t.Fatal(err)
	}
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	_, out := s.do(t, "GET", "/api/v1/messages", alice, nil)
	items, _ := out["items"].([]any)
	if len(items) != 2 || items[1].(map[string]any)["done"] != true || items[1].(map[string]any)["read"] != false ||
		items[0].(map[string]any)["done"] != nil {
		t.Fatalf("items %v", items)
	}
	if _, out := s.do(t, "GET", "/api/v1/messages?unread=true", alice, nil); len(ids(out)) != 1 || ids(out)[0] != "w2" {
		t.Fatalf("unread %v", ids(out))
	}
}
