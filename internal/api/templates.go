package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/catalog"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// TemplateEntry is a template of the catalog (#51): as claim-machinery-api
// served it to the caller, the management clusters the caller can order it
// on (catalog.Clusters, never empty), and where the service would place an
// order of it that names no cluster (catalog.Place,
// docs/adr/0005-placement.md).
type TemplateEntry struct {
	Name      string
	Template  json.RawMessage
	Clusters  []catalog.Cluster
	Placement catalog.Placement
}

// TemplateList is the body of GET /api/v1/templates.
type TemplateList struct {
	Kind  string            `json:"kind"`
	Items []json.RawMessage `json:"items"`
}

// errNoToken: the catalog is only read with the caller's own token, also
// with auth off; without one claim-machinery-api is not asked.
var errNoToken = errors.New("reading the templates needs a bearer token")

// templatesFor checks what every catalog read needs: a source and the
// caller's token.
func (s *Server) templatesFor(c *Caller) (int, error) {
	if s.Templates == nil {
		return http.StatusNotImplemented, errors.New("the template catalog is not configured")
	}
	if c == nil || c.Token == "" {
		return http.StatusUnauthorized, errNoToken
	}
	return 0, nil
}

// catalogStatus answers a failed read of claim-machinery-api: its 4xx as it
// is (401, 403, 404: claim-machinery-api decides what the caller may read),
// 503 as 503, anything else (5xx, no answer, an answer that does not
// decode) 502.
func catalogStatus(err error) (int, ErrorResponse) {
	var ae *render.APIError
	switch {
	case errors.Is(err, render.ErrNoCallerToken):
		return http.StatusUnauthorized, ErrorResponse{Error: errNoToken.Error()}
	case errors.As(err, &ae) && ae.Status/100 == 4:
		return ae.Status, ErrorResponse{Error: ae.Message}
	case errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable:
		return http.StatusServiceUnavailable, ErrorResponse{Error: err.Error()}
	}
	return http.StatusBadGateway, ErrorResponse{Error: err.Error()}
}

// ListTemplates is the catalog for the caller: claim-machinery-api's list
// read with the caller's token, without the templates no management cluster
// takes (catalog.Clusters), in claim-machinery-api's order. A template that
// does not decode is left out and logged.
func (s *Server) ListTemplates(ctx context.Context, c *Caller) (int, []TemplateEntry, ErrorResponse) {
	if code, err := s.templatesFor(c); err != nil {
		return code, nil, ErrorResponse{Error: err.Error()}
	}
	items, err := s.Templates.ListTemplates(ctx, c.Token)
	if err != nil {
		code, e := catalogStatus(err)
		return code, nil, e
	}
	var mcs v1alpha1.ManagementClusterList
	if err := s.Client.List(ctx, &mcs); err != nil {
		return http.StatusInternalServerError, nil, ErrorResponse{Error: err.Error()}
	}
	now := time.Now()
	out := []TemplateEntry{}
	for _, raw := range items {
		t, err := catalog.Parse(raw)
		if err != nil {
			slog.Warn("catalog: template left out", "error", err)
			continue
		}
		// claim-machinery-api's list holds only orderable templates;
		// Clusters leaves out a NotOrderable one all the same
		if cs := catalog.Clusters(t, mcs.Items, now, s.OpenTo(c)); len(cs) > 0 {
			out = append(out, TemplateEntry{Name: t.Name, Template: raw, Clusters: cs, Placement: catalog.Place(t, cs)})
		}
	}
	return http.StatusOK, out, ErrorResponse{}
}

// GetTemplate is one template for the caller: its effective schema from
// claim-machinery-api, read with the caller's token, with the clusters it
// can be ordered on. claim-machinery-api's refusal comes back as it is. A
// template it serves that the caller may not order (mayOrder false: its
// detail serves those, its list does not) or that no management cluster
// takes is 404, as it is missing from the list. One that does not decode
// is 502 here (the list leaves it out).
func (s *Server) GetTemplate(ctx context.Context, c *Caller, name string) (int, *TemplateEntry, ErrorResponse) {
	if code, err := s.templatesFor(c); err != nil {
		return code, nil, ErrorResponse{Error: err.Error()}
	}
	raw, err := s.Templates.GetTemplate(ctx, name, c.Token)
	if err != nil {
		code, e := catalogStatus(err)
		return code, nil, e
	}
	t, err := catalog.Parse(raw)
	if err != nil {
		return http.StatusBadGateway, nil, ErrorResponse{Error: "claim-machinery-api: " + err.Error()}
	}
	var mcs v1alpha1.ManagementClusterList
	if err := s.Client.List(ctx, &mcs); err != nil {
		return http.StatusInternalServerError, nil, ErrorResponse{Error: err.Error()}
	}
	cs := catalog.Clusters(t, mcs.Items, time.Now(), s.OpenTo(c))
	if len(cs) == 0 {
		why := "no management cluster takes it for you"
		if t.NotOrderable {
			why = "you may not order it"
		}
		return http.StatusNotFound, nil, ErrorResponse{Error: fmt.Sprintf("template %q: %s", name, why)}
	}
	return http.StatusOK, &TemplateEntry{Name: t.Name, Template: raw, Clusters: cs, Placement: catalog.Place(t, cs)}, ErrorResponse{}
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	code, entries, e := s.ListTemplates(r.Context(), c)
	if code != http.StatusOK {
		writeJSON(w, code, e)
		return
	}
	list := TemplateList{Kind: "TemplateList", Items: make([]json.RawMessage, 0, len(entries))}
	for _, en := range entries {
		item, err := catalog.Decorate(en.Template, en.Clusters, &en.Placement)
		if err != nil {
			writeError(w, http.StatusBadGateway, "claim-machinery-api: "+err.Error())
			return
		}
		list.Items = append(list.Items, item)
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) getTemplate(w http.ResponseWriter, r *http.Request) {
	c, ok := s.Authorize(w, r, false)
	if !ok {
		return
	}
	code, en, e := s.GetTemplate(r.Context(), c, r.PathValue("name"))
	if code != http.StatusOK {
		writeJSON(w, code, e)
		return
	}
	item, err := catalog.Decorate(en.Template, en.Clusters, &en.Placement)
	if err != nil {
		writeError(w, http.StatusBadGateway, "claim-machinery-api: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(item)
}
