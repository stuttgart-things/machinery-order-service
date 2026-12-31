// Package api is the service's HTTP API:
//
//	POST /api/v1/orders                 order (201), rendered with the caller's token; without
//	                                    managementCluster the service places it (ADR 0005)
//	GET  /api/v1/orders                 list (?mine=true, ?team=true, ?phase=, ?cluster=, ?all=true,
//	                                    ?approvable=true); Dismissed only with
//	                                    phase=Dismissed or all=true
//	GET  /api/v1/orders/watch           Server-Sent Events of order changes (list filters;
//	                                    ?order_id=, ?until_phases=A,B, ?send_initial=true,
//	                                    ?resource_version= as gRPC WatchOrders, #90)
//	GET  /api/v1/orders/{id}            one order
//	POST /api/v1/orders/{id}/cancel     cancel before the merge
//	POST /api/v1/orders/{id}/approve    approve the open pull request: the service merges it (ADR 0007)
//	POST /api/v1/orders/{id}/reject     reject it: the pull request is closed, the order Cancelled
//	POST /api/v1/orders/{id}/teardown   remove what a merged order built (ADR 0003)
//	POST /api/v1/orders/{id}/change     change what a Ready order built (ADR 0009)
//	POST /api/v1/orders/{id}/dismiss    close a Failed/Cancelled order with nothing left
//	POST /api/v1/recover                rebuild lost Orders from git, admins (ADR 0004)
//	POST /api/v1/adopt                  take over a hand-written XR as an order, admins (ADR 0004)
//	GET  /api/v1/management-clusters    where orders can go
//	GET  /api/v1/templates              the templates the caller may order, each with
//	                                    the management clusters that take it (#51)
//	GET  /api/v1/templates/{name}       one template's effective schema for the caller
//	GET  /health, /ready, /version
//
// With AUTH_OIDC_ISSUER set, every /api/v1 endpoint needs a ZITADEL JWT
// (internal/auth). A caller sees the orders it placed and those owned by one
// of its groups; admins see all (docs/adr/0001-order-visibility.md). The API
// answers at the root and under BASE_PATH.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/adopt"
	"github.com/stuttgart-things/machinery-order-service/internal/approval"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/automerge"
	"github.com/stuttgart-things/machinery-order-service/internal/capabilities"
	"github.com/stuttgart-things/machinery-order-service/internal/capacity"
	"github.com/stuttgart-things/machinery-order-service/internal/catalog"
	"github.com/stuttgart-things/machinery-order-service/internal/clusterhealth"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/recovery"
	"github.com/stuttgart-things/machinery-order-service/internal/targetclusters"
	"github.com/stuttgart-things/machinery-order-service/internal/version"
)

// Server serves the API.
type Server struct {
	// Client reads (cached) and writes Orders and reads ManagementClusters.
	Client    client.Client
	Namespace string
	// Auth is nil when auth is off.
	Auth     *auth.Authenticator
	Renderer intake.Renderer
	Hub      *Hub
	BasePath string
	// Ready reports whether the caches have synced.
	Ready func() bool
	// Git reads the repository for recover, adopt and dismiss; nil turns
	// them off.
	Git Git
	// Machinery tells recover and adopt the live XR's scope (#45); nil
	// leaves it unknown. APIReader reads its token Secrets (uncached).
	Machinery machinery.Dialer
	APIReader client.Reader
	// Templates reads the template catalog from claim-machinery-api with
	// the caller's token (#51); nil turns GET /api/v1/templates off (501).
	Templates catalog.Source
	// Extra registers more routes under BasePath (the web UI).
	Extra func(mux *http.ServeMux, prefix string)
	// PlatformRoles see the platform-facing usage parts besides the admins
	// (USAGE_PLATFORM_ROLES, #81).
	PlatformRoles []string
}

// Git is what the API reads from the repository: recovery.Git for recover
// and adopt, BranchOrderID for dismiss. *delivery.GitHub implements it.
type Git interface {
	recovery.Git
	// BranchOrderID reports whether branch exists in repository and the
	// Order-Id trailer of its head commit ("" when none). exists with an
	// error: the head commit could not be read.
	BranchOrderID(ctx context.Context, repository, branch string) (exists bool, orderID string, err error)
}

// CreateRequest is the body of POST /api/v1/orders.
type CreateRequest struct {
	Template   string         `json:"template"`
	Parameters map[string]any `json:"parameters,omitempty"`
	// ManagementCluster names the cluster; empty: the service places the
	// order (docs/adr/0005-placement.md). A caller who is no admin may only
	// name a cluster open to it (403 otherwise).
	ManagementCluster string `json:"managementCluster,omitempty"`
	Reason            string `json:"reason,omitempty"`
	// RequestedBy is only taken when auth is off; with auth the login is.
	RequestedBy string `json:"requestedBy,omitempty"`
	// AutoMerge asks the service to merge the pull request once its checks
	// pass. Refused (403) unless a rule of the management cluster allows it
	// (docs/adr/0002-auto-merge.md).
	AutoMerge bool `json:"autoMerge,omitempty"`
	// Lifetime is how long the order lives, e.g. 7d or 36h (#30,
	// docs/adr/0008-order-lifetime.md); empty = the cluster's default, if
	// it has one. Longer than the cluster's max: 400 with fields.lifetime.
	Lifetime string `json:"lifetime,omitempty"`
}

// CancelRequest is the body of POST /api/v1/orders/{id}/cancel.
type CancelRequest struct {
	// ResourceVersion, when set, must still be the order's: the cancel is
	// refused (409) when the order moved since the caller looked at it.
	ResourceVersion string `json:"resourceVersion,omitempty"`
}

// TeardownRequest is the body of POST /api/v1/orders/{id}/teardown
// (docs/adr/0003-teardown.md).
type TeardownRequest struct {
	Reason string `json:"reason,omitempty"`
	// AutoMerge asks the service to merge the teardown's pull request once
	// its checks pass. Refused (403) unless the caller placed the order and a
	// rule of the management cluster allows teardowns for it.
	AutoMerge bool `json:"autoMerge,omitempty"`
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// RequestedBy is only taken when auth is off; with auth the login is.
	RequestedBy string `json:"requestedBy,omitempty"`
}

