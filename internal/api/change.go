package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/automerge"
	"github.com/stuttgart-things/machinery-order-service/internal/capacity"
	"github.com/stuttgart-things/machinery-order-service/internal/change"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/resizerun"
)

// ChangeRequest is the body of POST /api/v1/orders/{id}/change
// (docs/adr/0009-change-an-order.md).
type ChangeRequest struct {
	// Parameters are the parameters to change, with their new values; only
	// parameters the template declares changeable.
	Parameters map[string]any `json:"parameters"`
	Reason     string         `json:"reason,omitempty"`
	// AutoMerge asks the service to merge the change's pull request once
	// its checks pass. Refused (403) unless the caller placed the order and
	// a rule of the management cluster allows changes (actions: [change])
	// for the changed order.
	AutoMerge bool `json:"autoMerge,omitempty"`
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// RequestedBy is only taken when auth is off; with auth the login is.
	RequestedBy string `json:"requestedBy,omitempty"`
	// Reboot is when a VM's new size is applied in the guest (the resize
	// run, ADR 0009): now, evening (default, 19:00-22:00 Europe/Berlin),
	// at (from RebootAt) or none. Ignored for kinds without a run.
	Reboot   string     `json:"reboot,omitempty"`
	RebootAt *time.Time `json:"rebootAt,omitempty"`
}

// MayChange reports whether c may change o: whoever may see it, as for
// cancel and teardown (docs/adr/0001-order-visibility.md).
func (s *Server) MayChange(c *Caller, o *v1alpha1.Order) bool { return s.MaySee(c, o) }

// ChangeRefused says why o cannot be changed now, "" when it can.
func ChangeRefused(o *v1alpha1.Order) string {
	switch {
	case o.TornDown():
		return "the order is torn down"
	case o.TeardownRunning():
		return "a teardown of the order is running"
	case o.ChangeRunning():
		return "a change of the order is running"
	case !o.Status.Phase.Changeable():
		return fmt.Sprintf("the order is %s; only a Ready order can be changed", orNone(string(o.Status.Phase)))
	}
	return ""
}

func orNone(s string) string {
	if s == "" {
		return "new"
	}
	return s
}

