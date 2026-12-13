package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/approval"
)

// ApproveRequest is the body of POST /api/v1/orders/{id}/approve
// (docs/adr/0007-approval.md).
type ApproveRequest struct {
	// Comment goes into the history and the pull request comment.
	Comment string `json:"comment,omitempty"`
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// By is only taken when auth is off; with auth the login is.
	By string `json:"by,omitempty"`
}

// RejectRequest is the body of POST /api/v1/orders/{id}/reject.
type RejectRequest struct {
	// Reason is required: the orderer reads it.
	Reason string `json:"reason"`
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// By is only taken when auth is off; with auth the login is.
	By string `json:"by,omitempty"`
}

// DecisionRefused says why o cannot be approved (decision Approved) or
// rejected (Rejected) now, "" when it can.
func DecisionRefused(o *v1alpha1.Order, decision string) string {
	if o.Status.Phase != v1alpha1.PhasePROpen {
		p := string(o.Status.Phase)
		if p == "" {
			p = "not delivered yet"
		}
		return fmt.Sprintf("the order is %s: only an order whose pull request is open (PROpen) can be approved or rejected", p)
	}
	if o.Spec.Cancel {
		return "the order is being cancelled"
	}
	if d := o.Spec.Decision; d != nil {
		switch {
		case d.Decision == v1alpha1.DecisionRejected:
			return "the order was rejected by " + d.By
		case decision == v1alpha1.DecisionApproved:
			return "the order was approved by " + d.By + " already"
		}
	}
	return ""
}

// decider is who decides: the login, or with auth off the body's name.
func decider(c *Caller, fallback string) string {
	if c != nil && c.ID != nil {
		return c.Ref
	}
	return fallback
}

// mayDecide checks whether by may take the decision on o, an order of mc:
// the rule that allows it ("" for the orderer rejecting their own order),
// or why not (403).
func (s *Server) mayDecide(c *Caller, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, decision, by string) (rule, why string) {
	if !approval.Enabled(mc) {
		return "", approval.Disabled(mc.Name)
	}
	if decision == v1alpha1.DecisionRejected && by != "" && by == o.Spec.RequestedBy {
		// the orderer withdrawing the order: a cancel with a reason
		return "", ""
	}
	if by == "" {
		return "", "approving or rejecting needs a caller identity"
	}
	if decision == v1alpha1.DecisionApproved {
		if why := approval.SelfApproval(o, Owner(o), by); why != "" {
			return "", why
		}
	}
	var groups []string
	if c != nil && c.ID != nil && s.Auth != nil {
		groups = s.Auth.Config().Groups(*c.ID)
	}
	r, why := approval.Find(mc, by, groups, o.Spec.Template)
	if r == nil {
		verb := "approve"
		if decision == v1alpha1.DecisionRejected {
			verb = "reject"
		}
		return "", fmt.Sprintf("you may not %s orders of %s on %s: %s (rules: GET /api/v1/management-clusters)", verb, o.Spec.Template, mc.Name, why)
	}
	return r.Name, ""
}

func (s *Server) cluster(ctx context.Context, name string) (*v1alpha1.ManagementCluster, error) {
	mc := &v1alpha1.ManagementCluster{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: name}, mc); err != nil {
		return nil, err
	}
	return mc, nil
}

// Approve approves order id: the controller merges its pull request once
// its checks pass (docs/adr/0007-approval.md).
func (s *Server) Approve(ctx context.Context, c *Caller, id string, req ApproveRequest) (int, any) {
	return s.decide(ctx, c, id, v1alpha1.DecisionApproved, strings.TrimSpace(req.Comment), req.ResourceVersion, req.By)
}

// Reject rejects order id: the controller closes its pull request and the
// order ends Cancelled, the reason in its history.
func (s *Server) Reject(ctx context.Context, c *Caller, id string, req RejectRequest) (int, any) {
	return s.decide(ctx, c, id, v1alpha1.DecisionRejected, strings.TrimSpace(req.Reason), req.ResourceVersion, req.By)
}