// ErrChanged is the error of a 409 because the order moved since the caller
// read it (resourceVersion); other 409s refuse the request as such.
const ErrChanged = "the order changed since it was read; reload and try again"

// ErrorResponse is every error body; Fields name what is wrong per
// parameter.
type ErrorResponse struct {
	Error  string            `json:"error"`
	Fields map[string]string `json:"fields,omitempty"`
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	base := strings.TrimRight(s.BasePath, "/")
	prefixes := []string{""}
	if base != "" {
		prefixes = append(prefixes, base)
	}
	for _, p := range prefixes {
		mux.HandleFunc("POST "+p+"/api/v1/orders", s.create)
		mux.HandleFunc("GET "+p+"/api/v1/orders", s.list)
		mux.HandleFunc("GET "+p+"/api/v1/orders/watch", s.watch)
		mux.HandleFunc("GET "+p+"/api/v1/orders/{id}", s.get)
		mux.HandleFunc("GET "+p+"/api/v1/orders/{id}/usage", s.usage)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/cancel", s.cancel)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/approve", s.approve)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/reject", s.reject)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/teardown", s.teardown)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/change", s.change)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/dismiss", s.dismiss)
		mux.HandleFunc("POST "+p+"/api/v1/orders/{id}/extend", s.extend)
		mux.HandleFunc("GET "+p+"/api/v1/messages", s.listMessages)
		mux.HandleFunc("POST "+p+"/api/v1/messages/{id}/read", s.readMessage)
		mux.HandleFunc("POST "+p+"/api/v1/recover", s.recover)
		mux.HandleFunc("POST "+p+"/api/v1/adopt", s.adopt)
		mux.HandleFunc("GET "+p+"/api/v1/management-clusters", s.clusters)
		mux.HandleFunc("GET "+p+"/api/v1/templates", s.listTemplates)
		mux.HandleFunc("GET "+p+"/api/v1/templates/{name}", s.getTemplate)
		mux.HandleFunc("GET "+p+"/health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
		mux.HandleFunc("GET "+p+"/ready", s.ready)
		mux.HandleFunc("GET "+p+"/version", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, version.Info()) })
	}
	if s.Extra != nil {
		s.Extra(mux, base)
	}
	return logRequests(mux)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		if r.URL.Path != "/health" {
			slog.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start))
		}
	})
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(s int) { r.status = s; r.ResponseWriter.WriteHeader(s) }

// Flush keeps SSE working through the recorder.
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, ErrorResponse{Error: msg})
}

func (s *Server) ready(w http.ResponseWriter, _ *http.Request) {
	if s.Ready != nil && !s.Ready() {
		writeError(w, http.StatusServiceUnavailable, "caches not synced")
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ready"})
}

// Caller is who calls: an identity when auth is on.
type Caller struct {
	ID    *auth.Identity
	Ref   string // user:default/<name>
	Token string // the bearer token, forwarded to claim-machinery-api
}

// Authorize checks the request. ui=true also accepts sthings-portal's
// forwarded identity (only for the web UI). It writes the error itself.
func (s *Server) Authorize(w http.ResponseWriter, r *http.Request, ui bool) (*Caller, bool) {
	c, status, err := s.Identify(r, ui)
	if err != nil {
		slog.Info("auth refused", "path", r.URL.Path, "status", status, "error", err)
		writeError(w, status, err.Error())
		return nil, false
	}
	return c, true
}

// Identify checks the request's credentials, as Authorize, and returns the
// HTTP status of a refusal instead of writing it. The gRPC API calls it with
// the token of its metadata.
func (s *Server) Identify(r *http.Request, ui bool) (*Caller, int, error) {
	c := &Caller{}
	if tok, ok := auth.BearerToken(r); ok {
		c.Token = tok
	}
	if s.Auth == nil {
		return c, http.StatusOK, nil
	}
	var id auth.Identity
	var err error
	if ui {
		id, err = s.Auth.AuthorizeUI(r)
	} else {
		id, err = s.Auth.Authorize(r)
	}
	if err != nil {
		status := http.StatusUnauthorized
		switch {
		case errors.Is(err, auth.ErrForbidden):
			status = http.StatusForbidden
		case errors.Is(err, auth.ErrUnavailable):
			status = http.StatusServiceUnavailable
		}
		return nil, status, err
	}
	ref, err := id.UserRef()
	if err != nil {
		return nil, http.StatusForbidden, errors.New("the login is not a Backstage user name")
	}
	c.ID, c.Ref = &id, ref
	return c, http.StatusOK, nil
}

// MaySee reports whether the caller may see o: anyone without auth; with
// auth the orderer, the order's owner (the caller or one of its groups), or
// an admin (docs/adr/0001-order-visibility.md).
func (s *Server) MaySee(c *Caller, o *v1alpha1.Order) bool {
	if s.Auth == nil || c.ID == nil {
		return true
	}
	cfg := s.Auth.Config()
	if c.Ref == o.Spec.RequestedBy || cfg.IsAdmin(*c.ID) {
		return true
	}
	owner := Owner(o)
	return owner != "" && (owner == c.Ref || slices.Contains(cfg.Groups(*c.ID), owner))
}

// MayCancel reports whether the caller may cancel o: whoever may see it.
func (s *Server) MayCancel(c *Caller, o *v1alpha1.Order) bool { return s.MaySee(c, o) }

// MayTearDown reports whether the caller may tear o down: whoever may see it
// (docs/adr/0003-teardown.md).
func (s *Server) MayTearDown(c *Caller, o *v1alpha1.Order) bool { return s.MaySee(c, o) }

// TeardownRefused says why o cannot be torn down now, "" when it can.
func TeardownRefused(o *v1alpha1.Order) string {
	switch {
	case o.TornDown():
		return "the order is torn down already"
	case o.TeardownRunning():
		return "a teardown of the order is running"
	case o.ChangeRunning():
		return "a change of the order is running; tear it down once it is decided"
	case o.Status.Phase.BeforeMerge():
		return "the order is not merged yet: cancel it instead"
	case !o.Status.Phase.Teardownable():
		return fmt.Sprintf("the order is %s", o.Status.Phase)
	}
	return ""
}

// Teardown asks to tear order id down: the controller opens a delete-claim
// pull request (docs/adr/0003-teardown.md).
func (s *Server) Teardown(ctx context.Context, c *Caller, id string, req TeardownRequest) (int, any) {
	if len(req.Reason) > 500 {
		return http.StatusBadRequest, ErrorResponse{Error: "reason: at most 500 characters"}
	}
	o, err := s.Get(ctx, id)
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.MayTearDown(c, o) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if req.ResourceVersion != "" && req.ResourceVersion != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	if why := TeardownRefused(o); why != "" {
		return http.StatusConflict, ErrorResponse{Error: "teardown refused: " + why}
	}
	by := req.RequestedBy
	if c.ID != nil {
		by = c.Ref
	}
	attempt := 1
	if o.Spec.Teardown != nil {
		attempt = o.Spec.Teardown.Attempt + 1
	}
	now := metav1.Now()
	t := &v1alpha1.TeardownRequest{Attempt: attempt, RequestedBy: by, RequestedAt: &now, Reason: req.Reason}
	if req.AutoMerge {
		mc := &v1alpha1.ManagementCluster{}
		if err := s.Client.Get(ctx, types.NamespacedName{Name: o.Spec.Placement.ManagementCluster}, mc); err != nil {
			return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
		}
		if by == "" || by != o.Spec.RequestedBy {
			return http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf(
				"auto-merge of a teardown is only for the orderer (%s); tear down without autoMerge: an approver or a human merges", orNobody(o.Spec.RequestedBy))}
		}
		var groups []string
		if c.ID != nil && s.Auth != nil {
			groups = s.Auth.Config().Groups(*c.ID)
		}
		rule, why := automerge.Find(mc.Spec.AutoMerge, v1alpha1.ActionTeardown, by, groups, o.Spec.Template, automerge.Params(o.EffectiveRendered()))
		if rule == nil {
			return http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf(
				"auto-merge of a teardown not allowed on %s: %s. Tear down without autoMerge: an approver or a human merges (rules: GET /api/v1/management-clusters)", mc.Name, why)}
		}
		t.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: rule.Name}
	}
	o.Spec.Teardown = t
	if req.ResourceVersion != "" {
		o.ResourceVersion = req.ResourceVersion
	}
	if err := s.Client.Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order teardown requested", "order", id, "by", by, "attempt", attempt, "autoMerge", t.AutoMerge != nil)
	return http.StatusAccepted, typed(o)
}

