package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/catalog"
)

// OpenTo is the "open to the caller" test of placement
// (docs/adr/0005-placement.md): every cluster for an admin (and with auth
// off); for anyone else a cluster without spec.orderRoles, or one whose
// orderRoles the caller has one of.
func (s *Server) OpenTo(c *Caller) func(*v1alpha1.ManagementCluster) bool {
	if s.IsAdmin(c) {
		return func(*v1alpha1.ManagementCluster) bool { return true }
	}
	cfg, id := s.Auth.Config(), *c.ID
	return func(mc *v1alpha1.ManagementCluster) bool { return cfg.MayOrder(id, mc.Spec.OrderRoles) }
}

// closedMessage is the 403 of an order a caller names a cluster for that is
// not open to it.
func closedMessage(mc *v1alpha1.ManagementCluster) string {
	return fmt.Sprintf("management cluster %s takes orders only from the roles %s; leave managementCluster empty and the service places the order (docs/adr/0005-placement.md)",
		mc.Name, strings.Join(mc.Spec.OrderRoles, ", "))
}

// placementTemplate reads what placement needs of a template: its declared
// XR and, read with the caller's token from the catalog, the
// management_cluster values the caller's profile allows. Without a catalog
// or a caller token, the renderer's template (declared XR only).
func (s *Server) placementTemplate(ctx context.Context, c *Caller, name string) (*catalog.Template, int, ErrorResponse) {
	if s.Templates != nil && c != nil && c.Token != "" {
		raw, err := s.Templates.GetTemplate(ctx, name, c.Token)
		if err != nil {
			code, e := catalogStatus(err)
			return nil, code, e
		}
		t, err := catalog.Parse(raw)
		if err != nil {
			return nil, http.StatusBadGateway, ErrorResponse{Error: "claim-machinery-api: " + err.Error()}
		}
		return t, 0, ErrorResponse{}
	}
	if s.Renderer == nil {
		return nil, http.StatusNotImplemented, ErrorResponse{Error: "placement needs the template catalog; name a managementCluster"}
	}
	token := ""
	if c != nil {
		token = c.Token
	}
	rt, err := s.Renderer.Template(ctx, name, token)
	if err != nil {
		code, e := catalogStatus(err)
		return nil, code, e
	}
	return &catalog.Template{Name: name, XR: rt.XR}, 0, ErrorResponse{}
}

// place chooses the management cluster for an order of template that names
// none (docs/adr/0005-placement.md): the candidates are catalog.Clusters
// for the caller, the choice catalog.Place. 409 when there is none.
func (s *Server) place(ctx context.Context, c *Caller, template string) (string, int, ErrorResponse) {
	t, code, e := s.placementTemplate(ctx, c, template)
	if t == nil {
		return "", code, e
	}
	if t.NotOrderable {
		return "", http.StatusForbidden, ErrorResponse{Error: fmt.Sprintf("template %q: you may not order it", template)}
	}
	var mcs v1alpha1.ManagementClusterList
	if err := s.Client.List(ctx, &mcs); err != nil {
		return "", http.StatusInternalServerError, ErrorResponse{Error: err.Error()}
	}
	p := catalog.Place(t, catalog.Clusters(t, mcs.Items, time.Now(), s.OpenTo(c)))
	if p.ManagementCluster == "" {
		return "", http.StatusConflict, ErrorResponse{Error: p.Reason, Fields: map[string]string{"managementCluster": p.Reason}}
	}
	return p.ManagementCluster, 0, ErrorResponse{}
}