func (s *Server) decide(ctx context.Context, c *Caller, id, decision, text, rv, fallback string) (int, any) {
	field := "comment"
	if decision == v1alpha1.DecisionRejected {
		field = "reason"
		if text == "" {
			return http.StatusBadRequest, ErrorResponse{Error: "reason is required", Fields: map[string]string{"reason": "required"}}
		}
	}
	if len(text) > 500 {
		return http.StatusBadRequest, ErrorResponse{Error: field + ": at most 500 characters"}
	}
	o, err := s.Get(ctx, id)
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.MaySee(c, o) {
		// an approver must see the order (docs/adr/0001-order-visibility.md)
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if rv != "" && rv != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	mc, err := s.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if apierrors.IsNotFound(err) {
		return http.StatusConflict, ErrorResponse{Error: fmt.Sprintf("ManagementCluster %s is gone", o.Spec.Placement.ManagementCluster)}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !approval.Enabled(mc) {
		return http.StatusForbidden, ErrorResponse{Error: approval.Disabled(mc.Name)}
	}
	if why := DecisionRefused(o, decision); why != "" {
		return http.StatusConflict, ErrorResponse{Error: why}
	}
	by := decider(c, fallback)
	rule, why := s.mayDecide(c, o, mc, decision, by)
	if why != "" {
		return http.StatusForbidden, ErrorResponse{Error: why}
	}
	d := &v1alpha1.OrderDecision{Decision: decision, By: by, At: metav1.Now(), Rule: rule, Comment: text}
	if decision == v1alpha1.DecisionApproved && o.Status.Delivery != nil {
		d.CommitSHA = o.Status.Delivery.CommitSHA
	}
	o.Spec.Decision = d
	if rv != "" {
		o.ResourceVersion = rv
	}
	if err := s.Client.Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order "+strings.ToLower(decision), "order", id, "by", by, "rule", rule)
	return http.StatusAccepted, typed(o)
}

// MayApprove reports whether the caller may approve o now (the UI's
// button; the approvable list).
func (s *Server) MayApprove(ctx context.Context, c *Caller, o *v1alpha1.Order) bool {
	return s.mayNow(ctx, c, o, v1alpha1.DecisionApproved)
}

// MayReject reports whether the caller may reject o now.
func (s *Server) MayReject(ctx context.Context, c *Caller, o *v1alpha1.Order) bool {
	return s.mayNow(ctx, c, o, v1alpha1.DecisionRejected)
}

func (s *Server) mayNow(ctx context.Context, c *Caller, o *v1alpha1.Order, decision string) bool {
	if !s.MaySee(c, o) || DecisionRefused(o, decision) != "" {
		return false
	}
	mc, err := s.cluster(ctx, o.Spec.Placement.ManagementCluster)
	if err != nil {
		return false
	}
	_, why := s.mayDecide(c, o, mc, decision, decider(c, ""))
	return why == ""
}

// Approvable is the filter of ?approvable=true: the orders in PROpen the
// caller may approve now, by the ManagementClusters as they are now.
func (s *Server) Approvable(ctx context.Context, c *Caller) (func(*v1alpha1.Order) bool, error) {
	var list v1alpha1.ManagementClusterList
	if err := s.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	mcs := make(map[string]*v1alpha1.ManagementCluster, len(list.Items))
	for i := range list.Items {
		mcs[list.Items[i].Name] = &list.Items[i]
	}
	by := decider(c, "")
	return func(o *v1alpha1.Order) bool {
		mc := mcs[o.Spec.Placement.ManagementCluster]
		if mc == nil || !s.MaySee(c, o) || DecisionRefused(o, v1alpha1.DecisionApproved) != "" {
			return false
		}
		_, why := s.mayDecide(c, o, mc, v1alpha1.DecisionApproved, by)
		return why == ""
	}, nil
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req ApproveRequest
	if !decodeOptional(w, r, &req) {
		return
	}
	status, body := s.Approve(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req RejectRequest
	if !decodeOptional(w, r, &req) {
		return
	}
	status, body := s.Reject(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}

// decodeOptional reads a JSON body into v when there is one; unknown
// fields are refused (400, written).
func decodeOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength == 0 {
		return true
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return false
	}
	return true
}
