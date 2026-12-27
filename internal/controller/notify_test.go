package controller_test

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
)

// #72: one message per phase that needs the recipient, to the global
// omni-pitcher; each phase once, however often the order is reconciled.
func TestNotifyLifecycle(t *testing.T) {
	e := start(t)
	e.cluster(t, false)

	e.order(t, "ord-00000000n001", `{"name":"note","owner":"group:default/note-team"}`)
	e.wait(t, "ord-00000000n001", "PROpen", phase(v1alpha1.PhasePROpen))
	msgs := waitSent(t, e, "ord-00000000n001", 1)
	m := msgs[0]
	if m.Target.URL != "http://homerun.global" || m.System != "machinery-order-service" ||
		m.AssigneeName != "group:default/note-team" || m.Severity != "info" ||
		!strings.Contains(m.Title, "pull request open") || !strings.Contains(m.URL, "/pull/") ||
		!strings.Contains(m.Message.Message, "please review and merge") {
		t.Fatalf("PROpen message %+v", m)
	}

	// #73: the same message in the inbox, owned by the order
	msg := waitMessage(t, e, "ord-00000000n001", v1alpha1.PhasePROpen)
	if msg.Spec.Recipient != "group:default/note-team" || msg.Spec.OrderID != "ord-00000000n001" ||
		len(msg.OwnerReferences) != 1 || msg.OwnerReferences[0].Name != "ord-00000000n001" || msg.Spec.Title != m.Title {
		t.Fatalf("inbox message %+v", msg)
	}

	e.git.Merge(e.git.Pulls()[0].Number)
	e.machinery.Set("NativeVsphereVM", "default", "note-vm", machinery.Resource{Ready: true, Address: "10.31.103.9"})
	e.wait(t, "ord-00000000n001", "Ready", phase(v1alpha1.PhaseReady))
	msgs = waitSent(t, e, "ord-00000000n001", 2)
	m = msgs[1]
	if m.Severity != "success" || m.URL != "https://orders.example/orders/ui/orders/ord-00000000n001" ||
		!strings.Contains(m.Message.Message, "is Ready on machinery") || !strings.Contains(m.Message.Message, "10.31.103.9") {
		t.Fatalf("Ready message %+v", m)
	}
	// Ready is polled again and again; it is announced once.
	time.Sleep(500 * time.Millisecond)
	if n := len(e.sent.For("ord-00000000n001")); n != 2 {
		t.Fatalf("%d messages, want 2: %+v", n, e.sent.For("ord-00000000n001"))
	}
}

// A cluster's own omni-pitcher (with its token Secret) wins over the global
// one; a disabled cluster sends nothing.
func TestNotifyClusterTarget(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	if err := e.c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "homerun-labda", Namespace: "default"},
		StringData: map[string]string{"token": " pitch-token\n"},
	}); err != nil {
		t.Fatal(err)
	}
	setNotifications(t, e, &v1alpha1.Notifications{Homerun: &v1alpha1.Homerun{
		URL: "https://homerun.labda", TokenSecretRef: &v1alpha1.SecretKeyRef{Name: "homerun-labda"},
	}})

	e.order(t, "ord-00000000n002", `{"name":"lab"}`)
	m := waitSent(t, e, "ord-00000000n002", 1)[0]
	if m.Target.URL != "https://homerun.labda" || m.Target.Token != "pitch-token" {
		t.Fatalf("target %+v", m.Target)
	}

	setNotifications(t, e, &v1alpha1.Notifications{Disabled: true})
	e.order(t, "ord-00000000n003", `{"name":"quiet"}`)
	e.wait(t, "ord-00000000n003", "PROpen", phase(v1alpha1.PhasePROpen))
	time.Sleep(300 * time.Millisecond)
	if got := e.sent.For("ord-00000000n003"); len(got) != 0 {
		t.Fatalf("disabled cluster sent %+v", got)
	}
	// no homerun2 pitch, but the inbox has it
	waitMessage(t, e, "ord-00000000n003", v1alpha1.PhasePROpen)
}

func setNotifications(t *testing.T, e *env, n *v1alpha1.Notifications) {
	t.Helper()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Notifications = n
	if err := e.c.Update(context.Background(), mc); err != nil {
		t.Fatal(err)
	}
	// the reconciler reads the cluster from its cache
	time.Sleep(200 * time.Millisecond)
}

