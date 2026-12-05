package grpcapi_test

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/internal/grpcapi"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

func TestTemplates(t *testing.T) {
	s := newSetup(t)
	cma := rendertest.NewCatalog(t)
	rc := &render.Client{BaseURL: cma.URL, HTTP: cma.Client(), Service: func(context.Context) (string, error) { return "service-token", nil }}
	s.api.Templates = rc
	cma.Templates["service-token"] = []map[string]any{rendertest.ClaimTemplate("service-only", "", "", nil)}

	// no token: Unauthenticated, claim-machinery-api is not asked
	if _, err := s.oc.ListTemplates(as(""), &orderv1.ListTemplatesRequest{}); code(err) != codes.Unauthenticated {
		t.Errorf("list without a token: %v", err)
	}
	if _, err := s.oc.GetTemplate(as(""), &orderv1.GetTemplateRequest{Name: "service-only"}); code(err) != codes.Unauthenticated {
		t.Errorf("get without a token: %v", err)
	}
	if n := cma.CallCount(); n != 0 {
		t.Fatalf("claim-machinery-api asked %d times without a token", n)
	}

	dev := s.token(t, "dev", "backstage-team-other")
	admin := s.token(t, "pat", "platform-admin")
	cma.Templates[dev] = []map[string]any{rendertest.ClaimTemplate("vm", "compute.example.com/v1alpha1", "VM",
		map[string]any{"default": "machinery", "hidden": true, "fixed": true, "enum": []any{"machinery"}})}
	cma.Templates[admin] = []map[string]any{
		rendertest.ClaimTemplate("vm", "compute.example.com/v1alpha1", "VM", map[string]any{"default": "machinery", "hidden": true}),
		rendertest.ClaimTemplate("bucket", "storage.example.com/v1alpha1", "Bucket", nil),
	}

	got, err := s.oc.ListTemplates(as(dev), &orderv1.ListTemplatesRequest{})
	if err != nil || len(got.GetTemplates()) != 1 {
		t.Fatalf("developer: %v %v", err, got)
	}
	tm := got.GetTemplates()[0]
	if tm.GetName() != "vm" || len(tm.GetManagementClusters()) != 1 || tm.GetManagementClusters()[0].GetName() != "machinery" ||
		!tm.GetManagementClusters()[0].GetReady() || tm.GetTemplate().GetFields()["spec"] == nil {
		t.Errorf("developer's template: %v", tm)
	}
	if p := tm.GetPlacement(); p.GetManagementCluster() != "machinery" || p.GetReason() == "" {
		t.Errorf("developer's placement: %v", p)
	}
	got, err = s.oc.ListTemplates(as(admin), &orderv1.ListTemplatesRequest{})
	if err != nil || len(got.GetTemplates()) != 2 {
		t.Fatalf("admin: %v %v", err, got)
	}

	one, err := s.oc.GetTemplate(as(dev), &orderv1.GetTemplateRequest{Name: "vm"})
	if err != nil || one.GetName() != "vm" || len(one.GetManagementClusters()) != 1 {
		t.Errorf("get: %v %v", err, one)
	}
	if _, err := s.oc.GetTemplate(as(dev), &orderv1.GetTemplateRequest{Name: "bucket"}); code(err) != codes.NotFound {
		t.Errorf("another role's template: %v", err)
	}
	cma.Refuse["bucket"] = 403
	if _, err := s.oc.GetTemplate(as(dev), &orderv1.GetTemplateRequest{Name: "bucket"}); code(err) != codes.PermissionDenied {
		t.Errorf("refused: %v", err)
	}
	for _, c := range cma.Calls {
		if c[2] == "Bearer service-token" {
			t.Errorf("the service's token was used: %v", c)
		}
	}
}

// With auth off, too: no token, no call to claim-machinery-api.
func TestTemplatesNeedATokenWithoutAuth(t *testing.T) {
	s := newSetup(t)
	s.api.Auth = nil
	cma := rendertest.NewCatalog(t)
	s.api.Templates = &render.Client{BaseURL: cma.URL, HTTP: cma.Client(), Service: func(context.Context) (string, error) { return "service-token", nil }}
	lis := bufconn.Listen(1 << 20)
	g := grpcapi.New(s.api)
	go func() { _ = g.Serve(lis) }()
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	oc := orderv1.NewOrderServiceClient(conn)
	if _, err := oc.ListTemplates(as(""), &orderv1.ListTemplatesRequest{}); code(err) != codes.Unauthenticated {
		t.Errorf("list: %v", err)
	}
	if _, err := oc.GetTemplate(as(""), &orderv1.GetTemplateRequest{Name: "x"}); code(err) != codes.Unauthenticated {
		t.Errorf("get: %v", err)
	}
	if n := cma.CallCount(); n != 0 {
		t.Errorf("claim-machinery-api asked %d times", n)
	}
}