func (s *Server) teardown(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req TeardownRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
	}
	status, body := s.Teardown(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}

// RecoverRequest is the body of POST /api/v1/recover
// (docs/adr/0004-recover-adopt.md).
type RecoverRequest struct {
	// ManagementCluster limits the run to one cluster; empty = all.
	ManagementCluster string `json:"managementCluster,omitempty"`
	// DryRun lists what would be recovered and creates nothing.
	DryRun bool `json:"dryRun,omitempty"`
}

// RecoverResponse is the answer: one result per ManagementCluster.
type RecoverResponse struct {
	Results []recovery.Result `json:"results"`
}

// Recover rebuilds the Orders whose CRs are gone from the order files on the
// base branch (#4823). Admins only: it creates Orders in other people's
// names.
func (s *Server) Recover(ctx context.Context, c *Caller, req RecoverRequest) (int, any) {
	if s.Git == nil {
		return http.StatusNotImplemented, ErrorResponse{Error: "recovery is not configured"}
	}
	if !s.IsAdmin(c) {
		return http.StatusForbidden, ErrorResponse{Error: "recovering orders is for admins"}
	}
	var mcs []v1alpha1.ManagementCluster
	if req.ManagementCluster != "" {
		mc := &v1alpha1.ManagementCluster{}
		if err := s.Client.Get(ctx, types.NamespacedName{Name: req.ManagementCluster}, mc); err != nil {
			if apierrors.IsNotFound(err) {
				return http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("unknown management cluster %q", req.ManagementCluster)}
			}
			return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
		}
		mcs = append(mcs, *mc)
	} else {
		var list v1alpha1.ManagementClusterList
		if err := s.Client.List(ctx, &list); err != nil {
			return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
		}
		mcs = list.Items
	}
	by := ""
	if c != nil && c.ID != nil {
		by = c.Ref
	}
	out := RecoverResponse{Results: []recovery.Result{}}
	for i := range mcs {
		if mcs[i].Spec.GitOps.OrdersPath == "" {
			continue
		}
		res, err := recovery.Run(ctx, s.Client, s.Git, s.machineryFor(ctx, &mcs[i]), &mcs[i], s.Namespace, by, req.DryRun)
		if err != nil {
			return http.StatusBadGateway, ErrorResponse{Error: fmt.Sprintf("%s: %v", mcs[i].Name, err)}
		}
		for _, r := range res.Recovered {
			if !req.DryRun && r.Skipped == "" {
				slog.Info("order recovered", "order", r.OrderID, "cluster", mcs[i].Name, "path", r.Path, "by", by)
			}
		}
		out.Results = append(out.Results, *res)
	}
	return http.StatusOK, out
}

// machineryFor is mc's machinery for recover and adopt, or nil (none
// configured, or it cannot be dialed: the XR's scope is then unknown).
func (s *Server) machineryFor(ctx context.Context, mc *v1alpha1.ManagementCluster) machinery.Client {
	reader := s.APIReader
	if reader == nil {
		reader = s.Client
	}
	mcl, err := machinery.ClientFor(ctx, reader, s.Machinery, s.Namespace, mc)
	if err != nil {
		slog.Warn("machinery unavailable: XR scope unknown", "cluster", mc.Name, "error", err)
		return nil
	}
	return mcl
}