// Change asks to change order id: the service renders the change with the
// caller's token, keeps it as a new revision and the controller opens a
// change-claim pull request (docs/adr/0009-change-an-order.md).
func (s *Server) Change(ctx context.Context, c *Caller, id string, req ChangeRequest) (int, any) {
	if len(req.Reason) > 500 {
		return http.StatusBadRequest, ErrorResponse{Error: "reason: at most 500 characters"}
	}
	if len(req.Parameters) == 0 {
		return http.StatusBadRequest, ErrorResponse{Error: "parameters: name at least one parameter to change"}
	}
	if s.Renderer == nil {
		return http.StatusNotImplemented, ErrorResponse{Error: "rendering is not configured"}
	}
	o, err := s.Get(ctx, id)
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.MayChange(c, o) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if req.ResourceVersion != "" && req.ResourceVersion != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	if why := ChangeRefused(o); why != "" {
		return http.StatusConflict, ErrorResponse{Error: "change refused: " + why}
	}
	var run *v1alpha1.ChangeRun
	if x := o.Status.XRRef; x != nil {
		if _, ok := resizerun.Kinds[x.Kind]; ok {
			if run, err = resizerun.Plan(req.Reboot, req.RebootAt, time.Now()); err != nil {
				return http.StatusBadRequest, ErrorResponse{Error: err.Error()}
			}
		}
	}
	mc := &v1alpha1.ManagementCluster{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: o.Spec.Placement.ManagementCluster}, mc); err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	plan, err := change.Make(ctx, s.Renderer, o, mc, c.Token, req.Parameters)
	if err != nil {
		var ce *change.ConflictError
		if errors.As(err, &ce) {
			return http.StatusConflict, ErrorResponse{Error: "change refused: " + ce.Msg}
		}
		status, msg, fields := intake.RenderStatus(err, o.Spec.Template)
		if status/100 == 5 {
			slog.Error("change render failed", "order", id, "status", status, "error", err)
		}
		return status, ErrorResponse{Error: msg, Fields: fields}
	}
	if why, err := s.drift(ctx, o); err != nil {
		return http.StatusBadGateway, ErrorResponse{Error: "reading the order's files: " + err.Error()}
	} else if why != "" {
		return http.StatusConflict, ErrorResponse{Error: "change refused: " + why}
	}

	if mc.Spec.Capacity != nil {
		all, err := s.orders(ctx)
		if err != nil {
			return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
		}
		if why := capacity.ChangeRefused(mc, o, plan.Rendered, all, time.Now()); why != "" {
			return http.StatusConflict, ErrorResponse{Error: "change refused: " + why}
		}
	}

	by := req.RequestedBy
	if c.ID != nil {
		by = c.Ref
	}
	attempt := 1
	if o.Spec.Change != nil {
		attempt = o.Spec.Change.Attempt + 1
	}
	params, err := intake.Encode(req.Parameters)
	if err != nil {
		return http.StatusBadRequest, ErrorResponse{Error: err.Error()}
	}
	now := metav1.Now()
	o.Spec.Change = &v1alpha1.ChangeRequest{Attempt: attempt, RequestedBy: by, RequestedAt: &now, Reason: req.Reason, Parameters: params, Run: run}
	if req.AutoMerge {
		if by == "" || by != o.Spec.RequestedBy {
			return http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf(
				"auto-merge of a change is only for the orderer (%s); change without autoMerge and a human or an approver decides", orNobody(o.Spec.RequestedBy))}
		}
		var groups []string
		if c.ID != nil && s.Auth != nil {
			groups = s.Auth.Config().Groups(*c.ID)
		}
		// the rule must cover the order as it will be after the change
		rule, why := automerge.Find(mc.Spec.AutoMerge, v1alpha1.ActionChange, by, groups, o.Spec.Template, automerge.Params(plan.Rendered))
		if rule == nil {
			return http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf(
				"auto-merge of a change not allowed on %s: %s. Change without autoMerge and a human or an approver decides (rules: GET /api/v1/management-clusters)", mc.Name, why)}
		}
		o.Spec.Change.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: rule.Name}
	}
	o.Spec.Revisions = append(o.Spec.Revisions, v1alpha1.Revision{Attempt: attempt, Rendered: *plan.Rendered})
	if req.ResourceVersion != "" {
		o.ResourceVersion = req.ResourceVersion
	}
	if err := s.Client.Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		if apierrors.IsInvalid(err) {
			return http.StatusConflict, ErrorResponse{Error: "change refused: " + err.Error()}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	var changed []string
	for _, d := range plan.Diffs {
		changed = append(changed, fmt.Sprintf("%s=%v", d.Param, d.New))
	}
	slog.Info("order change requested", "order", id, "by", by, "attempt", attempt, "parameters", strings.Join(changed, ","))
	return http.StatusAccepted, typed(o)
}

// drift says why the order's files on the base branch are not what the
// order last wrote (changed in git by hand), "" when they are. Without a
// repository reader it says nothing: the delivery checks the same before it
// writes (delivery.File.BaseSHA256).
func (s *Server) drift(ctx context.Context, o *v1alpha1.Order) (string, error) {
	d, eff := o.Status.Delivery, o.EffectiveRendered()
	if s.Git == nil || d == nil || eff == nil {
		return "", nil
	}
	for _, f := range eff.Files {
		text, ok, err := s.Git.File(ctx, d.Repository, d.BaseBranch, f.Path)
		if err != nil {
			return "", err
		}
		if !ok {
			return fmt.Sprintf("%s is not on %s any more", f.Path, d.BaseBranch), nil
		}
		if strings.TrimSpace(text) != strings.TrimSpace(f.Content) {
			return fmt.Sprintf("%s on %s is not what the order wrote (changed in git); change it in git or adopt it again", f.Path, d.BaseBranch), nil
		}
	}
	return "", nil
}

func (s *Server) change(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req ChangeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	status, body := s.Change(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}
