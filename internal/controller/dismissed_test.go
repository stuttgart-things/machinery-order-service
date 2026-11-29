package controller_test

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
)

// A Dismissed order is final: nothing the spec asks for (cancel, an expiry,
// a teardown) moves it. No envtest needed: the controller returns before it
// reads git, renders or asks machinery (all nil here).
func TestDismissedLeftAlone(t *testing.T) {
	if !v1alpha1.PhaseDismissed.Terminal() || v1alpha1.PhaseDismissed.Teardownable() || v1alpha1.PhaseDismissed.Dismissable() {
		t.Fatal("Dismissed must be terminal, not teardownable, not dismissable again")
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	past := metav1.NewTime(time.Now().Add(-time.Hour))
	when := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: "ord-dismissed", Namespace: "default"},
		Spec: v1alpha1.OrderSpec{
			Template: "t", Placement: v1alpha1.Placement{ManagementCluster: "machinery"},
			Cancel:    true,
			AutoMerge: &v1alpha1.OrderAutoMerge{Rule: "r", ExpiresAt: &past},
			Teardown:  &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/alice"},
		},
		Status: v1alpha1.OrderStatus{
			OrderID: "ord-dismissed", Phase: v1alpha1.PhaseDismissed, Message: "dismissed by user:default/alice",
			History: []v1alpha1.PhaseTransition{
				{Phase: v1alpha1.PhaseFailed, Time: when, Message: "delivery: taken"},
				{Phase: v1alpha1.PhaseDismissed, Time: when, Message: "dismissed by user:default/alice"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}).WithObjects(o).Build()
	r := &controller.OrderReconciler{Client: c, Namespace: "default"}
	key := types.NamespacedName{Namespace: "default", Name: "ord-dismissed"}
	for i := 0; i < 2; i++ {
		res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
		if err != nil || res.RequeueAfter != 0 {
			t.Fatalf("reconcile: %+v %v", res, err)
		}
	}
	got := &v1alpha1.Order{}
	if err := c.Get(context.Background(), key, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != v1alpha1.PhaseDismissed || got.Status.Message != o.Status.Message ||
		len(got.Status.History) != 2 || got.Status.Teardown != nil {
		t.Errorf("the controller moved a Dismissed order: %+v", got.Status)
	}
	if got.Spec.Teardown.RequestedBy != "user:default/alice" {
		t.Errorf("spec.teardown changed: %+v", got.Spec.Teardown)
	}
}