// Adopt takes over a hand-written XR as an order (#4823): a pull request
// adds only the order-id label and annotation and the template annotation.
// Admins only; dryRun shows what would be added and creates nothing.
func (s *Server) Adopt(ctx context.Context, c *Caller, req adopt.Request) (int, any) {
	if s.Git == nil {
		return http.StatusNotImplemented, ErrorResponse{Error: "adopt is not configured"}
	}
	if !s.IsAdmin(c) {
		return http.StatusForbidden, ErrorResponse{Error: "adopting XRs is for admins"}
	}
	if req.ManagementCluster == "" || req.Path == "" {
		return http.StatusBadRequest, ErrorResponse{Error: "managementCluster and path are required"}
	}
	mc := &v1alpha1.ManagementCluster{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: req.ManagementCluster}, mc); err != nil {
		if apierrors.IsNotFound(err) {
			return http.StatusBadRequest, ErrorResponse{Error: fmt.Sprintf("unknown management cluster %q", req.ManagementCluster)}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if mc.Spec.Cordoned {
		return http.StatusConflict, ErrorResponse{Error: fmt.Sprintf("ManagementCluster %s is cordoned", mc.Name)}
	}
	by, token := "", ""
	if c != nil {
		token = c.Token
		if c.ID != nil {
			by = c.Ref
		}
	}
	res, err := adopt.Plan(ctx, s.Client, s.Git, s.Renderer, s.machineryFor(ctx, mc), mc, s.Namespace, req, by, token)
	if err != nil {
		var ae *adopt.Error
		if errors.As(err, &ae) {
			return ae.Status, ErrorResponse{Error: ae.Msg}
		}
		return http.StatusBadGateway, ErrorResponse{Error: err.Error()}
	}
	if req.DryRun {
		return http.StatusOK, res
	}
	if err := s.Client.Create(ctx, res.Order); err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("XR adopted", "order", res.OrderID, "cluster", mc.Name, "path", res.Path, "template", res.Template, "by", by)
	s.markAccepted(ctx, res.Order)
	return http.StatusCreated, res
}

func (s *Server) adopt(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req adopt.Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	status, body := s.Adopt(r.Context(), c, req)
	writeJSON(w, status, s.ForCaller(c, body))
}

func (s *Server) recover(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req RecoverRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
	}
	status, body := s.Recover(r.Context(), c, req)
	writeJSON(w, status, s.ForCaller(c, body))
}

func orNobody(s string) string {
	if s == "" {
		return "nobody recorded"
	}
	return s
}

// Owner is the order's owner (user:… or group:…), "" if none: the owner
// parameter of the rendered order, else status.owner, taken from the XR's
// owner annotation (#50). The parameter always wins
// (docs/adr/0001-order-visibility.md).
func Owner(o *v1alpha1.Order) string {
	return approval.Owner(o)
}

// IsAdmin reports whether the caller sees every order.
func (s *Server) IsAdmin(c *Caller) bool {
	return s.Auth == nil || c.ID == nil || s.Auth.Config().IsAdmin(*c.ID)
}

// VisibleTo is the visibility part of a filter: nil when the caller sees
// everything (auth off, admin).
func (s *Server) VisibleTo(c *Caller) func(*v1alpha1.Order) bool {
	return s.visibleTo(c)
}

func (s *Server) visibleTo(c *Caller) func(*v1alpha1.Order) bool {
	if s.Auth == nil || c.ID == nil || s.Auth.Config().IsAdmin(*c.ID) {
		return nil
	}
	return func(o *v1alpha1.Order) bool { return s.MaySee(c, o) }
}

