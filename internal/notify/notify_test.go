package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func order() *v1alpha1.Order {
	return &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: "ord-1"},
		Spec: v1alpha1.OrderSpec{
			RequestedBy: "user:default/martin",
			Placement:   v1alpha1.Placement{ManagementCluster: "machinery-hv"},
		},
		Status: v1alpha1.OrderStatus{
			XRRef: &v1alpha1.ObjectRef{Kind: "ManagedNamespace", Name: "mos-martin"},
			Live:  &v1alpha1.LiveStatus{Found: true, Ready: true},
			Delivery: &v1alpha1.DeliveryStatus{PullRequest: &v1alpha1.PullRequest{
				Number: 7, URL: "https://github.com/o/r/pull/7",
			}},
		},
	}
}

func history(o *v1alpha1.Order, phases ...v1alpha1.Phase) {
	for _, p := range phases {
		o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{Phase: p, Time: metav1.Now(), Message: "because " + string(p)})
	}
}

func TestMessagesOnlyNewNotablePhases(t *testing.T) {
	o := order()
	history(o, v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhasePROpen)
	got := Messages(o, 0, "https://orders.example/")
	if len(got) != 1 || got[0].URL != "https://github.com/o/r/pull/7" || got[0].AssigneeName != "user:default/martin" ||
		got[0].Tags != "order,propen,machinery-hv,ManagedNamespace,order=ord-1" ||
		!strings.Contains(got[0].Message, "ManagedNamespace mos-martin (order ord-1) waits for its pull request #7") {
		t.Fatalf("%+v", got)
	}
	history(o, v1alpha1.PhaseMerged, v1alpha1.PhaseBuilding, v1alpha1.PhaseReady)
	got = Messages(o, 3, "https://orders.example/")
	if len(got) != 1 || got[0].Severity != "success" || got[0].URL != "https://orders.example/ui/orders/ord-1" {
		t.Fatalf("%+v", got)
	}
	if got := Messages(o, 99, ""); got != nil {
		t.Fatalf("past the end: %+v", got)
	}
}

func TestMessagesFailedAndTeardown(t *testing.T) {
	o := order()
	history(o, v1alpha1.PhaseFailed)
	if got := Messages(o, 0, ""); len(got) != 1 || got[0].Severity != "error" || !strings.HasSuffix(got[0].Message, "failed: because Failed") || got[0].URL != "" {
		t.Fatalf("%+v", got)
	}
	o = order()
	o.Status.Teardown = &v1alpha1.TeardownStatus{Delivery: &v1alpha1.DeliveryStatus{PullRequest: &v1alpha1.PullRequest{Number: 9, URL: "https://github.com/o/r/pull/9"}}}
	history(o, v1alpha1.PhaseTeardownPROpen, v1alpha1.PhaseTearingDown, v1alpha1.PhaseDeleted)
	got := Messages(o, 0, "")
	if len(got) != 2 || got[0].URL != "https://github.com/o/r/pull/9" || got[1].Message != "because Deleted" {
		t.Fatalf("%+v", got)
	}
}

func TestMessagesRecoveredSkipsWhatWasAnnounced(t *testing.T) {
	o := order()
	o.Spec.Recovered = &v1alpha1.RecoveredFrom{}
	history(o, v1alpha1.PhasePROpen, v1alpha1.PhaseReady, v1alpha1.PhaseFailed)
	if got := Messages(o, 0, ""); len(got) != 1 || got[0].Severity != "error" {
		t.Fatalf("%+v", got)
	}
}

func TestRecipientOwnerFirst(t *testing.T) {
	o := order()
	o.Status.Owner = "group:default/team"
	if r := Recipient(o); r != "group:default/team" {
		t.Fatal(r)
	}
}

