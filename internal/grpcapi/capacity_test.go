package grpcapi_test

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func TestCapacity(t *testing.T) {
	s := newSetup(t)
	ctx := context.Background()
	dave := s.token(t, "dave", "backstage-team-other")
	mem := func(v string) v1alpha1.Resources { return v1alpha1.Resources{"memory": resource.MustParse(v)} }
	id := s.create(t, dave, "cap").GetId()
	o := &v1alpha1.Order{}
	if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Capacity = &v1alpha1.Capacity{Pools: []v1alpha1.CapacityPool{{
		Name: "p", Match: v1alpha1.CapacityMatch{Templates: []string{o.Spec.Template}}, Total: mem("8Gi"),
		Demand: v1alpha1.CapacityDemand{Parameter: "name", Values: map[string]v1alpha1.Resources{"cap": mem("4Gi")}},
	}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	o.Status.Phase = v1alpha1.PhaseWaitingForCapacity
	o.Status.Capacity = &v1alpha1.CapacityStatus{Pool: "p", Demand: mem("4Gi"), WaitingSince: &now, Position: 3, Reason: "why"}
	if err := s.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}

	got, err := s.oc.GetOrder(as(dave), &orderv1.GetOrderRequest{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if c := got.GetCapacity(); got.GetPhase() != "WaitingForCapacity" || c.GetPool() != "p" || c.GetDemand()["memory"] != "4Gi" ||
		c.GetPosition() != 3 || c.GetReason() != "why" || c.GetWaitingSince() == nil || c.GetAdmittedAt() != nil {
		t.Errorf("order %v", got)
	}
	l, err := s.oc.ListManagementClusters(as(dave), &orderv1.ListManagementClustersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	p := l.GetClusters()[1].GetCapacity()
	if len(p) != 1 || p[0].GetTotal()["memory"] != "8Gi" || p[0].GetFree()["memory"] != "8Gi" || p[0].GetWaiting() != 1 ||
		p[0].GetWhenFull() != "wait" || p[0].GetMaxWait() == "" || !p[0].GetReady() {
		t.Errorf("pools %v", p)
	}
}