// Create validates, renders with the caller's token and creates the Order.
// It returns the HTTP status and body for the API; the UI uses it as well.
func (s *Server) Create(ctx context.Context, c *Caller, req CreateRequest) (int, any) {
	if req.Template == "" {
		return http.StatusBadRequest, ErrorResponse{Error: "template is required"}
	}
	if len(req.Reason) > 500 {
		return http.StatusBadRequest, ErrorResponse{Error: "reason: at most 500 characters"}
	}
	placedBy := ""
	if req.ManagementCluster == "" {
		name, code, e := s.place(ctx, c, req.Template)
		if name == "" {
			return code, e
		}
		req.ManagementCluster, placedBy = name, v1alpha1.PlacedByService
	}
	mc := &v1alpha1.ManagementCluster{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: req.ManagementCluster}, mc); err != nil {
		if apierrors.IsNotFound(err) {
			msg := fmt.Sprintf("unknown management cluster %q", req.ManagementCluster)
			if names, lerr := s.clusterNames(ctx, c); lerr == nil && len(names) > 0 {
				msg += "; valid: " + strings.Join(names, ", ") + " (GET /api/v1/management-clusters)"
			}
			return http.StatusBadRequest, ErrorResponse{Error: msg}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.OpenTo(c)(mc) {
		return http.StatusForbidden, ErrorResponse{Error: closedMessage(mc), Fields: map[string]string{"managementCluster": closedMessage(mc)}}
	}
	if mc.Spec.Cordoned {
		return http.StatusConflict, ErrorResponse{Error: fmt.Sprintf("management cluster %s is cordoned", mc.Name)}
	}
	if blocked, why := clusterhealth.Blocking(mc, time.Now()); blocked {
		return http.StatusConflict, ErrorResponse{Error: why}
	}
	requestedBy := req.RequestedBy
	var requestedByGroups []string
	if c.ID != nil {
		requestedBy = c.Ref
		if s.Auth != nil {
			requestedByGroups = s.Auth.Config().Groups(*c.ID)
		}
	}
	params := req.Parameters
	if params == nil {
		params = map[string]any{}
	}
	raw, err := intake.Encode(params)
	if err != nil {
		return http.StatusBadRequest, ErrorResponse{Error: err.Error()}
	}
	id := intake.NewOrderID()
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{
			Name: id, Namespace: s.Namespace,
			Labels: map[string]string{v1alpha1.OrderIDKey: id},
		},
		Spec: v1alpha1.OrderSpec{
			Template: req.Template, Parameters: raw, RequestedBy: requestedBy, RequestedByGroups: requestedByGroups, Reason: req.Reason,
			Placement: v1alpha1.Placement{ManagementCluster: mc.Name, PlacedBy: placedBy},
			Delivery:  v1alpha1.DeliveryPullRequest,
		},
	}
	if requestedBy != "" {
		o.Annotations = map[string]string{v1alpha1.RequestedByKey: requestedBy}
	}
	rd, err := intake.Render(ctx, s.Renderer, o, mc, c.Token)
	if err != nil {
		status, msg, fields := intake.RenderStatus(err, req.Template)
		if status/100 == 5 {
			slog.Error("render failed", "template", req.Template, "status", status, "error", err)
		}
		return status, ErrorResponse{Error: msg, Fields: fields}
	}
	o.Spec.Rendered = rd
	xr, xrErr := intake.XRRef(rd)
	if xrErr == nil {
		x := capabilities.XR{APIVersion: xr.APIVersion, Kind: xr.Kind, Environment: intake.XREnvironment(rd)}
		// The cluster's allowedKinds first: configuration, always applies.
		if why := capabilities.Allowed(mc, x); why != "" {
			return http.StatusBadRequest, ErrorResponse{Error: why, Fields: map[string]string{"managementCluster": why}}
		}
		if why := capabilities.Check(mc, x, time.Now()); why != "" {
			return http.StatusBadRequest, ErrorResponse{Error: why, Fields: map[string]string{"managementCluster": why}}
		}
	} else if len(mc.Spec.AllowedKinds) > 0 {
		// No XR to check against the allow list: refuse rather than let it pass.
		why := fmt.Sprintf("%s takes only %s orders; the render has no XR: %v", mc.Name, strings.Join(mc.Spec.AllowedKinds, ", "), xrErr)
		return http.StatusBadRequest, ErrorResponse{Error: why, Fields: map[string]string{"managementCluster": why}}
	}
	// Who may name which clusters (#106): a parameter like the bucket's
	// clusters hands keys to every cluster it names.
	if !s.IsAdmin(c) {
		if why, param := targetclusters.Check(mc, requestedBy, requestedByGroups, req.Template, targetclusters.Params(rd)); why != "" {
			return http.StatusForbidden, ErrorResponse{Error: why, Fields: map[string]string{param: why}}
		}
	}
	if req.AutoMerge {
		rule, why := automerge.Find(mc.Spec.AutoMerge, v1alpha1.ActionOrder, requestedBy, requestedByGroups, req.Template, automerge.Params(rd))
		if rule == nil {
			return http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf(
				"auto-merge not allowed on %s: %s. Order without autoMerge: an approver or a human merges (rules: GET /api/v1/management-clusters)", mc.Name, why)}
		}
		o.Spec.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: rule.Name}
		if ml := rule.MaxLifetime; ml != nil && ml.Duration > 0 {
			// The rule's lifetime counts from the intake; the controller
			// tears the order down once it is over (#27).
			exp := metav1.NewTime(time.Now().Add(ml.Duration).Truncate(time.Second))
			o.Spec.AutoMerge.ExpiresAt = &exp
		}
	}
	pol := lifetime.Resolve(mc.Spec.Lifetime, requestedBy, requestedByGroups, req.Template, automerge.Params(rd))
	lt, err := lifetime.Intake(pol, req.Lifetime, time.Now())
	if err != nil {
		return http.StatusBadRequest, ErrorResponse{Error: err.Error(), Fields: map[string]string{"lifetime": err.Error()}}
	}
	o.Spec.Lifetime = lt
	if code, why := s.capacity(ctx, mc, req.Template, rd); why != "" {
		return code, ErrorResponse{Error: why}
	}
	if err := s.Client.Create(ctx, o); err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order accepted", "order", id, "template", req.Template, "cluster", mc.Name, "placedBy", placedBy, "requestedBy", requestedBy, "autoMerge", req.AutoMerge, "lifetime", lt != nil)
	s.markAccepted(ctx, o)
	return http.StatusCreated, typed(o)
}

// orders are all orders of the service.
func (s *Server) orders(ctx context.Context) ([]v1alpha1.Order, error) {
	var list v1alpha1.OrderList
	err := s.Client.List(ctx, &list, client.InNamespace(s.Namespace))
	return list.Items, err
}

// capacity refuses an order its capacity pool can never take, or cannot
// take now and is set to reject (docs/adr/0010-wait-for-capacity.md): the
// HTTP status and why. "" lets it in; the controller then decides whether
// it waits.
func (s *Server) capacity(ctx context.Context, mc *v1alpha1.ManagementCluster, template string, rd *v1alpha1.Rendered) (int, string) {
	p := capacity.Pool(mc, template, rd)
	if p == nil {
		return 0, ""
	}
	d, err := capacity.Demand(p, rd)
	if err != nil {
		return http.StatusConflict, err.Error()
	}
	all, err := s.orders(ctx)
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	now := time.Now()
	if u := capacity.Count(mc, p, all, "", now); u.Err != nil {
		return http.StatusConflict, fmt.Sprintf("capacity pool %s cannot be counted: %s", p.Name, u.Err)
	}
	dec := capacity.Decide(mc, p, nil, d, all, now)
	switch {
	case dec.Never != "":
		return http.StatusConflict, dec.Never
	case dec.Full && capacity.WhenFull(p) == v1alpha1.WhenFullReject:
		return http.StatusConflict, fmt.Sprintf("no capacity in pool %s: %s", p.Name, dec.Reason)
	}
	return 0, ""
}

// AcceptedMessage is the status message of a fresh order.
const AcceptedMessage = "accepted: rendered; the pull request follows (GET /api/v1/orders/{id} or /api/v1/orders/watch)"

