package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// Inbox views (#73).
const (
	// ViewMine: messages for the caller, or about orders the caller placed.
	ViewMine = "mine"
	// ViewGroup: messages for one of the caller's groups.
	ViewGroup = "group"
	// ViewAll: every message (admins only).
	ViewAll = "all"
)

// anonymous marks reads when auth is off.
const anonymous = "anonymous"

var (
	// ErrNotAdmin: the all view is for admins.
	ErrNotAdmin = errors.New("the all view is for admins")
	// ErrBadView: an unknown view.
	ErrBadView = errors.New("view: mine, group or all")
)

// InboxMessage is a Message as the caller sees it.
type InboxMessage struct {
	ID          string    `json:"id"`
	OrderID     string    `json:"orderId"`
	Recipient   string    `json:"recipient"`
	RequestedBy string    `json:"requestedBy,omitempty"`
	Phase       string    `json:"phase"`
	Title       string    `json:"title"`
	Text        string    `json:"text"`
	Severity    string    `json:"severity,omitempty"`
	URL         string    `json:"url,omitempty"`
	Time        time.Time `json:"time"`
	// Read is the caller's own read mark.
	Read bool `json:"read"`
	// Done: the message asked for something that no longer waits (a
	// "waiting for approval" whose order was decided, cancelled or moved
	// on, #113). It is not unread for anyone.
	Done bool `json:"done,omitempty"`
}

// reader is who marks a message read.
func (c *Caller) reader() string {
	if c == nil || c.Ref == "" {
		return anonymous
	}
	return c.Ref
}

// groups are the caller's groups (group:default/<team>), none without auth.
func (s *Server) groups(c *Caller) []string {
	if s.Auth == nil || c == nil || c.ID == nil {
		return nil
	}
	return s.Auth.Config().Groups(*c.ID)
}

// inView reports whether m belongs to view for the caller. Without auth
// every message is in every view.
func (s *Server) inView(c *Caller, view string, m *v1alpha1.Message) bool {
	if s.Auth == nil || c == nil || c.ID == nil {
		return true
	}
	switch view {
	case ViewAll:
		return s.IsAdmin(c)
	case ViewGroup:
		return slices.Contains(s.groups(c), m.Spec.Recipient)
	default:
		return m.Spec.Recipient == c.Ref || m.Spec.RequestedBy == c.Ref
	}
}

// maySeeMessage: the caller sees m in one of the views.
func (s *Server) maySeeMessage(c *Caller, m *v1alpha1.Message) bool {
	return s.inView(c, ViewMine, m) || s.inView(c, ViewGroup, m) || s.inView(c, ViewAll, m)
}

// Messages lists the caller's messages in view, newest first; unreadOnly
// leaves out what the caller has read.
func (s *Server) Messages(ctx context.Context, c *Caller, view string, unreadOnly bool) ([]InboxMessage, error) {
	switch view {
	case "":
		view = ViewMine
	case ViewMine, ViewGroup:
	case ViewAll:
		if !s.IsAdmin(c) {
			return nil, ErrNotAdmin
		}
	default:
		return nil, ErrBadView
	}
	var list v1alpha1.MessageList
	if err := s.Client.List(ctx, &list, client.InNamespace(s.Namespace)); err != nil {
		return nil, err
	}
	out := []InboxMessage{}
	for i := range list.Items {
		m := &list.Items[i]
		if !s.inView(c, view, m) {
			continue
		}
		v := s.inboxMessage(c, m)
		if unreadOnly && (v.Read || v.Done) {
			continue
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.After(out[j].Time)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// Unread counts the caller's unread messages in the mine and group views.
func (s *Server) Unread(ctx context.Context, c *Caller) int {
	n := 0
	for _, view := range []string{ViewMine, ViewGroup} {
		ms, err := s.Messages(ctx, c, view, true)
		if err != nil {
			return 0
		}
		n += len(ms)
		if s.Auth == nil || c == nil || c.ID == nil {
			// without auth both views are everything
			break
		}
	}
	return n
}

// MarkRead marks message id read for the caller (idempotent). The status
// code is the API's.
func (s *Server) MarkRead(ctx context.Context, c *Caller, id string) (InboxMessage, int, error) {
	var out InboxMessage
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		m := &v1alpha1.Message{}
		if err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: id}, m); err != nil {
			return err
		}
		if !s.maySeeMessage(c, m) {
			return apierrors.NewNotFound(v1alpha1.GroupVersion.WithResource("messages").GroupResource(), id)
		}
		if !slices.Contains(m.Status.ReadBy, c.reader()) {
			m.Status.ReadBy = append(m.Status.ReadBy, c.reader())
			if n := len(m.Status.ReadBy); n > 256 {
				m.Status.ReadBy = m.Status.ReadBy[n-256:]
			}
			if err := s.Client.Status().Update(ctx, m); err != nil {
				return err
			}
		}
		out = s.inboxMessage(c, m)
		return nil
	})
	switch {
	case apierrors.IsNotFound(err):
		return out, http.StatusNotFound, errors.New("message not found")
	case err != nil:
		return out, http.StatusInternalServerError, err
	}
	return out, http.StatusOK, nil
}

func (s *Server) inboxMessage(c *Caller, m *v1alpha1.Message) InboxMessage {
	return InboxMessage{
		ID: m.Name, OrderID: m.Spec.OrderID, Recipient: m.Spec.Recipient, RequestedBy: m.Spec.RequestedBy,
		Phase: string(m.Spec.Phase), Title: m.Spec.Title, Text: m.Spec.Text, Severity: m.Spec.Severity,
		URL: m.Spec.URL, Time: m.Spec.Time.Time, Read: slices.Contains(m.Status.ReadBy, c.reader()),
		Done: m.Status.DoneAt != nil,
	}
}

// listMessages: GET /api/v1/messages?view=mine|group|all&unread=true.
func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	ms, err := s.Messages(r.Context(), c, q.Get("view"), q.Get("unread") == "true")
	switch {
	case errors.Is(err, ErrNotAdmin):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, ErrBadView):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": ms})
}

// readMessage: POST /api/v1/messages/{id}/read.
func (s *Server) readMessage(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	m, code, err := s.MarkRead(r.Context(), c, r.PathValue("id"))
	if err != nil {
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}
