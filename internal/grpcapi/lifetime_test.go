package grpcapi_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// TestLifetime: CreateOrder takes a lifetime, ExtendOrder moves it, the
// cluster lists its policy (#30).
func TestLifetime(t *testing.T) {
	s := newSetup(t)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	mc.Spec.Lifetime = &v1alpha1.Lifetime{Default: &metav1.Duration{Duration: 7 * day}, Max: &metav1.Duration{Duration: 30 * day},
		Rules: []v1alpha1.LifetimeRule{{Name: "large", Parameters: map[string]string{"size": "large"}}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	l, err := s.oc.ListManagementClusters(as(alice), &orderv1.ListManagementClustersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if p := l.GetClusters()[1].GetLifetime(); p.GetDefault() != "7d" || p.GetMax() != "30d" {
		t.Errorf("policy %v", p)
	} else if r := p.GetRules(); len(r) != 1 || r[0].GetParameters()["size"] != "large" {
		t.Errorf("rules %v", r)
	}
	req := &orderv1.CreateOrderRequest{
		Template: "native-vm-labda-vsphere", ManagementCluster: "machinery",
		Parameters: params(t, map[string]any{"name": "lt"}), Lifetime: "40d",
	}
	if _, err := s.oc.CreateOrder(as(alice), req); code(err) != codes.InvalidArgument {
		t.Errorf("past the max: %v", err)
	}
	req.Lifetime = "2d"
	o, err := s.oc.CreateOrder(as(alice), req)
	if err != nil {
		t.Fatal(err)
	}
	if o.GetLifetime().GetRequested() != "2d" || o.GetLifetime().GetSource() != "orderer" || o.GetExpiresAt() == nil || o.GetLifetime().GetLimit() == nil {
		t.Errorf("lifetime %v expires %v", o.GetLifetime(), o.GetExpiresAt())
	}
	s.setPhase(t, o.GetId(), v1alpha1.PhaseReady)
	x, err := s.oc.ExtendOrder(as(alice), &orderv1.ExtendOrderRequest{Id: o.GetId(), Lifetime: "10d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(x.GetLifetime().GetExtensions()) != 1 || time.Until(x.GetExpiresAt().AsTime()) < 9*day {
		t.Errorf("extended %v", x.GetLifetime())
	}
	if _, err := s.oc.ExtendOrder(as(alice), &orderv1.ExtendOrderRequest{Id: o.GetId(), Lifetime: "1d"}); code(err) != codes.InvalidArgument {
		t.Errorf("shorter: %v", err)
	}
	if _, err := s.oc.ExtendOrder(as(s.token(t, "dave", "backstage-team-other")), &orderv1.ExtendOrderRequest{Id: o.GetId()}); code(err) != codes.NotFound {
		t.Errorf("a stranger: %v", err)
	}
}