// PlacedMessage is AcceptedMessage of an order the service placed
// (spec.placement.placedBy service).
func PlacedMessage(cluster string) string {
	return fmt.Sprintf("accepted: placed by the service on %s; rendered; the pull request follows (GET /api/v1/orders/{id} or /api/v1/orders/watch)", cluster)
}

// markAccepted sets the first phase right away, so the answer to the create
// (and a GET right after it) says the order was taken and what comes next
// (#14). The controller does the same when it gets there first; a conflict
// means it did, and the order is read again.
func (s *Server) markAccepted(ctx context.Context, o *v1alpha1.Order) {
	o.Status.OrderID = o.Name
	o.Status.Phase = v1alpha1.PhaseOrdered
	msg := AcceptedMessage
	if o.Spec.Placement.PlacedBy == v1alpha1.PlacedByService {
		msg = PlacedMessage(o.Spec.Placement.ManagementCluster)
	}
	o.Status.Message = msg
	o.Status.History = []v1alpha1.PhaseTransition{{Phase: v1alpha1.PhaseOrdered, Time: metav1.Now(), Message: msg}}
	err := s.Client.Status().Update(ctx, o)
	if err == nil {
		return
	}
	if fresh, gerr := s.Get(ctx, o.Name); gerr == nil && fresh.Status.Phase != "" {
		*o = *fresh
		return
	}
	slog.Info("order status not set at intake, the controller will", "order", o.Name, "error", err)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req CreateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	status, body := s.Create(r.Context(), c, req)
	if o, ok := body.(*v1alpha1.Order); ok && status == http.StatusCreated {
		w.Header().Set("Location", strings.TrimRight(s.BasePath, "/")+"/api/v1/orders/"+o.Name)
	}
	writeJSON(w, status, s.ForCaller(c, body))
}

// typed sets the TypeMeta the cached objects lack.
func typed(o *v1alpha1.Order) *v1alpha1.Order {
	o = o.DeepCopy()
	o.APIVersion = v1alpha1.GroupVersion.String()
	o.Kind = "Order"
	o.ManagedFields = nil
	return o
}

// summary drops the rendered files, for lists and the watch.
func summary(o *v1alpha1.Order) *v1alpha1.Order {
	o = typed(o)
	o.Spec.Rendered = nil
	o.Status.Rendered = nil
	return o
}

// NoGroup is the Filter.Group of orders with neither an owner nor recorded
// orderer groups.
const NoGroup = "-"

// Groups are what an order belongs to, for grouping in the UI: the owner
// parameter, else the orderer's groups at order time. Read from the full
// order (the owner is in the rendered parameters, which summary drops).
func Groups(o *v1alpha1.Order) []string {
	if owner := Owner(o); owner != "" {
		return []string{owner}
	}
	return o.Spec.RequestedByGroups
}

// Row is an order for a list, with what the summary drops.
type Row struct {
	Order *v1alpha1.Order
	// Owner as Owner(o) ("" when none).
	Owner string
	// Groups as Groups(o).
	Groups []string
}

// RowOf builds the Row of a full order.
func RowOf(o *v1alpha1.Order) Row {
	return Row{Order: summary(o), Owner: Owner(o), Groups: Groups(o)}
}

// Filter selects orders for a list or a watch.
type Filter struct {
	RequestedBy string
	Phase       string
	Cluster     string
	// Group keeps the orders whose Groups contain it; NoGroup keeps those
	// without any.
	Group string
	// Visible, when set, hides the orders the caller may not see.
	Visible func(*v1alpha1.Order) bool
	// Platform: the caller sees the platform-facing usage parts
	// (SeesPlatform, #81); without it Stream drops them.
	Platform bool
	// All keeps Dismissed orders in a list; without it a list shows them
	// only when Phase asks for Dismissed.
	All bool
	// Approvable, when set, keeps the orders the caller may approve now
	// (?approvable=true, Server.Approvable).
	Approvable func(*v1alpha1.Order) bool
	// Team, when set, keeps the orders owned by one of the caller's groups
	// (?team=true, Server.TeamOrders).
	Team func(*v1alpha1.Order) bool
}

// Listed reports whether a list shows o: it passes the filter, and it is
// not Dismissed unless the filter asks for those (All, or Phase). A watch
// uses Match, so the change of an order turning Dismissed still reaches
// the watchers (and they drop it).
func (f Filter) Listed(o *v1alpha1.Order) bool {
	return f.Match(o) && (f.All || f.Phase != "" || o.Status.Phase != v1alpha1.PhaseDismissed)
}

// Left reports whether a MODIFIED event takes an order out of the filter
// because its owner changed (status.owner from the XR, #50): it matched
// before, it does not now. A watcher gets it as DELETED, so a group that
// lost the view drops the order. Other changes (a phase leaving a phase
// filter) stay as they were: the event is just not sent.
func (f Filter) Left(e Event) bool {
	return e.Type == "MODIFIED" && e.Old != nil && Owner(e.Old) != Owner(e.Order) &&
		f.Match(e.Old) && !f.Match(e.Order)
}

// Match reports whether o passes the filter.
func (f Filter) Match(o *v1alpha1.Order) bool {
	return (f.Visible == nil || f.Visible(o)) &&
		(f.Approvable == nil || f.Approvable(o)) &&
		(f.Team == nil || f.Team(o)) &&
		(f.RequestedBy == "" || o.Spec.RequestedBy == f.RequestedBy) &&
		(f.Phase == "" || string(o.Status.Phase) == f.Phase) &&
		(f.Cluster == "" || o.Spec.Placement.ManagementCluster == f.Cluster) &&
		(f.Group == "" || (f.Group == NoGroup && len(Groups(o)) == 0) || slices.Contains(Groups(o), f.Group))
}