func TestHTTPSend(t *testing.T) {
	var got Message
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	if err := (HTTP{}).Send(context.Background(), Target{URL: srv.URL + "/", Token: "t"}, Message{Title: "hi"}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer t" || path != "/pitch" || got.Title != "hi" {
		t.Fatalf("auth %q path %q msg %+v", auth, path, got)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer bad.Close()
	if err := (HTTP{}).Send(context.Background(), Target{URL: bad.URL}, Message{}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err %v", err)
	}
}

// TestMessagesApproval: the approval events are messages of their own,
// tagged approval (docs/adr/0007-approval.md), also the Cancelled entry of
// a rejection.
func TestMessagesApproval(t *testing.T) {
	o := order()
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhasePROpen, Time: metav1.Now(), Message: "pull request; awaiting approval", Event: v1alpha1.EventAwaitingApproval},
		{Phase: v1alpha1.PhasePROpen, Time: metav1.Now(), Message: "approved by user:default/pe (rule platform): ok", Event: v1alpha1.EventApproved},
		{Phase: v1alpha1.PhaseCancelled, Time: metav1.Now(), Message: "rejected by user:default/pe (rule platform): too big", Event: v1alpha1.EventRejected},
		{Phase: v1alpha1.PhaseCancelled, Time: metav1.Now(), Message: "cancelled"},
	}
	got := Messages(o, 0, "https://orders.example")
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got[0].Severity != "warning" || got[0].URL != "https://orders.example/ui/orders/ord-1" ||
		got[0].Tags != "order,propen,machinery-hv,ManagedNamespace,order=ord-1,approval,awaitingapproval" ||
		!strings.Contains(got[0].Message, "waits for approval #7") {
		t.Errorf("awaiting: %+v", got[0])
	}
	if got[1].Severity != "success" || !strings.Contains(got[1].Message, "was approved by user:default/pe (rule platform): ok") || got[1].Seq != 1 {
		t.Errorf("approved: %+v", got[1])
	}
	if got[2].Severity != "error" || got[2].AssigneeName != "user:default/martin" || !strings.Contains(got[2].Message, "too big") ||
		!strings.HasSuffix(got[2].Tags, ",approval,rejected") {
		t.Errorf("rejected: %+v", got[2])
	}
	if got := Messages(o, 0, ""); got[0].URL != "https://github.com/o/r/pull/7" {
		t.Errorf("without a UI the link is the pull request: %+v", got[0])
	}
}

// TestMessagesTeardownApproval: the teardown's approval events (#101) are
// messages of their own, tagged approval, pointing at the teardown's pull
// request.
func TestMessagesTeardownApproval(t *testing.T) {
	o := order()
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, Delivery: &v1alpha1.DeliveryStatus{
		PullRequest: &v1alpha1.PullRequest{Number: 9, URL: "https://github.com/o/r/pull/9"},
	}}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: metav1.Now(), Message: "teardown pull request; awaiting approval", Event: v1alpha1.EventTeardownAwaitingApproval},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: metav1.Now(), Message: "teardown approved by user:default/pe (rule platform)", Event: v1alpha1.EventTeardownApproved},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "teardown rejected by user:default/pe (rule platform): still needed", Event: v1alpha1.EventTeardownRejected},
	}
	got := Messages(o, 0, "")
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got[0].Severity != "warning" || got[0].URL != "https://github.com/o/r/pull/9" ||
		!strings.HasSuffix(got[0].Tags, ",approval,teardownawaitingapproval") || !strings.Contains(got[0].Message, "waits for approval #9") {
		t.Errorf("awaiting: %+v", got[0])
	}
	if got[1].Severity != "success" || !strings.Contains(got[1].Message, "teardown approved by user:default/pe") {
		t.Errorf("approved: %+v", got[1])
	}
	if got[2].Severity != "info" || !strings.Contains(got[2].Message, "still needed") || !strings.HasPrefix(got[2].Tags, "order,ready,") {
		t.Errorf("rejected: %+v", got[2])
	}
}

// #98: a note within PROpen or Ready (an unverified capability, a new
// owner) is no second phase message; events within a phase still are.
func TestMessagesSkipNotes(t *testing.T) {
	o := order()
	history(o, v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhasePROpen)
	o.Status.History[2].Event = v1alpha1.EventAwaitingApproval
	history(o, v1alpha1.PhasePROpen) // capabilities.Unverified
	got := Messages(o, 0, "")
	if len(got) != 1 || got[0].Seq != 2 || !strings.Contains(got[0].Title, "waits for approval") {
		t.Fatalf("PROpen with a note: %+v", got)
	}
	o.Status.History = append(o.Status.History, v1alpha1.PhaseTransition{Phase: v1alpha1.PhasePROpen, Time: metav1.Now(),
		Message: "approved by user:default/anna", Event: v1alpha1.EventApproved})
	if got := Messages(o, 4, ""); len(got) != 1 || !strings.Contains(got[0].Title, "approved") {
		t.Fatalf("event within PROpen: %+v", got)
	}

	history(o, v1alpha1.PhaseMerged, v1alpha1.PhaseApplied, v1alpha1.PhaseReady, v1alpha1.PhaseReady) // owner taken from the XR
	got = Messages(o, 5, "")
	if len(got) != 1 || got[0].Seq != 7 || got[0].Phase != v1alpha1.PhaseReady {
		t.Fatalf("Ready with a note: %+v", got)
	}
	if got := Messages(o, 8, ""); got != nil {
		t.Fatalf("the note alone: %+v", got)
	}
}