func waitSent(t *testing.T, e *env, name string, n int) []sentMessage {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got := e.sent.For(name); len(got) >= n {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: want %d messages, got %+v", name, n, e.sent.For(name))
	return nil
}

// #72 (b): while Ready the order carries the usage text (cluster part and
// runtime part), the Ready message too; once the XR is gone, the text goes.
func TestUsageWhileReady(t *testing.T) {
	e := start(t)
	e.renderer.Usage = "Template part for {{ .params.name }}."
	e.cluster(t, false)
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Usage = "Log in with `kubectl oidc-login`; VM **{{ .params.name }}** answers on {{ .live.address }}."
	if err := e.c.Update(context.Background(), mc); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	e.order(t, "ord-00000000u001", `{"name":"use"}`)
	e.wait(t, "ord-00000000u001", "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(e.git.Pulls()[0].Number)
	e.machinery.Set("NativeVsphereVM", "default", "use-vm", machinery.Resource{Ready: true, Address: "10.31.103.5", Info: map[string]string{"cpu": "4"}})
	o := e.wait(t, "ord-00000000u001", "Ready with usage", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Usage != nil
	})
	u := o.Status.Usage
	if u.Error != "" || !strings.HasPrefix(u.Text, "Template part for use.\n\nLog in with `kubectl oidc-login`; VM **use** answers on 10.31.103.5.\n\n**NativeVsphereVM `use-vm`**") ||
		!strings.Contains(u.Text, "- cpu: `4`") {
		t.Fatalf("usage %+v", u)
	}
	if len(u.Parts) != 3 || u.Parts[0].Kind != "template" || u.Parts[0].Text != "Template part for use." ||
		u.Parts[1].Kind != "cluster" || u.Parts[1].Title != "Access to "+mc.Name || u.Parts[2].Kind != "runtime" {
		t.Fatalf("usage parts %+v", u.Parts)
	}
	ready := waitSent(t, e, "ord-00000000u001", 2)[1]
	if !strings.Contains(ready.Message.Message, "VM **use** answers on 10.31.103.5") {
		t.Fatalf("Ready message %+v", ready)
	}
	// polled again with nothing new: the text and its time stay
	time.Sleep(400 * time.Millisecond)
	if err := e.c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "ord-00000000u001"}, o); err != nil {
		t.Fatal(err)
	}
	if !o.Status.Usage.RenderedAt.Equal(&u.RenderedAt) {
		t.Fatalf("re-rendered without a change: %v -> %v", u.RenderedAt, o.Status.Usage.RenderedAt)
	}

	// a new address (#125) replaces the old one in the status and the text
	e.machinery.Set("NativeVsphereVM", "default", "use-vm", machinery.Resource{Ready: true, Address: "10.31.103.9", Info: map[string]string{"cpu": "4"}})
	o = e.wait(t, "ord-00000000u001", "usage with the new address", func(o *v1alpha1.Order) bool {
		return o.Status.Usage != nil && strings.Contains(o.Status.Usage.Text, "answers on 10.31.103.9.")
	})
	if o.Status.Phase != v1alpha1.PhaseReady || o.Status.Live.Address != "10.31.103.9" ||
		!strings.Contains(o.Status.Usage.Text, "- Address: `10.31.103.9`") || strings.Contains(o.Status.Usage.Text, "10.31.103.5") {
		t.Fatalf("after the address changed: live %+v usage %+v", o.Status.Live, o.Status.Usage)
	}

	e.machinery.Delete("NativeVsphereVM", "default", "use-vm")
	e.wait(t, "ord-00000000u001", "Deleted without usage", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseDeleted && o.Status.Usage == nil
	})
}

func waitMessage(t *testing.T, e *env, order string, p v1alpha1.Phase) *v1alpha1.Message {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var list v1alpha1.MessageList
		if err := e.c.List(context.Background(), &list, client.InNamespace("default"), client.MatchingLabels{v1alpha1.OrderIDKey: order}); err == nil {
			for i := range list.Items {
				if list.Items[i].Spec.Phase == p {
					return &list.Items[i]
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: no %s message in the inbox", order, p)
	return nil
}
