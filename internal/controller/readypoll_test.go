package controller_test

import (
	"context"
	"strings"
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
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery/machinerytest"
)

// #125: shortly after Ready an order is asked for at LivePoll, later at
// ReadyPoll; at either pace a new address reaches the status and the usage
// text. No envtest needed: one Reconcile answers when it comes back.
func TestReadyPoll(t *testing.T) {
	const live, ready = 30 * time.Second, 5 * time.Minute
	building := v1alpha1.PhaseBuilding
	for _, tc := range []struct {
		name string
		// history as phases and how long ago they began
		history   []v1alpha1.Phase
		ago       []time.Duration
		readyPoll time.Duration
		want      time.Duration
	}{
		{"just Ready", []v1alpha1.Phase{building, v1alpha1.PhaseReady}, []time.Duration{20 * time.Minute, time.Minute}, ready, live},
		{"still within 10 minutes", []v1alpha1.Phase{building, v1alpha1.PhaseReady}, []time.Duration{20 * time.Minute, 9 * time.Minute}, ready, live},
		{"after 10 minutes", []v1alpha1.Phase{building, v1alpha1.PhaseReady}, []time.Duration{20 * time.Minute, 11 * time.Minute}, ready, ready},
		{"becomes Ready now", []v1alpha1.Phase{building}, []time.Duration{20 * time.Minute}, ready, live},
		{
			"a withdrawn teardown does not start it again",
			[]v1alpha1.Phase{building, v1alpha1.PhaseReady, v1alpha1.PhaseTeardownPROpen, v1alpha1.PhaseReady},
			[]time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour, time.Minute}, ready, ready,
		},
		{
			"a change does",
			[]v1alpha1.Phase{building, v1alpha1.PhaseReady, v1alpha1.PhaseChanging, v1alpha1.PhaseReady},
			[]time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour, time.Minute}, ready, live,
		},
		{"ReadyPoll shorter than LivePoll", []v1alpha1.Phase{building, v1alpha1.PhaseReady}, []time.Duration{20 * time.Minute, time.Minute}, 10 * time.Second, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			_ = clientgoscheme.AddToScheme(scheme)
			_ = v1alpha1.AddToScheme(scheme)
			o := &v1alpha1.Order{
				ObjectMeta: metav1.ObjectMeta{Name: "ord-readypoll", Namespace: "default"},
				Spec:       v1alpha1.OrderSpec{Template: "t", Placement: v1alpha1.Placement{ManagementCluster: "machinery"}},
				Status: v1alpha1.OrderStatus{
					OrderID: "ord-readypoll",
					Phase:   tc.history[len(tc.history)-1],
					XRRef:   &v1alpha1.ObjectRef{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM", Name: "demo-vm", Namespace: "default"},
					Live:    &v1alpha1.LiveStatus{Found: true, Ready: true, Address: "10.31.103.5"},
				},
			}
			for i, p := range tc.history {
				o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{Phase: p, Time: metav1.NewTime(time.Now().Add(-tc.ago[i]))})
			}
			mc := &v1alpha1.ManagementCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "machinery"},
				Spec:       v1alpha1.ManagementClusterSpec{Machinery: &v1alpha1.Machinery{Endpoint: "machinery:50051", Insecure: true}},
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}, &v1alpha1.Message{}).WithObjects(o, mc).Build()
			m := &machinerytest.Fake{}
			m.Set("NativeVsphereVM", "default", "demo-vm", machinery.Resource{Ready: true, Address: "10.31.103.9"})
			r := &controller.OrderReconciler{Client: c, Machinery: m, Namespace: "default", LivePoll: live, ReadyPoll: tc.readyPoll}

			key := types.NamespacedName{Namespace: "default", Name: o.Name}
			res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
			if err != nil {
				t.Fatal(err)
			}
			if res.RequeueAfter != tc.want {
				t.Errorf("comes back after %s, want %s", res.RequeueAfter, tc.want)
			}
			got := &v1alpha1.Order{}
			if err := c.Get(context.Background(), key, got); err != nil {
				t.Fatal(err)
			}
			if got.Status.Phase != v1alpha1.PhaseReady || got.Status.Live.Address != "10.31.103.9" {
				t.Errorf("phase %s live %+v", got.Status.Phase, got.Status.Live)
			}
			if u := got.Status.Usage; u == nil || !strings.Contains(u.Text, "10.31.103.9") || strings.Contains(u.Text, "10.31.103.5") {
				t.Errorf("usage %+v", u)
			}
		})
	}
}
