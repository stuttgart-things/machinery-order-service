package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// TestLifetime: the intake takes a lifetime within the cluster's max or
// its default; extend moves the expiry for whoever may see the order (#30).
func TestLifetime(t *testing.T) {
	s := newSetup(t, true)
	ctx := context.Background()
	alice := s.token(t, "alice", "backstage-team-ai-personas")
	carol := s.token(t, "carol", "backstage-team-ai-personas")
	dave := s.token(t, "dave", "backstage-team-other")
	mc := &v1alpha1.ManagementCluster{}
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	mc.Spec.Lifetime = &v1alpha1.Lifetime{
		Default: &metav1.Duration{Duration: 7 * day}, Max: &metav1.Duration{Duration: 30 * day},
		Rules: []v1alpha1.LifetimeRule{{Name: "personas", Groups: []string{"group:default/ai-personas"}, Max: &metav1.Duration{Duration: 14 * day}}},
	}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	order := func(token string, body map[string]any) (int, map[string]any) {
		body["template"], body["managementCluster"] = "native-vm-labda-vsphere", "machinery"
		rec, out := s.do(t, "POST", "/api/v1/orders", token, body)
		return rec.Code, out
	}
	params := map[string]any{"name": "lt", "size": "small", "owner": "group:default/ai-personas"}

	code, out := order(alice, map[string]any{"parameters": params, "lifetime": "15d"})
	if code != 400 || !strings.Contains(out["error"].(string), "maximum of 14d") || out["fields"].(map[string]any)["lifetime"] == nil {
		t.Errorf("over the rule's max: %d %v", code, out)
	}
	if code, out = order(alice, map[string]any{"parameters": params, "lifetime": "soon"}); code != 400 {
		t.Errorf("no duration: %d %v", code, out)
	}
	code, out = order(alice, map[string]any{"parameters": params})
	if code != 201 {
		t.Fatalf("default: %d %v", code, out)
	}
	lt := out["spec"].(map[string]any)["lifetime"].(map[string]any)
	if lt["source"] != "default" || lt["rule"] != "personas" || lt["requested"] != "168h0m0s" || lt["limit"] == nil {
		t.Errorf("lifetime %v", lt)
	}
	id := out["metadata"].(map[string]any)["name"].(string)
	o := &v1alpha1.Order{}
	get := func() {
		if err := s.c.Get(ctx, client.ObjectKey{Namespace: "orders", Name: id}, o); err != nil {
			t.Fatal(err)
		}
	}
	get()
	intake := o.Spec.Lifetime.ExpiresAt.Add(-7 * day)
	if !o.Spec.Lifetime.Limit.Time.Equal(intake.Add(14 * day)) {
		t.Errorf("limit %v, intake %v", o.Spec.Lifetime.Limit, intake)
	}
	path := "/api/v1/orders/" + id + "/extend"
	extend := func(token string, body map[string]any) (int, map[string]any) {
		rec, out := s.do(t, "POST", path, token, body)
		return rec.Code, out
	}
	if code, _ := extend(dave, nil); code != 404 {
		t.Errorf("a stranger: %d", code)
	}
	if code, out := extend(carol, map[string]any{"lifetime": "20d"}); code != 400 || !strings.Contains(out["error"].(string), "at the latest") {
		t.Errorf("past the limit: %d %v", code, out)
	}
	if code, out := extend(carol, map[string]any{"lifetime": "1d"}); code != 400 || !strings.Contains(out["error"].(string), "not after") {
		t.Errorf("shorter: %d %v", code, out)
	}
	// a teammate (owner group) extends by 10 days
	if code, out := extend(carol, map[string]any{"lifetime": "10d"}); code != 200 {
		t.Fatalf("teammate: %d %v", code, out)
	}
	get()
	if x := o.Spec.Lifetime.Extensions; len(x) != 1 || x[0].By != "user:default/carol" || time.Until(o.Spec.Lifetime.ExpiresAt.Time) < 9*day {
		t.Errorf("extensions %+v expires %v", x, o.Spec.Lifetime.ExpiresAt)
	}
	// the default extension (7d from now) is not later now
	if code, out := extend(alice, nil); code != 400 || !strings.Contains(out["error"].(string), "not after") {
		t.Errorf("default: %d %v", code, out)
	}
	// up to the limit with until
	if code, out := extend(alice, map[string]any{"until": o.Spec.Lifetime.Limit.UTC().Format(time.RFC3339)}); code != 200 {
		t.Errorf("until the limit: %d %v", code, out)
	}
	if code, out := extend(alice, nil); code != 400 || !strings.Contains(out["error"].(string), "at its limit") {
		t.Errorf("at the limit: %d %v", code, out)
	}

	// a human's teardown running: no extension; the service's: yes
	get()
	now := metav1.Now()
	o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/alice", RequestedAt: &now}
	if err := s.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	get()
	o.Status.Phase = v1alpha1.PhaseTeardownPROpen
	if err := s.c.Status().Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	if code, out := extend(alice, map[string]any{"lifetime": "1d"}); code != 409 || !strings.Contains(out["error"].(string), "teardown of the order is running") {
		t.Errorf("human teardown: %d %v", code, out)
	}

	// a rule for one parameter value: only orders that have it
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Lifetime.Rules = []v1alpha1.LifetimeRule{{Name: "small", Parameters: map[string]string{"size": "small"}, Default: &metav1.Duration{Duration: 2 * day}}}
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	for size, want := range map[string][2]any{"small": {"small", "48h0m0s"}, "medium": {nil, "168h0m0s"}} {
		code, out = order(alice, map[string]any{"parameters": map[string]any{"name": "lt-" + size, "size": size, "owner": "group:default/ai-personas"}})
		if code != 201 {
			t.Fatalf("%s: %d %v", size, code, out)
		}
		if lt := out["spec"].(map[string]any)["lifetime"].(map[string]any); lt["rule"] != want[0] || lt["requested"] != want[1] {
			t.Errorf("%s: lifetime %v, want %v", size, lt, want)
		}
	}

	// without a policy and a lifetime: no expiry, nothing to extend
	if err := s.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.Lifetime = nil
	if err := s.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}
	params["name"] = "lt2"
	code, out = order(alice, map[string]any{"parameters": params})
	if code != 201 || out["spec"].(map[string]any)["lifetime"] != nil {
		t.Fatalf("no policy: %d %v", code, out)
	}
	id2 := out["metadata"].(map[string]any)["name"].(string)
	if rec, out := s.do(t, "POST", "/api/v1/orders/"+id2+"/extend", alice, nil); rec.Code != 409 || !strings.Contains(out["error"].(string), "no lifetime") {
		t.Errorf("no lifetime: %d %v", rec.Code, out)
	}
	// without a max any lifetime goes
	params["name"] = "lt3"
	if code, out = order(alice, map[string]any{"parameters": params, "lifetime": "400d"}); code != 201 {
		t.Errorf("no max: %d %v", code, out)
	}
}