// #100: an order whose status was rebuilt from git after a restore (phase
// Recovered in its timeline) does not announce Ready again.
func TestMessagesRestored(t *testing.T) {
	o := order()
	history(o, v1alpha1.PhaseRecovered, v1alpha1.PhaseBuilding, v1alpha1.PhaseReady, v1alpha1.PhaseFailed)
	got := Messages(o, 0, "")
	if len(got) != 1 || got[0].Phase != v1alpha1.PhaseFailed {
		t.Fatalf("%+v", got)
	}
}

// #30: the expiry warning, an extension and a reminder are announced, the
// withdrawal of the expiry teardown after an extension is not (and is no
// second Ready message either).
func TestMessagesLifetime(t *testing.T) {
	o := order()
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, Delivery: &v1alpha1.DeliveryStatus{
		PullRequest: &v1alpha1.PullRequest{Number: 9, URL: "https://github.com/o/r/pull/9"},
	}}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "ready"},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "expires at 2026-12-27T10:00:00Z (in 1d)", Event: v1alpha1.EventExpiryWarning},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: metav1.Now(), Message: "teardown pull request"},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: metav1.Now(), Message: "expired at …; its teardown pull request #9 is still open", Event: v1alpha1.EventExpiryReminder},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: metav1.Now(), Message: "lifetime extended by user:default/martin to …", Event: v1alpha1.EventExtended},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "teardown withdrawn: the lifetime was extended", Event: v1alpha1.EventExpiryWithdrawn},
	}
	got := Messages(o, 1, "")
	if len(got) != 4 {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	if got[0].Severity != "warning" || got[0].Title != "Order ord-1 expires soon" || !strings.HasSuffix(got[0].Tags, ",lifetime,expirywarning") {
		t.Errorf("warning: %+v", got[0])
	}
	if got[1].Phase != v1alpha1.PhaseTeardownPROpen {
		t.Errorf("teardown PR: %+v", got[1])
	}
	if got[2].Severity != "warning" || got[2].URL != "https://github.com/o/r/pull/9" || !strings.Contains(got[2].Message, "still open") {
		t.Errorf("reminder: %+v", got[2])
	}
	if got[3].Severity != "info" || got[3].Title != "Order ord-1 extended" {
		t.Errorf("extended: %+v", got[3])
	}
}

// A cancel or a pull request closed without a merge tells the orderer
// (#113); a rejection stays its own event.
func TestMessagesCancelled(t *testing.T) {
	o := order()
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhasePROpen, Time: metav1.Now(), Message: "pull request; awaiting approval", Event: v1alpha1.EventAwaitingApproval},
		{Phase: v1alpha1.PhaseCancelled, Time: metav1.Now(), Message: "cancelled by user:default/martin: pull request closed"},
	}
	got := Messages(o, 1, "https://orders.example")
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	m := got[0]
	if m.Phase != v1alpha1.PhaseCancelled || m.Event != "" || m.Severity != "info" || m.Title != "Order ord-1 cancelled" ||
		m.URL != "https://github.com/o/r/pull/7" || m.AssigneeName != "user:default/martin" ||
		m.Message != "ManagedNamespace mos-martin (order ord-1): cancelled by user:default/martin: pull request closed. Nothing was built." ||
		m.Tags != "order,cancelled,machinery-hv,ManagedNamespace,order=ord-1" {
		t.Errorf("%+v", m)
	}
	if got := Messages(o, 0, ""); got[0].Event != v1alpha1.EventAwaitingApproval {
		t.Errorf("event not carried: %+v", got[0])
	}
}