// TeamOrders is the filter of ?team=true: the orders whose owner is one of
// the caller's groups, whoever placed them. An order without a group as its
// owner belongs to no team, whatever groups its orderer is in. False
// without a login: there are no groups to ask for.
func (s *Server) TeamOrders(c *Caller) (func(*v1alpha1.Order) bool, bool) {
	if s.Auth == nil || c.ID == nil {
		return nil, false
	}
	groups := s.Auth.Config().Groups(*c.ID)
	return func(o *v1alpha1.Order) bool { return slices.Contains(groups, Owner(o)) }, true
}

func (s *Server) filter(w http.ResponseWriter, r *http.Request, c *Caller) (Filter, bool) {
	q := r.URL.Query()
	f := Filter{Phase: q.Get("phase"), Cluster: q.Get("cluster"), Visible: s.visibleTo(c), All: q.Get("all") == "true", Platform: s.SeesPlatform(c)}
	if q.Get("mine") == "true" {
		if c.Ref == "" {
			writeError(w, http.StatusBadRequest, "mine=true needs a login (auth is off)")
			return f, false
		}
		f.RequestedBy = c.Ref
	}
	if q.Get("team") == "true" {
		team, ok := s.TeamOrders(c)
		if !ok {
			writeError(w, http.StatusBadRequest, "team=true needs a login (auth is off)")
			return f, false
		}
		f.Team = team
	}
	if q.Get("approvable") == "true" {
		a, err := s.Approvable(r.Context(), c)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return f, false
		}
		f.Approvable = a
	}
	return f, true
}

// List returns the orders f lists (Filter.Listed), newest first.
func (s *Server) List(ctx context.Context, f Filter) ([]v1alpha1.Order, error) {
	rows, err := s.ListRows(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]v1alpha1.Order, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r.Order)
	}
	return out, nil
}

// ListRows is List with each order's owner and groups.
func (s *Server) ListRows(ctx context.Context, f Filter) ([]Row, error) {
	var list v1alpha1.OrderList
	if err := s.Client.List(ctx, &list, client.InNamespace(s.Namespace)); err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(list.Items))
	for i := range list.Items {
		if f.Listed(&list.Items[i]) {
			out = append(out, RowOf(&list.Items[i]))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[j].Order.CreationTimestamp.Before(&out[i].Order.CreationTimestamp)
	})
	return out, nil
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	f, ok := s.filter(w, r, c)
	if !ok {
		return
	}
	items, err := s.List(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range items {
		items[i] = *ForAudience(&items[i], f.Platform)
	}
	writeJSON(w, 200, v1alpha1.OrderList{
		TypeMeta: metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "OrderList"},
		Items:    items,
	})
}

// Get reads one order.
func (s *Server) Get(ctx context.Context, id string) (*v1alpha1.Order, error) {
	o := &v1alpha1.Order{}
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: id}, o); err != nil {
		return nil, err
	}
	return o, nil
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	o, err := s.Get(r.Context(), r.PathValue("id"))
	if apierrors.IsNotFound(err) || (err == nil && !s.MaySee(c, o)) {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, typed(ForAudience(o, s.SeesPlatform(c))))
}

