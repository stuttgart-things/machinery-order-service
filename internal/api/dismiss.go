package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/layout"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/recovery"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// DismissRequest is the body of POST /api/v1/orders/{id}/dismiss.
type DismissRequest struct {
	// ResourceVersion, when set, must still be the order's (409 otherwise).
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// Reason is kept in the history entry and the status message.
	Reason string `json:"reason,omitempty"`
}

// Dismiss closes a Failed or Cancelled order of which nothing is left: phase
// Dismissed, final, the CR and its history stay; the default lists leave it
// out. The service checks itself that nothing of THIS order is left (a
// later order of the same name does not block): no file of the order on
// the base branch, none of its own branches, no open pull request of them,
// no XR of the order as machinery sees it (ownFile, the branch check and
// ownXR say what counts as the order's). Whatever still exists is listed in a
// 409 (ErrorResponse.Fields: file:<path>, branch:<name>,
// pullRequest:<number>, xr:<kind>/[<namespace>/]<name>). When machinery
// cannot answer, the XR is not known to be gone: 503, nothing changes.
// Who may: whoever may see the order, as for cancel and teardown.
func (s *Server) Dismiss(ctx context.Context, c *Caller, id string, req DismissRequest) (int, any) {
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
	if !s.MaySee(c, o) {
		// not visible = not there for this caller (no hint that it exists)
		return http.StatusNotFound, ErrorResponse{Error: "order not found"}
	}
	if o.Status.Phase == v1alpha1.PhaseDismissed {
		// done already: a second click with the old resourceVersion is fine
		return http.StatusOK, typed(o)
	}
	if req.ResourceVersion != "" && req.ResourceVersion != o.ResourceVersion {
		return http.StatusConflict, ErrorResponse{Error: ErrChanged}
	}
	switch p := o.Status.Phase; {
	case p == "":
		return http.StatusConflict, ErrorResponse{Error: "the order has no phase yet: only Failed or Cancelled orders can be dismissed"}
	case !p.Dismissable():
		return http.StatusConflict, ErrorResponse{Error: fmt.Sprintf("the order is %s: only Failed or Cancelled orders can be dismissed", p)}
	}
	if s.Git == nil {
		return http.StatusNotImplemented, ErrorResponse{Error: "dismiss is not configured"}
	}
	left, status, msg := s.leftovers(ctx, o)
	if status != 0 {
		return status, ErrorResponse{Error: msg, Fields: left}
	}
	if len(left) > 0 {
		keys := make([]string, 0, len(left))
		for k := range left {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		what := make([]string, 0, len(keys))
		for _, k := range keys {
			what = append(what, left[k])
		}
		return http.StatusConflict, ErrorResponse{Error: "dismiss refused, still there: " + strings.Join(what, "; "), Fields: left}
	}

	by := ""
	if c != nil {
		by = c.Ref
	}
	msg = "dismissed"
	if by != "" {
		msg += " by " + by
	}
	if r := strings.TrimSpace(req.Reason); r != "" {
		msg += ": " + r
	}
	o.Status.Phase = v1alpha1.PhaseDismissed
	o.Status.Message = msg
	o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseDismissed, Time: metav1.Now(), Message: msg})
	// The update carries the resourceVersion the checks ran against: a
	// change in between is a conflict.
	if err := s.Client.Status().Update(ctx, o); err != nil {
		if apierrors.IsConflict(err) {
			return http.StatusConflict, ErrorResponse{Error: ErrChanged}
		}
		return http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	slog.Info("order dismissed", "order", id, "by", by)
	return http.StatusOK, typed(o)
}

func (s *Server) dismiss(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	var req DismissRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
			return
		}
	}
	status, body := s.Dismiss(r.Context(), c, r.PathValue("id"), req)
	writeJSON(w, status, s.ForCaller(c, body))
}

