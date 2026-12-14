package grpcapi_test

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// TestApproveRejectOrder: ApproveOrder, RejectOrder and the approvable
// filter call the REST API's rules (docs/adr/0007-approval.md).
func TestApproveRejectOrder(t *testing.T) {
	s := newSetup(t)
	ctx := context.Background()
	dev := s.token(t, "dev", "backstage-team-other")
	pe := s.token(t, "pe", "backstage-team-ai-personas")

	create := func(name string) string {
		t.Helper()
		o, err := s.oc.CreateOrder(as(dev), &orderv1.CreateOrderRequest{
			Template: "native-vm-labda-vsphere", ManagementCluster: "machinery",
			Parameters: params(t, map[string]any{"name": name, "owner": "group:default/ai-personas"}),
		})
		if err != nil {
			t.Fatal(err)
		}
		cr := &v1alpha1.Order{}
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: o.GetId()}, cr); err != nil {
			t.Fatal(err)
		}
		cr.Status.Phase = v1alpha1.PhasePROpen
		cr.Status.Delivery = &v1alpha1.DeliveryStatus{CommitSHA: "abc", PullRequest: &v1alpha1.PullRequest{Number: 1, State: "open"}}
		if err := s.c.Status().Update(ctx, cr); err != nil {
			t.Fatal(err)
		}
		return o.GetId()
	}
	id := create("g1")

	if _, err := s.oc.ApproveOrder(as(pe), &orderv1.ApproveOrderRequest{Id: id}); code(err) != codes.PermissionDenied {
		t.Errorf("without rules: %v", err)
	}
	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Approval = &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{Name: "personas", Groups: []string{"group:default/ai-personas"}}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	l, err := s.oc.ListOrders(as(pe), &orderv1.ListOrdersRequest{Filter: &orderv1.OrderFilter{Approvable: true}})
	if err != nil || len(l.GetOrders()) != 1 {
		t.Fatalf("approvable for pe: %v %v", l, err)
	}
	if l, _ := s.oc.ListOrders(as(dev), &orderv1.ListOrdersRequest{Filter: &orderv1.OrderFilter{Approvable: true}}); len(l.GetOrders()) != 0 {
		t.Errorf("approvable for the orderer: %v", l)
	}
	if _, err := s.oc.ApproveOrder(as(dev), &orderv1.ApproveOrderRequest{Id: id}); code(err) != codes.PermissionDenied {
		t.Errorf("self-approve: %v", err)
	}
	if _, err := s.oc.ApproveOrder(as(pe), &orderv1.ApproveOrderRequest{Id: id, ResourceVersion: "1"}); code(err) != codes.Aborted {
		t.Errorf("stale: %v", err)
	}
	o, err := s.oc.ApproveOrder(as(pe), &orderv1.ApproveOrderRequest{Id: id, Comment: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if d := o.GetDecision(); d.GetDecision() != "Approved" || d.GetBy() != "user:default/pe" || d.GetRule() != "personas" || d.GetCommitSha() != "abc" {
		t.Errorf("decision %v", d)
	}
	if _, err := s.oc.ApproveOrder(as(pe), &orderv1.ApproveOrderRequest{Id: id}); code(err) != codes.FailedPrecondition {
		t.Errorf("twice: %v", err)
	}

	id2 := create("g2")
	if _, err := s.oc.RejectOrder(as(pe), &orderv1.RejectOrderRequest{Id: id2}); code(err) != codes.InvalidArgument {
		t.Errorf("no reason: %v", err)
	}
	o, err = s.oc.RejectOrder(as(pe), &orderv1.RejectOrderRequest{Id: id2, Reason: "no"})
	if err != nil || o.GetDecision().GetDecision() != "Rejected" {
		t.Fatalf("reject: %v %v", o, err)
	}

	cs, err := s.oc.ListManagementClusters(as(pe), &orderv1.ListManagementClustersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs.GetClusters() {
		if c.GetName() == "machinery" && (len(c.GetApprovalRules()) != 1 || c.GetApprovalRules()[0].GetGroups()[0] != "group:default/ai-personas") {
			t.Errorf("approval rules %v", c.GetApprovalRules())
		}
	}
}