// usage serves the order's usage text (#72): JSON {text, renderedAt,
// error}, or the Markdown alone for Accept: text/markdown. 404 also while
// the order has none (it is not Ready).
func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	o, err := s.Get(r.Context(), r.PathValue("id"))
	if apierrors.IsNotFound(err) || (err == nil && !s.MaySee(c, o)) {
		writeError(w, http.StatusNotFound, "order not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	u := ForAudience(o, s.SeesPlatform(c)).Status.Usage
	if u == nil {
		writeError(w, http.StatusNotFound, "no usage text: the order is not Ready (phase "+string(o.Status.Phase)+")")
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/markdown") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = io.WriteString(w, u.Text)
		return
	}
	writeJSON(w, 200, u)
}

// Cancel asks to cancel order id; resourceVersion, when set, must still be
// the order's.
func (s *Server) Cancel(ctx context.Context, c *Caller, id, resourceVersion string) (int, any) {
	o, err := s.Get(ctx, id)
	if apierrors.IsNotFound(err) {
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if err != nil {
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	if !s.MaySee(c, o) {
		// not visible = not there for this caller (no hint that it exists)
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if resourceVersion != "" && resourceVersion != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	switch {
	case o.Status.Phase == v1alpha1.PhaseCancelled:
		return http.StatusOK, typed(o)
	case o.Status.Phase.Terminal():
		return http.StatusConflict, ErrorResponse{Error: fmt.Sprintf("the order is %s", o.Status.Phase)}
	case !o.Status.Phase.BeforeMerge():
		return http.StatusConflict, ErrorResponse{Error: "the order is merged: cancelling is not possible, tear it down instead (POST /api/v1/orders/{id}/teardown)"}
	}
	o.Spec.Cancel = true
	if resourceVersion != "" {
		o.ResourceVersion = resourceVersion
	}
	if err := s.Client.Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order cancel requested", "order", id, "by", c.Ref)
	return http.StatusAccepted, typed(o)
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req CancelRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
	}
	status, body := s.Cancel(r.Context(), c, r.PathValue("id"), req.ResourceVersion)
	writeJSON(w, status, s.ForCaller(c, body))
}

// Stream writes order events as Server-Sent Events until the client leaves.
// render turns an event into the data line(s); nil sends the order as JSON.
func (s *Server) Stream(w http.ResponseWriter, r *http.Request, f Filter, name string, renderEvent func(Event) (string, bool)) {
	s.StreamWatch(w, r, nil, f, WatchOptions{}, name, renderEvent)
}

// StreamWatch is Stream with the watch options (#90) for caller c (nil
// only without opts.OrderID). It answers 404 before the stream for an
// OrderID the caller may not see, and ends the stream where the watch ends.
func (s *Server) StreamWatch(w http.ResponseWriter, r *http.Request, c *Caller, f Filter, opts WatchOptions, name string, renderEvent func(Event) (string, bool)) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	wt, err := s.Watch(r.Context(), c, f, opts)
	switch {
	case errors.Is(err, ErrWatchUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case errors.Is(err, ErrOrderNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer wt.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": watching orders\n\n")
	flusher.Flush()
	write := func(e Event) {
		var data string
		if renderEvent != nil {
			d, ok := renderEvent(e)
			if !ok {
				return
			}
			data = d
		} else {
			out := Event{Type: e.Type}
			if e.Order != nil {
				out.Order = summary(e.Order)
			}
			raw, err := json.Marshal(out)
			if err != nil {
				return
			}
			data = string(raw)
		}
		_, _ = fmt.Fprintf(w, "event: %s\n", name)
		for _, line := range strings.Split(data, "\n") {
			_, _ = fmt.Fprintf(w, "data: %s\n", line)
		}
		_, _ = fmt.Fprint(w, "\n")
		flusher.Flush()
	}
	for _, e := range wt.Initial() {
		write(e)
	}
	if wt.Ended() {
		return
	}
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case e, ok := <-wt.Events():
			if !ok {
				return
			}
			e, send, end := wt.Next(e)
			if send {
				write(e)
			}
			if end {
				return
			}
		}
	}
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	f, ok := s.filter(w, r, c)
	if !ok {
		return
	}
	opts, err := watchOptions(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.StreamWatch(w, r, c, f, opts, "order", nil)
}

// ClusterInfo is one entry of GET /api/v1/management-clusters: what an
// orderer needs to pick a cluster, nothing about how the service reaches it.
type ClusterInfo struct {
	Name     string `json:"name"`
	Lab      string `json:"lab,omitempty"`
	Cordoned bool   `json:"cordoned"`
	// Repository and OrdersPath are where the cluster's orders land in git.
	Repository string `json:"repository,omitempty"`
	OrdersPath string `json:"ordersPath,omitempty"`
	// AutoMerge lists who may order with autoMerge, and what.
	AutoMerge *v1alpha1.AutoMerge `json:"autoMerge,omitempty"`
	// Approval lists who may approve or reject orders through the API
	// (docs/adr/0007-approval.md).
	Approval *v1alpha1.Approval `json:"approval,omitempty"`
	// TargetClusters lists who may name which clusters in an order's
	// cluster parameters (#106); unset: only admins.
	TargetClusters *v1alpha1.TargetClusters `json:"targetClusters,omitempty"`
	// Lifetime is how long orders live here (#30): default, max,
	// warnBefore and rules; unset: no expiry.
	Lifetime *v1alpha1.Lifetime `json:"lifetime,omitempty"`
	// Capacity are the capacity pools with what the orders take from them
	// now (docs/adr/0010-wait-for-capacity.md).
	Capacity []capacity.Info `json:"capacity,omitempty"`
	// Ready is True, False or Unknown (no machinery, not checked yet, or
	// the last check is stale). False refuses orders like cordoned (#31).
	Ready        string `json:"ready"`
	ReadyMessage string `json:"readyMessage,omitempty"`
	// Conditions are the cluster's health conditions as last checked.
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	CheckedAt  *metav1.Time       `json:"checkedAt,omitempty"`
	// AllowedKinds are the XR kinds the cluster takes orders for; empty =
	// every kind.
	AllowedKinds []string `json:"allowedKinds,omitempty"`
	// OrderRoles: a caller who is no admin needs one of them to order here;
	// empty = open to every caller (docs/adr/0005-placement.md).
	OrderRoles []string `json:"orderRoles,omitempty"`
	// PlacementPriority ranks the cluster when the service places an
	// order: the highest wins, then the name.
	PlacementPriority int32 `json:"placementPriority"`
	// Open: the calling identity may order here (admin, no orderRoles, or
	// one of them).
	Open bool `json:"open"`
	// Capabilities are the kinds and EnvironmentConfigs the cluster has (#32).
	Capabilities *v1alpha1.Capabilities `json:"capabilities,omitempty"`
}

// Clusters lists the management clusters, by name, with whether each is
// open to the caller c.
func (s *Server) Clusters(ctx context.Context, c *Caller) ([]ClusterInfo, error) {
	var list v1alpha1.ManagementClusterList
	if err := s.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	out := make([]ClusterInfo, 0, len(list.Items))
	now := time.Now()
	open := s.OpenTo(c)
	var all []v1alpha1.Order
	if slices.ContainsFunc(list.Items, func(mc v1alpha1.ManagementCluster) bool { return mc.Spec.Capacity != nil }) {
		var err error
		if all, err = s.orders(ctx); err != nil {
			return nil, err
		}
	}
	for i := range list.Items {
		mc := &list.Items[i]
		ready, msg := clusterhealth.Effective(mc, now, clusterhealth.MaxAge)
		out = append(out, ClusterInfo{
			Name: mc.Name, Lab: mc.Spec.Lab, Cordoned: mc.Spec.Cordoned,
			Repository: mc.Spec.GitOps.Repository, OrdersPath: mc.Spec.GitOps.OrdersPath,
			AutoMerge: mc.Spec.AutoMerge, Approval: mc.Spec.Approval, TargetClusters: mc.Spec.TargetClusters,
			Lifetime: mc.Spec.Lifetime, Capacity: capacity.Infos(mc, all, now),
			Ready: string(ready), ReadyMessage: msg,
			Conditions: mc.Status.Conditions, CheckedAt: mc.Status.CheckedAt,
			AllowedKinds: mc.Spec.AllowedKinds,
			OrderRoles:   mc.Spec.OrderRoles, PlacementPriority: mc.Spec.PlacementPriority, Open: open(mc),
			Capabilities: mc.Status.Capabilities,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// clusterNames are the names of the clusters that take orders from c.
func (s *Server) clusterNames(ctx context.Context, c *Caller) ([]string, error) {
	cs, err := s.Clusters(ctx, c)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range cs {
		if c.Open && !c.Cordoned && c.Ready != string(metav1.ConditionFalse) {
			names = append(names, c.Name)
		}
	}
	return names, nil
}

func (s *Server) clusters(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	cs, err := s.Clusters(r.Context(), c)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": cs})
}
