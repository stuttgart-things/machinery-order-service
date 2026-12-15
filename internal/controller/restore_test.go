package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
)

// restoreOrder does what a K10/Velero restore of the namespace does to an
// Order while the service is down (#100): the Order comes back with spec,
// labels, annotations and finalizer, but without status and with a new UID;
// its Messages come back without ownerReferences.
func restoreOrder(t *testing.T, e *env, name string) {
	t.Helper()
	ctx := context.Background()
	e.stop()
	time.Sleep(200 * time.Millisecond)
	old := &v1alpha1.Order{}
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, old); err != nil {
		t.Fatal(err)
	}
	if old.Annotations[v1alpha1.UIDKey] != string(old.UID) {
		t.Fatalf("UID annotation %q, UID %s", old.Annotations[v1alpha1.UIDKey], old.UID)
	}
	backup := old.DeepCopy()
	old.Finalizers = nil
	if err := e.c.Update(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	for {
		err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, &v1alpha1.Order{})
		if apierrors.IsNotFound(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	restored := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: backup.Labels,
			Annotations: backup.Annotations, Finalizers: backup.Finalizers},
		Spec: backup.Spec,
	}
	if err := e.c.Create(ctx, restored); err != nil {
		t.Fatal(err)
	}
	var msgs v1alpha1.MessageList
	if err := e.c.List(ctx, &msgs, client.InNamespace("default"), client.MatchingLabels{v1alpha1.OrderIDKey: name}); err != nil {
		t.Fatal(err)
	}
	for i := range msgs.Items {
		msgs.Items[i].OwnerReferences = nil
		if err := e.c.Update(ctx, &msgs.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
	e.startManager(t)
}

// A Ready order restored without its status is rebuilt from git: phase
// Recovered, then Ready again; no second pull request, no message, its
// Messages owned by it again.
func TestRestoreReady(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	name := "ord-00000000r001"
	e.order(t, name, `{"name":"rest"}`)
	e.wait(t, name, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(e.git.Pulls()[0].Number)
	e.machinery.Set("NativeVsphereVM", "default", "rest-vm", machinery.Resource{Ready: true, Address: "10.31.103.11"})
	e.wait(t, name, "Ready", phase(v1alpha1.PhaseReady))
	waitSent(t, e, name, 2)

	restoreOrder(t, e, name)
	o := e.wait(t, name, "Ready after the restore", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Annotations[v1alpha1.UIDKey] == string(o.UID)
	})
	h := o.Status.History
	if h[0].Phase != v1alpha1.PhaseRecovered || !strings.Contains(h[0].Message, "status lost") || !strings.Contains(h[0].Message, "/pull/") {
		t.Fatalf("history %+v", h)
	}
	if d := o.Status.Delivery; d == nil || d.PullRequest == nil || d.PullRequest.State != "merged" {
		t.Fatalf("delivery %+v", d)
	}
	if n := len(e.git.Pulls()); n != 1 {
		t.Fatalf("%d pull requests", n)
	}
	time.Sleep(500 * time.Millisecond)
	if got := e.sent.For(name); len(got) != 2 {
		t.Fatalf("messages after the restore: %+v", got)
	}
	var msgs v1alpha1.MessageList
	if err := e.c.List(ctx, &msgs, client.InNamespace("default"), client.MatchingLabels{v1alpha1.OrderIDKey: name}); err != nil {
		t.Fatal(err)
	}
	if len(msgs.Items) != 2 {
		t.Fatalf("%d messages in the inbox", len(msgs.Items))
	}
	for _, m := range msgs.Items {
		if !metav1.IsControlledBy(&m, o) {
			t.Fatalf("message %s not adopted: %+v", m.Name, m.OwnerReferences)
		}
	}
}

// An order restored while its pull request is open follows that pull
// request without announcing it again; its merge and Ready are announced.
func TestRestorePROpen(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	name := "ord-00000000r002"
	e.order(t, name, `{"name":"open"}`)
	e.wait(t, name, "PROpen", phase(v1alpha1.PhasePROpen))
	waitSent(t, e, name, 1)

	restoreOrder(t, e, name)
	o := e.wait(t, name, "PROpen after the restore", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhasePROpen && o.Annotations[v1alpha1.UIDKey] == string(o.UID)
	})
	if len(o.Status.History) != 1 || !strings.Contains(o.Status.History[0].Message, "status lost") {
		t.Fatalf("history %+v", o.Status.History)
	}
	if n := len(e.git.Pulls()); n != 1 {
		t.Fatalf("%d pull requests", n)
	}
	time.Sleep(300 * time.Millisecond)
	if got := e.sent.For(name); len(got) != 1 {
		t.Fatalf("messages after the restore: %+v", got)
	}

	e.git.Merge(e.git.Pulls()[0].Number)
	e.machinery.Set("NativeVsphereVM", "default", "open-vm", machinery.Resource{Ready: true})
	e.wait(t, name, "Ready", phase(v1alpha1.PhaseReady))
	if got := waitSent(t, e, name, 2); !strings.Contains(got[1].Title, "is Ready") {
		t.Fatalf("Ready message %+v", got[1])
	}
	// the restored PROpen Message keeps its name; Ready gets its own
	waitMessage(t, e, name, v1alpha1.PhaseReady)
}

// An order whose pull request was closed is not ordered again by a
// restore: it fails with the reason, without a new pull request.
func TestRestoreCancelled(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	name := "ord-00000000r003"
	e.order(t, name, `{"name":"gone"}`)
	e.wait(t, name, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.ClosePR(e.git.Pulls()[0].Number)
	e.wait(t, name, "Cancelled", phase(v1alpha1.PhaseCancelled))
	sent := len(e.sent.For(name))

	restoreOrder(t, e, name)
	o := e.wait(t, name, "Failed after the restore", phase(v1alpha1.PhaseFailed))
	if !strings.Contains(o.Status.Message, "status lost") {
		t.Fatalf("message %q", o.Status.Message)
	}
	if n := len(e.git.Pulls()); n != 1 {
		t.Fatalf("%d pull requests", n)
	}
	time.Sleep(300 * time.Millisecond)
	if got := e.sent.For(name); len(got) != sent {
		t.Fatalf("messages after the restore: %+v", got)
	}
}