// orderFiles are the repository paths o writes: status.files and the
// rendered files (spec.rendered, status.rendered), sorted, once each.
func orderFiles(o *v1alpha1.Order) []string {
	set := map[string]bool{}
	for _, p := range o.Status.Files {
		set[p] = true
	}
	for _, rd := range []*v1alpha1.Rendered{o.Spec.Rendered, o.Status.Rendered} {
		if rd == nil {
			continue
		}
		for _, f := range rd.Files {
			set[f.Path] = true
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		if p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// ownBranch is a branch the order's status records as its own.
type ownBranch struct{ repository, name string }

// leftovers is what of o still exists, keyed as Dismiss documents. status
// is non-zero when a check could not be made (msg says why); a dismiss is
// then refused with it.
func (s *Server) leftovers(ctx context.Context, o *v1alpha1.Order) (left map[string]string, status int, msg string) {
	left = map[string]string{}
	mcName := o.Spec.Placement.ManagementCluster
	var mc *v1alpha1.ManagementCluster
	m := &v1alpha1.ManagementCluster{}
	switch err := s.Client.Get(ctx, types.NamespacedName{Name: mcName}, m); {
	case err == nil:
		mc = m
	case !apierrors.IsNotFound(err):
		return left, http.StatusInternalServerError, err.Error()
	}

	// The repository: where the order delivered to, else its cluster's.
	repo, base := "", ""
	if d := o.Status.Delivery; d != nil {
		repo, base = d.Repository, d.BaseBranch
	}
	if repo == "" || base == "" {
		if mc == nil {
			// Without the cluster nothing says which repository to check.
			return left, http.StatusConflict, fmt.Sprintf("ManagementCluster %q not found: cannot tell which repository to check for the order's files", mcName)
		}
		r, b := recovery.Repository(mc)
		if repo == "" {
			repo = r
		}
		if base == "" {
			base = b
		}
	}

	// a. the order's files on the base branch
	for _, p := range orderFiles(o) {
		content, ok, err := s.Git.File(ctx, repo, base, p)
		if err != nil {
			return left, http.StatusBadGateway, fmt.Sprintf("cannot check %s on %s: %v", p, base, err)
		}
		if ok && ownFile(content, o.Name) {
			left["file:"+p] = fmt.Sprintf("file %s on %s", p, base)
		}
	}

	// b. the order's branches: those its status records, and the names the
	// controller would have used (a branch may exist without a record, when
	// the pull request could not be opened after the commit). Whose they are
	// decides the head commit's trailer below.
	var branches []ownBranch
	var numbers []int
	for _, d := range []*v1alpha1.DeliveryStatus{o.Status.Delivery, teardownDelivery(o)} {
		if d == nil {
			continue
		}
		if d.Branch != "" {
			r := d.Repository
			if r == "" {
				r = repo
			}
			if !slices.Contains(branches, ownBranch{r, d.Branch}) {
				branches = append(branches, ownBranch{r, d.Branch})
			}
		}
		if d.PullRequest != nil && d.PullRequest.Number > 0 {
			numbers = append(numbers, d.PullRequest.Number)
		}
	}
	for _, name := range s.conventionalBranches(ctx, o, mc) {
		if !slices.ContainsFunc(branches, func(b ownBranch) bool { return b.name == name }) {
			branches = append(branches, ownBranch{repo, name})
		}
	}
	// Only a branch whose head commit carries this order's Order-Id trailer
	// is its own (as delivery.Open recognises it, #20); one without a
	// trailer, or whose head cannot be read, counts to be safe; one with
	// another order's trailer does not.
	var names []string
	for _, b := range branches {
		exists, id, err := s.Git.BranchOrderID(ctx, b.repository, b.name)
		switch {
		case !exists && err != nil:
			return left, http.StatusBadGateway, fmt.Sprintf("cannot check branch %s: %v", b.name, err)
		case !exists, id != "" && id != o.Name:
			continue
		case err != nil:
			left["branch:"+b.name] = fmt.Sprintf("branch %s (its head commit cannot be read: %v)", b.name, err)
		default:
			left["branch:"+b.name] = "branch " + b.name
		}
		names = append(names, b.name)
	}

	// c. open pull requests of the order's own branches, or with the numbers
	// it recorded
	if len(names) > 0 || len(numbers) > 0 {
		prs, err := s.Git.OpenPulls(ctx, repo, base)
		if err != nil {
			return left, http.StatusBadGateway, fmt.Sprintf("cannot list the open pull requests: %v", err)
		}
		for _, pr := range prs {
			if slices.Contains(names, pr.Branch) || slices.Contains(numbers, pr.Number) {
				left[fmt.Sprintf("pullRequest:%d", pr.Number)] = fmt.Sprintf("open pull request #%d (%s)", pr.Number, pr.URL)
			}
		}
	}

	// d. the XR, as machinery on the order's cluster sees it
	if ref := o.Status.XRRef; ref != nil {
		xr := ref.Kind + "/" + ref.Name
		if ref.Namespace != "" {
			xr = ref.Kind + "/" + ref.Namespace + "/" + ref.Name
		}
		if mc == nil {
			return left, http.StatusConflict, fmt.Sprintf("ManagementCluster %q not found: cannot verify the XR %s is gone", mcName, xr)
		}
		reader := s.APIReader
		if reader == nil {
			reader = s.Client
		}
		mcl, err := machinery.ClientFor(ctx, reader, s.Machinery, s.Namespace, mc)
		if err == nil && mcl == nil {
			err = fmt.Errorf("ManagementCluster %s has no machinery configured", mc.Name)
		}
		var res *machinery.Resource
		if err == nil {
			res, _, err = machinery.Lookup(ctx, mcl, *ref)
		}
		if err != nil {
			return left, http.StatusServiceUnavailable, fmt.Sprintf("cannot verify the XR %s is gone: %v", xr, err)
		}
		if res.Found && ownXR(res, o.Name) {
			left["xr:"+xr] = "XR " + xr + " on " + mc.Name
		}
	}
	return left, 0, ""
}

// conventionalBranches are the branch names the controller derives for o's
// pull request (intake.ConventionFor, or AdoptConventionFor) and, with a
// teardown asked for, its delete-claim branch (TeardownConventionFor).
// When the template cannot be read now, both names ConventionFor can give
// are checked. Without rendered files or an XR nothing was delivered, so
// nothing is derived.
func (s *Server) conventionalBranches(ctx context.Context, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) []string {
	var out []string
	add := func(name string) {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	rd := o.EffectiveRendered()
	if rd != nil && len(rd.Files) > 0 {
		switch {
		case o.Spec.Adopted != nil:
			if xr := o.Status.XRRef; xr != nil {
				add(intake.AdoptConventionFor(o, xr).Branch)
			} else if xr, err := intake.XRRef(rd); err == nil {
				add(intake.AdoptConventionFor(o, xr).Branch)
			}
		default:
			var tmpls []*render.Template
			var t *render.Template
			var err error
			if s.Renderer != nil {
				t, err = intake.For(s.Renderer, mc).Template(ctx, o.Spec.Template, "")
			}
			if s.Renderer != nil && err == nil {
				tmpls = append(tmpls, t)
			} else {
				tmpls = append(tmpls, nil, &render.Template{Type: "xr-native-vm"})
			}
			for _, t := range tmpls {
				if conv, err := intake.ConventionFor(o, rd, t); err == nil {
					add(conv.Branch)
				}
			}
		}
	}
	if o.Spec.Teardown != nil && o.Status.XRRef != nil {
		add(intake.TeardownConventionFor(o, o.Status.Files).Branch)
	}
	return out
}

// ownFile reports whether a file on the base branch counts as the order's:
// a document of it carries the order-id annotation id. A file without any
// order-id, or one that cannot be parsed, counts too (safe side); a file
// with only other orders' ids does not (a later order of the same name).
func ownFile(content, id string) bool {
	docs, err := layout.SplitDocuments(content)
	if err != nil {
		return true
	}
	foreign := false
	for _, d := range docs {
		switch v := d.Annotations[v1alpha1.OrderIDKey]; {
		case v == id:
			return true
		case v != "":
			foreign = true
		}
	}
	return !foreign
}

// ownXR reports whether the XR machinery found counts as the order's: its
// order-id label is id. An XR without an order-id label counts too (safe
// side, also what an older machinery without labels gives); one labelled
// for another order does not (a later order of the same name).
func ownXR(res *machinery.Resource, id string) bool {
	v := res.Labels[v1alpha1.OrderIDKey]
	return v == "" || v == id
}

// teardownDelivery is the delivery of o's teardown, nil when it has none.
func teardownDelivery(o *v1alpha1.Order) *v1alpha1.DeliveryStatus {
	if t := o.Status.Teardown; t != nil {
		return t.Delivery
	}
	return nil
}
