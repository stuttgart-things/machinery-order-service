package grpcapi

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
)

// ListTemplates implements orderv1.OrderServiceServer.
func (s *Server) ListTemplates(ctx context.Context, _ *orderv1.ListTemplatesRequest) (*orderv1.ListTemplatesResponse, error) {
	code, entries, e := s.API.ListTemplates(ctx, caller(ctx))
	if code/100 != 2 {
		return nil, status.Error(httpCode(code), e.Error)
	}
	out := &orderv1.ListTemplatesResponse{Templates: make([]*orderv1.Template, 0, len(entries))}
	for i := range entries {
		t, err := toTemplate(&entries[i])
		if err != nil {
			return nil, err
		}
		out.Templates = append(out.Templates, t)
	}
	return out, nil
}

// GetTemplate implements orderv1.OrderServiceServer.
func (s *Server) GetTemplate(ctx context.Context, req *orderv1.GetTemplateRequest) (*orderv1.Template, error) {
	code, en, e := s.API.GetTemplate(ctx, caller(ctx), req.GetName())
	if code/100 != 2 {
		return nil, status.Error(httpCode(code), e.Error)
	}
	return toTemplate(en)
}

func toTemplate(en *api.TemplateEntry) (*orderv1.Template, error) {
	var m map[string]any
	if err := json.Unmarshal(en.Template, &m); err != nil {
		return nil, status.Error(codes.Unavailable, "claim-machinery-api: decoding the template: "+err.Error())
	}
	st, err := structpb.NewStruct(m)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "claim-machinery-api: converting the template: "+err.Error())
	}
	t := &orderv1.Template{Name: en.Name, Template: st, Placement: &orderv1.Placement{
		ManagementCluster: en.Placement.ManagementCluster, Reason: en.Placement.Reason,
	}}
	for _, c := range en.Clusters {
		t.ManagementClusters = append(t.ManagementClusters, &orderv1.TemplateCluster{
			Name: c.Name, Lab: c.Lab, Ready: c.Ready, ReadyMessage: c.ReadyMessage, PlacementPriority: c.PlacementPriority,
		})
	}
	return t, nil
}
