package web_test

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/auth/authtest"
)

// TestApproveRejectButtons: the detail page offers Approve only to a
// caller a rule allows who did not place the order, with relative URLs;
// the form approves (docs/adr/0007-approval.md).
func TestApproveRejectButtons(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	o := order("ord-a", "user:default/bob", v1alpha1.PhasePROpen)
	o.Spec.Rendered.Parameters = &runtime.RawExtension{Raw: []byte(`{"owner":"group:default/platform"}`)}
	mc := &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "machinery"}, Spec: v1alpha1.ManagementClusterSpec{
		Approval: &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{Name: "platform", Groups: []string{"group:default/platform"}}}},
	}}
	h, c := handler(t, a, o, mc)

	claims := iss.Claims("x")
	claims["preferred_username"] = "pe"
	claims[auth.ZitadelRolesClaim] = map[string]any{"backstage-team-platform": map[string]any{}}
	pe := map[string]string{"Authorization": "Bearer " + iss.Sign(t, claims)}
	bob := map[string]string{"X-Forwarded-User": "bob@sthings.example"}

	_, body := get(t, h, "/orders/ui/orders/ord-a", pe)
	if !strings.Contains(body, `hx-post="ui/orders/ord-a/approve"`) || !strings.Contains(body, `hx-post="ui/orders/ord-a/reject"`) {
		t.Fatalf("the approver sees no approve/reject:\n%s", body)
	}
	if m := absolute.FindString(strings.Replace(body, `<base href="/orders/">`, "", 1)); m != "" {
		t.Errorf("absolute URL %q", m)
	}
	_, own := get(t, h, "/orders/ui/orders/ord-a", bob)
	if strings.Contains(own, "ord-a/approve") {
		t.Error("the orderer may approve their own order")
	}
	if !strings.Contains(own, "ord-a/reject") {
		t.Error("the orderer may not reject (withdraw) their own order")
	}

	cur := &v1alpha1.Order{}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, cur)
	form := url.Values{"resourceVersion": {cur.ResourceVersion}, "comment": {"go"}}
	req := httptest.NewRequest("POST", "/orders/ui/orders/ord-a/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", pe["Authorization"])
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, cur)
	if d := cur.Spec.Decision; d == nil || d.Decision != v1alpha1.DecisionApproved || d.By != "user:default/pe" || d.Comment != "go" {
		t.Errorf("decision %+v", d)
	}
	if strings.Contains(rec.Body.String(), "ord-a/approve") || !strings.Contains(rec.Body.String(), "user:default/pe") {
		t.Errorf("after the approval:\n%s", rec.Body)
	}
}

// TestApproveTeardownButtons: in TeardownPROpen the page offers the
// teardown's approval (#101) to an approver under a teardown rule, and says
// that approving deletes.
func TestApproveTeardownButtons(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	o := order("ord-t", "user:default/bob", v1alpha1.PhaseTeardownPROpen)
	o.Spec.Rendered.Parameters = &runtime.RawExtension{Raw: []byte(`{"owner":"group:default/platform"}`)}
	o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/bob", Reason: "done"}
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, Delivery: &v1alpha1.DeliveryStatus{
		CommitSHA: "def456", PullRequest: &v1alpha1.PullRequest{Number: 2, URL: "https://github.com/o/r/pull/2", State: "open"},
	}}
	mc := &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "machinery"}, Spec: v1alpha1.ManagementClusterSpec{
		Approval: &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{
			Name: "deletes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionTeardown},
		}}},
	}}
	h, _ := handler(t, a, o, mc)

	claims := iss.Claims("x")
	claims["preferred_username"] = "pe"
	claims[auth.ZitadelRolesClaim] = map[string]any{"backstage-team-platform": map[string]any{}}
	pe := map[string]string{"Authorization": "Bearer " + iss.Sign(t, claims)}
	bob := map[string]string{"X-Forwarded-User": "bob@sthings.example"}

	_, body := get(t, h, "/orders/ui/orders/ord-t", pe)
	if !strings.Contains(body, "Teardown approval") || !strings.Contains(body, "Approve teardown") || !strings.Contains(body, "deleted") {
		t.Fatalf("the approver sees no teardown approval:\n%s", body)
	}
	_, own := get(t, h, "/orders/ui/orders/ord-t", bob)
	if strings.Contains(own, "ord-t/approve") || !strings.Contains(own, "ord-t/reject") {
		t.Errorf("bob asked for the teardown: reject (withdraw) only\n%s", own)
	}
}

// TestApproveChangeButtons: in ChangePROpen the page offers the change's
// approval (#67) to an approver under a change rule.
func TestApproveChangeButtons(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	o := order("ord-c", "user:default/bob", v1alpha1.PhaseChangePROpen)
	o.Spec.Rendered.Parameters = &runtime.RawExtension{Raw: []byte(`{"owner":"group:default/platform"}`)}
	o.Spec.Change = &v1alpha1.ChangeRequest{Attempt: 1, RequestedBy: "user:default/bob", Reason: "more cpu"}
	o.Status.Change = &v1alpha1.ChangeStatus{Attempt: 1, Delivery: &v1alpha1.DeliveryStatus{
		CommitSHA: "def456", PullRequest: &v1alpha1.PullRequest{Number: 3, URL: "https://github.com/o/r/pull/3", State: "open"},
	}}
	mc := &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "machinery"}, Spec: v1alpha1.ManagementClusterSpec{
		Approval: &v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{{
			Name: "changes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange},
		}}},
	}}
	h, _ := handler(t, a, o, mc)

	claims := iss.Claims("x")
	claims["preferred_username"] = "pe"
	claims[auth.ZitadelRolesClaim] = map[string]any{"backstage-team-platform": map[string]any{}}
	pe := map[string]string{"Authorization": "Bearer " + iss.Sign(t, claims)}
	bob := map[string]string{"X-Forwarded-User": "bob@sthings.example"}

	_, body := get(t, h, "/orders/ui/orders/ord-c", pe)
	if !strings.Contains(body, "Change approval") || !strings.Contains(body, "Approve change") || !strings.Contains(body, "Change reason") ||
		!strings.Contains(body, "pull/3") {
		t.Fatalf("the approver sees no change approval:\n%s", body)
	}
	_, own := get(t, h, "/orders/ui/orders/ord-c", bob)
	if strings.Contains(own, "ord-c/approve") || !strings.Contains(own, "ord-c/reject") {
		t.Errorf("bob asked for the change: reject (withdraw) only\n%s", own)
	}
}