// #67: a change announces its pull request, its approval events, the
// withdrawal and the change itself; the Changing phase is not announced.
func TestMessagesChange(t *testing.T) {
	o := order()
	o.Status.Change = &v1alpha1.ChangeStatus{Attempt: 1, Delivery: &v1alpha1.DeliveryStatus{
		PullRequest: &v1alpha1.PullRequest{Number: 12, URL: "https://github.com/o/r/pull/12"},
	}}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "ready"},
		{Phase: v1alpha1.PhaseChangePROpen, Time: metav1.Now(), Message: "change pull request; awaiting approval", Event: v1alpha1.EventChangeAwaitingApproval},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "change rejected by user:default/pe: too big", Event: v1alpha1.EventChangeRejected},
		{Phase: v1alpha1.PhaseChangePROpen, Time: metav1.Now(), Message: "change pull request"},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "change withdrawn: pull request closed without a merge", Event: v1alpha1.EventChangeWithdrawn},
		{Phase: v1alpha1.PhaseChangePROpen, Time: metav1.Now(), Message: "change pull request; awaiting approval", Event: v1alpha1.EventChangeAwaitingApproval},
		{Phase: v1alpha1.PhaseChangePROpen, Time: metav1.Now(), Message: "change approved by user:default/pe (rule platform)", Event: v1alpha1.EventChangeApproved},
		{Phase: v1alpha1.PhaseChanging, Time: metav1.Now(), Message: "change merged"},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "changed: VM vm1 is Ready", Event: v1alpha1.EventChanged},
	}
	got := Messages(o, 1, "")
	if len(got) != 7 {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	if got[0].Severity != "warning" || got[0].URL != "https://github.com/o/r/pull/12" ||
		!strings.HasSuffix(got[0].Tags, ",change,approval,changeawaitingapproval") || !strings.Contains(got[0].Message, "waits for approval #12") {
		t.Errorf("awaiting: %+v", got[0])
	}
	if got[1].Severity != "info" || !strings.Contains(got[1].Message, "too big") || !strings.Contains(got[1].Message, "stays as it was") {
		t.Errorf("rejected: %+v", got[1])
	}
	if got[2].Phase != v1alpha1.PhaseChangePROpen || got[2].Event != "" || !strings.Contains(got[2].Message, "please review and merge it") {
		t.Errorf("change PR: %+v", got[2])
	}
	if got[3].Severity != "info" || got[3].Title != "Change of order ord-1 withdrawn" || strings.Contains(got[3].Tags, "approval") {
		t.Errorf("withdrawn: %+v", got[3])
	}
	if got[5].Severity != "success" || !strings.Contains(got[5].Message, "change approved by user:default/pe") {
		t.Errorf("approved: %+v", got[5])
	}
	if got[6].Severity != "success" || got[6].Title != "Order ord-1 changed" || !strings.HasSuffix(got[6].Tags, ",change,changed") {
		t.Errorf("changed: %+v", got[6])
	}

	// with auto-merge the service merges it
	o.Spec.Change = &v1alpha1.ChangeRequest{Attempt: 1, AutoMerge: &v1alpha1.OrderAutoMerge{Rule: "self"}}
	if got := Messages(o, 3, ""); !strings.Contains(got[0].Message, "the service merges it") {
		t.Errorf("auto-merge: %+v", got[0])
	}
}

func TestMessagesCapacity(t *testing.T) {
	o := order()
	deadline := metav1.NewTime(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	o.Status.Capacity = &v1alpha1.CapacityStatus{Pool: "kata", Deadline: &deadline}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseWaitingForCapacity, Time: metav1.Now(), Message: "waiting for capacity in pool kata: needs memory 8Gi (2Gi free); position 1", Event: v1alpha1.EventWaitingForCapacity},
		{Phase: v1alpha1.PhasePlaced, Time: metav1.Now(), Message: "capacity in pool kata after waiting 2h", Event: v1alpha1.EventCapacityAvailable},
	}
	got := Messages(o, 0, "")
	if len(got) != 2 {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	if got[0].Severity != "info" || got[0].Title != "Order ord-1 waits for capacity" ||
		!strings.Contains(got[0].Message, "position 1") || !strings.Contains(got[0].Message, "by 2026-12-31T12:00:00Z it is cancelled") ||
		!strings.HasSuffix(got[0].Tags, ",capacity,waitingforcapacity") {
		t.Errorf("waiting: %+v", got[0])
	}
	if got[1].Title != "Order ord-1 goes on" || !strings.Contains(got[1].Message, "after waiting 2h") {
		t.Errorf("available: %+v", got[1])
	}
}
