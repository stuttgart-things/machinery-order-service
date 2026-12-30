package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
)

// ExtendRequest is the body of POST /api/v1/orders/{id}/extend (#30,
// docs/adr/0008-order-lifetime.md). Empty extends by the lifetime the
// order was given at intake, from now, up to its limit.
type ExtendRequest struct {
	// Lifetime is the new lifetime from now, e.g. 7d.
	Lifetime string `json:"lifetime,omitempty"`
	// Until is the new expiry instead.
	Until *time.Time `json:"until,omitempty"`
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// RequestedBy is only taken when auth is off; with auth the login is.
	RequestedBy string `json:"requestedBy,omitempty"`
}

// MayExtend reports whether the caller may extend o: whoever may tear it
// down, i.e. whoever may see it (docs/adr/0001-order-visibility.md).
func (s *Server) MayExtend(c *Caller, o *v1alpha1.Order) bool { return s.MayTearDown(c, o) }

// ExtendRefused says why o's lifetime cannot be extended now, "" when it
// can.
func ExtendRefused(o *v1alpha1.Order) string {
	switch {
	case o.Spec.Lifetime == nil:
		return "the order has no lifetime"
	case o.Status.Phase.Terminal():
		return fmt.Sprintf("the order is %s", o.Status.Phase)
	case o.LifetimePaused():
		return "the order waits for capacity; its lifetime starts after that"
	case o.TornDown() || o.Status.Phase == v1alpha1.PhaseTearingDown:
		return "the order is torn down already"
	case o.Status.Phase == v1alpha1.PhaseTeardownPROpen && !ExpiryTeardown(o):
		return "a teardown of the order is running; close its pull request first"
	}
	return ""
}

// ExpiryTeardown reports whether o's current teardown is the one the
// service asked for when the order ran out.
func ExpiryTeardown(o *v1alpha1.Order) bool {
	t := o.Spec.Teardown
	return t != nil && t.RequestedBy == v1alpha1.ServiceRequester
}

// Extend moves order id's expiry later (#30).
func (s *Server) Extend(ctx context.Context, c *Caller, id string, req ExtendRequest) (int, any) {
	o, err := s.Get(ctx, id)
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.MayExtend(c, o) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if req.ResourceVersion != "" && req.ResourceVersion != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	if why := ExtendRefused(o); why != "" {
		return http.StatusConflict, ErrorResponse{Error: "extension refused: " + why}
	}
	now := time.Now()
	to, err := lifetime.Extend(o.Spec.Lifetime, req.Lifetime, req.Until, now)
	if err != nil {
		return http.StatusBadRequest, ErrorResponse{Error: err.Error(), Fields: map[string]string{"lifetime": err.Error()}}
	}
	by := req.RequestedBy
	if c.ID != nil {
		by = c.Ref
	}
	lt := o.Spec.Lifetime
	if len(lt.Extensions) >= 100 {
		return http.StatusConflict, ErrorResponse{Error: "extension refused: the order was extended 100 times already"}
	}
	lt.Extensions = append(lt.Extensions, v1alpha1.LifetimeExtension{
		By: by, At: metav1.NewTime(now.Truncate(time.Second)), From: lt.ExpiresAt, To: metav1.NewTime(to),
	})
	lt.ExpiresAt = metav1.NewTime(to)
	if req.ResourceVersion != "" {
		o.ResourceVersion = req.ResourceVersion
	}
	if err := s.Client.Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		if apierrors.IsInvalid(err) {
			return http.StatusBadRequest, ErrorResponse{Error: err.Error(), Fields: map[string]string{"lifetime": err.Error()}}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order extended", "order", id, "by", by, "until", to.UTC().Format(time.RFC3339))
	return http.StatusOK, typed(o)
}

func (s *Server) extend(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req ExtendRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
	}
	status, body := s.Extend(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}
