package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/auth/authtest"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
	"github.com/stuttgart-things/machinery-order-service/internal/web"
)

func order(name, user string, phase v1alpha1.Phase) *v1alpha1.Order {
	return &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "orders"},
		Spec: v1alpha1.OrderSpec{
			Template: "native-vm-labda-vsphere", RequestedBy: user,
			Placement: v1alpha1.Placement{ManagementCluster: "machinery"},
			Rendered:  &v1alpha1.Rendered{Files: []v1alpha1.RenderedFile{{Path: "clusters/x/demo.yaml", Content: "kind: NativeVsphereVM\n"}}},
		},
		Status: v1alpha1.OrderStatus{
			Phase:    phase,
			Delivery: &v1alpha1.DeliveryStatus{PullRequest: &v1alpha1.PullRequest{Number: 7, URL: "https://github.com/stuttgart-things/stuttgart-things/pull/7", State: "open"}},
			Live:     &v1alpha1.LiveStatus{Found: true, Ready: phase == v1alpha1.PhaseReady, Address: "10.0.0.9"},
			History:  []v1alpha1.PhaseTransition{{Phase: v1alpha1.PhaseOrdered, Time: metav1.Now()}, {Phase: phase, Time: metav1.Now()}},
		},
	}
}

func handler(t *testing.T, a *auth.Authenticator, objs ...client.Object) (http.Handler, client.Client) {
	t.Helper()
	return handlerWithGit(t, a, nil, objs...)
}

// handlerWithGit is handler with repository access (dismiss).
func handlerWithGit(t *testing.T, a *auth.Authenticator, git api.Git, objs ...client.Object) (http.Handler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Order{}, &v1alpha1.Message{}).WithObjects(objs...).Build()
	srv := &api.Server{Client: c, Namespace: "orders", Hub: api.NewHub(), BasePath: "/orders", Auth: a}
	if git != nil {
		srv.Git = git
	}
	srv.Extra = (&web.UI{API: srv, BasePath: "/orders"}).Register
	return srv.Handler(), c
}

func get(t *testing.T, h http.Handler, path string, hdr map[string]string) (int, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

// absolute finds URLs that start with "/" in href/src/hx-*/EventSource/ajax:
// behind sthings-portal they would leave BASE_PATH.
var absolute = regexp.MustCompile(`(?:href|src|hx-get|hx-post|action)="/|EventSource\('/|ajax\('GET', '/`)

func TestPagesUnderBasePath(t *testing.T) {
	h, _ := handler(t, nil, order("ord-a", "user:default/alice", v1alpha1.PhasePROpen), order("ord-b", "user:default/bob", v1alpha1.PhaseReady))
	for _, p := range []string{"/orders/ui/", "/orders/ui/orders/ord-a", "/orders/ui/orders/ord-b", "/orders/ui/rows", "/orders/ui/orders/ord-a/body"} {
		code, body := get(t, h, p, nil)
		if code != 200 {
			t.Errorf("%s: %d", p, code)
			continue
		}
		if m := absolute.FindString(strings.Replace(body, `<base href="/orders/">`, "", 1)); m != "" {
			t.Errorf("%s: absolute URL %q", p, m)
		}
		if strings.Contains(body, "<html") && !strings.Contains(body, `<base href="/orders/">`) {
			t.Errorf("%s: no base href", p)
		}
	}
	_, list := get(t, h, "/orders/ui/", nil)
	for _, want := range []string{"ord-a", "ord-b", "pull/7", "10.0.0.9", "PROpen", "Ready"} {
		if !strings.Contains(list, want) {
			t.Errorf("list misses %q", want)
		}
	}
	_, a := get(t, h, "/orders/ui/orders/ord-a", nil)
	if !strings.Contains(a, "Cancel order") || !strings.Contains(a, "clusters/x/demo.yaml") {
		t.Error("detail of an open order: no cancel button or no files")
	}
	_, b := get(t, h, "/orders/ui/orders/ord-b", nil)
	if strings.Contains(b, "Cancel order") {
		t.Error("a Ready order offers Cancel")
	}
	if !strings.Contains(b, "Tear down") || !strings.Contains(b, `hx-post="ui/orders/ord-b/teardown"`) {
		t.Error("a Ready order offers no teardown")
	}
	if strings.Contains(a, `ui/orders/ord-a/teardown`) {
		t.Error("an open order offers a teardown")
	}
	if code, _ := get(t, h, "/orders/ui/static/htmx.min.js", nil); code != 200 {
		t.Errorf("htmx: %d", code)
	}
	if _, portal := get(t, h, "/orders/ui/", map[string]string{"X-Forwarded-Prefix": "/orders"}); !strings.Contains(portal, "homerun2-tokens.css") {
		t.Error("no portal tokens behind the portal")
	}
	if code, _ := get(t, h, "/orders/ui/orders/nope", nil); code != 404 {
		t.Errorf("missing order: %d", code)
	}
}

func TestForwardedUserAndCancel(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	h, c := handler(t, a, order("ord-a", "user:default/alice", v1alpha1.PhasePROpen), order("ord-b", "user:default/bob", v1alpha1.PhasePROpen))

	if code, _ := get(t, h, "/orders/ui/", nil); code != 401 {
		t.Errorf("no login: %d", code)
	}
	alice := map[string]string{"X-Forwarded-User": "alice@sthings.example"}
	_, list := get(t, h, "/orders/ui/", alice)
	if !strings.Contains(list, "ord-a") || strings.Contains(list, "ord-b") {
		t.Error("my orders shows someone else's order")
	}
	_, other := get(t, h, "/orders/ui/orders/ord-b", alice)
	if strings.Contains(other, "Cancel order") {
		t.Error("alice may cancel bob's order")
	}
	// The API ignores the forwarded user.
	if code, _ := get(t, h, "/orders/api/v1/orders", alice); code != 401 {
		t.Errorf("API with a forwarded user: %d", code)
	}

	o := &v1alpha1.Order{}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, o)
	form := url.Values{"resourceVersion": {o.ResourceVersion}}
	req := httptest.NewRequest("POST", "/orders/ui/orders/ord-a/cancel", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-User", "alice@sthings.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, o)
	if !o.Spec.Cancel {
		t.Error("not cancelled")
	}
}

func TestDeletedOrderShowsGone(t *testing.T) {
	o := order("ord-g", "user:default/alice", v1alpha1.PhaseDeleted)
	seen := metav1.NewTime(metav1.Now().Add(-time.Hour))
	o.Status.Live = &v1alpha1.LiveStatus{Found: false, Address: "10.0.0.9", LastSeenAt: &seen}
	h, _ := handler(t, nil, o)
	for _, p := range []string{"/orders/ui/", "/orders/ui/orders/ord-g"} {
		code, body := get(t, h, p, nil)
		if code != 200 || !strings.Contains(body, ">gone<") || !strings.Contains(body, "10.0.0.9") || strings.Contains(body, "not seen") {
			t.Errorf("%s: %d\n%s", p, code, body)
		}
	}
	if _, d := get(t, h, "/orders/ui/orders/ord-g", nil); !strings.Contains(d, "last seen "+seen.UTC().Format(time.DateTime)) || !strings.Contains(d, "<strong>Deleted</strong>") {
		t.Error("detail: no last seen or no Deleted in the timeline")
	}
}

// The portal fetches the manifest without a login; the fragment is the
// caller's orders, with the prefix on every URL (no <base href> on the
// portal's overview).
func TestPortalFragment(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	mine := order("ord-a", "user:default/alice", v1alpha1.PhaseBuilding)
	mine.Spec.Parameters = &runtime.RawExtension{Raw: []byte(`{"name":"vm-<alice>"}`)}
	h, _ := handler(t, a, mine,
		order("ord-b", "user:default/alice", v1alpha1.PhaseReady),
		order("ord-c", "user:default/alice", v1alpha1.PhaseFailed),
		order("ord-d", "user:default/bob", v1alpha1.PhaseReady))

	code, m := get(t, h, "/orders/ui/manifest.json", nil)
	if code != 200 || !strings.Contains(m, `"url":"/orders/ui/fragment/orders"`) || !strings.Contains(m, `"title":"Orders"`) {
		t.Errorf("manifest: %d %s", code, m)
	}

	if code, f := get(t, h, "/orders/ui/fragment/orders", nil); code != 200 || !strings.Contains(f, "Sign in") || strings.Contains(f, "ord-") {
		t.Errorf("fragment without login: %d %s", code, f)
	}

	code, f := get(t, h, "/orders/ui/fragment/orders", map[string]string{"X-Forwarded-User": "alice@sthings.example"})
	if code != 200 {
		t.Fatalf("fragment: %d", code)
	}
	for _, want := range []string{
		"1 open · 1 ready · 1 failed",
		`href="/orders/ui/orders/ord-a"`, "vm-&lt;alice&gt;", "hr-sev-info", "hr-sev-success", "hr-sev-error",
		`href="/orders/ui/"`,
	} {
		if !strings.Contains(f, want) {
			t.Errorf("fragment misses %q:\n%s", want, f)
		}
	}
	if strings.Contains(f, "ord-d") || strings.Contains(f, "<html") || strings.Contains(f, "<script") {
		t.Errorf("fragment: someone else's order or a full page:\n%s", f)
	}
	for _, href := range regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(f, -1) {
		if !strings.HasPrefix(href[1], "/orders/") {
			t.Errorf("fragment URL without the prefix: %s", href[1])
		}
	}
}

func TestTeardownButton(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	h, c := handler(t, a, order("ord-a", "user:default/alice", v1alpha1.PhaseReady), order("ord-b", "user:default/bob", v1alpha1.PhaseReady))
	alice := map[string]string{"X-Forwarded-User": "alice@sthings.example"}
	if _, other := get(t, h, "/orders/ui/orders/ord-b", alice); strings.Contains(other, "teardown") {
		t.Error("alice may tear down bob's order")
	}
	o := &v1alpha1.Order{}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, o)
	form := url.Values{"resourceVersion": {o.ResourceVersion}, "reason": {"no longer needed"}}
	req := httptest.NewRequest("POST", "/orders/ui/orders/ord-a/teardown", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-User", "alice@sthings.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("teardown: %d %s", rec.Code, rec.Body)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a"}, o)
	if td := o.Spec.Teardown; td == nil || td.Reason != "no longer needed" || td.AutoMerge != nil || td.RequestedBy != "user:default/alice" {
		t.Errorf("spec.teardown %+v", td)
	}
	if strings.Contains(rec.Body.String(), `ui/orders/ord-a/teardown`) {
		t.Error("the button is still there while the teardown runs")
	}
	if !strings.Contains(rec.Body.String(), "TeardownPROpen") {
		t.Error("the timeline shows no teardown")
	}
}

// owned is an order whose rendered parameters name an owner group.
func owned(name, user, owner string, created time.Time) *v1alpha1.Order {
	o := order(name, user, v1alpha1.PhaseReady)
	o.CreationTimestamp = metav1.NewTime(created)
	o.Spec.Rendered.Parameters = &runtime.RawExtension{Raw: []byte(`{"owner":"` + owner + `"}`)}
	return o
}

func TestAllOrdersByGroup(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile,
		TrustForwardedUser: true, AdminRoles: []string{"portal-admin"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	persona := order("ord-persona", "user:default/persona-developer", v1alpha1.PhaseReady)
	persona.CreationTimestamp = metav1.NewTime(now.Add(-1 * time.Minute))
	persona.Spec.RequestedByGroups = []string{"group:default/ai-personas", "group:default/guests"}
	old := order("ord-nogroup", "user:default/carol", v1alpha1.PhaseDeleted) // before requestedByGroups
	old.CreationTimestamp = metav1.NewTime(now.Add(-3 * time.Hour))
	h, _ := handler(t, a,
		owned("ord-ops", "user:default/bob", "group:default/ops", now.Add(-2*time.Hour)),
		owned("ord-platform", "user:default/alice", "group:default/platform-team", now.Add(-30*time.Minute)),
		persona, old)

	// Admin: every order, with orderer and group columns.
	admin := map[string]string{"X-Forwarded-User": "alice@sthings.example", "X-Forwarded-Groups": "portal-admin"}
	_, mine := get(t, h, "/orders/ui/", admin)
	if !strings.Contains(mine, "ord-platform") || strings.Contains(mine, "ord-persona") {
		t.Error("my orders: want only alice's")
	}
	_, all := get(t, h, "/orders/ui/?scope=all", admin)
	for _, want := range []string{"ord-ops", "ord-platform", "ord-persona", "ord-nogroup", "Every order (admin)",
		"<th>Requested by</th><th>Group</th>", `<code title="owner group:default/ops">ops</code>`,
		`title="no owner: the orderer's groups group:default/ai-personas, group:default/guests">ai-personas, guests</span>`,
		`<option value="group:default/ai-personas">`, `EventSource('ui/events?scope=all')`} {
		if !strings.Contains(all, want) {
			t.Errorf("all orders lacks %q", want)
		}
	}
	if m := absolute.FindString(strings.Replace(all, `<base href="/orders/">`, "", 1)); m != "" {
		t.Errorf("absolute URL in the all-orders page: %q", m)
	}

	// One group: the owner or one of the orderer's groups.
	_, one := get(t, h, "/orders/ui/?scope=all&group="+url.QueryEscape("group:default/ai-personas"), admin)
	if !strings.Contains(one, "ord-persona") || strings.Contains(one, "ord-ops") || strings.Contains(one, "ord-platform") {
		t.Error("group filter ai-personas")
	}
	if !strings.Contains(one, `<option value="group:default/ops">`) {
		t.Error("the group filter should still offer the other groups")
	}
	_, none := get(t, h, "/orders/ui/?scope=all&group=-", admin)
	if !strings.Contains(none, "ord-nogroup") || strings.Contains(none, "ord-persona") {
		t.Error("group filter: no group")
	}

	// Sorted by group: headers in order, orders without a group last.
	_, by := get(t, h, "/orders/ui/?scope=all&sort=group", admin)
	idx := func(s string) int { return strings.Index(by, s) }
	heads := []string{`data-group-head="group:default/ai-personas, group:default/guests"`, `data-group-head="group:default/ops"`,
		`data-group-head="group:default/platform-team"`, `data-group-head=""`}
	for i, hd := range heads {
		if idx(hd) < 0 {
			t.Fatalf("missing group header %s", hd)
		}
		if i > 0 && idx(heads[i-1]) > idx(hd) {
			t.Errorf("group %s before %s", hd, heads[i-1])
		}
	}
	if idx(heads[1]) >= idx("ord-ops") || idx("ord-ops") >= idx(heads[2]) {
		t.Error("ord-ops not under its group")
	}
	// html/template writes & in a JS string as &, which the browser reads as &.
	if !strings.Contains(by, "EventSource('ui/events?scope=all\\u0026sort=group')") {
		t.Errorf("events URL does not keep the view: %s", regexp.MustCompile(`EventSource\([^)]*\)`).FindString(by))
	}

	// Not an admin: own orders and the teams' (owner), not the persona's.
	// backstage-platform maps to group:default/platform-team; it is no admin
	// role here (AdminRoles: portal-admin).
	bob := map[string]string{"X-Forwarded-User": "bob@sthings.example", "X-Forwarded-Groups": "backstage-platform"}
	_, bobs := get(t, h, "/orders/ui/?scope=all", bob)
	if !strings.Contains(bobs, "ord-ops") || !strings.Contains(bobs, "ord-platform") || strings.Contains(bobs, "ord-persona") ||
		!strings.Contains(bobs, "Yours and your teams") || !strings.Contains(bobs, "All I may see") {
		t.Error("non-admin all view: want own + team-owned only")
	}

	// A team role named like an explicit role group gives no group (as in
	// sthings-backstage): it does not open the platform team's orders.
	dave := map[string]string{"X-Forwarded-User": "dave@sthings.example", "X-Forwarded-Groups": "backstage-team-platform-team"}
	_, daves := get(t, h, "/orders/ui/?scope=all", dave)
	if strings.Contains(daves, "ord-platform") {
		t.Error("backstage-team-platform-team opened the platform team's orders")
	}
}

// #27: the detail shows the auto-merge rule and when the order runs out.
func TestDetailShowsExpiry(t *testing.T) {
	o := order("ord-x", "user:default/alice", v1alpha1.PhaseReady)
	exp := metav1.NewTime(time.Date(2026, 11, 24, 13, 0, 0, 0, time.UTC))
	o.Spec.AutoMerge = &v1alpha1.OrderAutoMerge{Rule: "persona-test-vms", ExpiresAt: &exp}
	h, _ := handler(t, nil, o)
	code, body := get(t, h, "/orders/ui/orders/ord-x", nil)
	if code != 200 || !strings.Contains(body, "<code>persona-test-vms</code>") || !strings.Contains(body, "2026-11-24 13:00:00 UTC") {
		t.Errorf("%d\n%s", code, body)
	}
}

func TestDismissButton(t *testing.T) {
	phases := []v1alpha1.Phase{
		v1alpha1.PhaseOrdered, v1alpha1.PhasePlaced, v1alpha1.PhasePROpen, v1alpha1.PhaseMerged,
		v1alpha1.PhaseApplied, v1alpha1.PhaseRecovered, v1alpha1.PhaseBuilding, v1alpha1.PhaseReady,
		v1alpha1.PhaseTeardownPROpen, v1alpha1.PhaseTearingDown, v1alpha1.PhaseDeleted,
		v1alpha1.PhaseCancelled, v1alpha1.PhaseFailed, v1alpha1.PhaseDismissed,
	}
	var objs []client.Object
	for _, p := range phases {
		objs = append(objs, order("ord-"+strings.ToLower(string(p)), "user:default/sthings", p))
	}
	fakeGit := githubfake.New("stuttgart-things", "stuttgart-things", map[string]string{"clusters/x/demo.yaml": "kind: NativeVsphereVM\n"})
	t.Cleanup(fakeGit.Close)
	gh, err := delivery.New(fakeGit.URL, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	objs = append(objs, &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "machinery"}})
	noGit, _ := handler(t, nil, objs...)
	if _, body := get(t, noGit, "/orders/ui/orders/ord-failed", nil); strings.Contains(body, "/dismiss") {
		t.Error("dismiss offered without repository access")
	}
	h, _ := handlerWithGit(t, nil, gh, objs...)
	for _, p := range phases {
		id := "ord-" + strings.ToLower(string(p))
		code, body := get(t, h, "/orders/ui/orders/"+id, nil)
		if code != 200 {
			t.Fatalf("%s: %d", p, code)
		}
		shown := strings.Contains(body, `hx-post="ui/orders/`+id+`/dismiss"`)
		if want := p == v1alpha1.PhaseFailed || p == v1alpha1.PhaseCancelled; shown != want {
			t.Errorf("%s: dismiss button shown %v, want %v", p, shown, want)
		}
		if m := absolute.FindString(strings.Replace(body, `<base href="/orders/">`, "", 1)); m != "" {
			t.Errorf("%s: absolute URL %q", p, m)
		}
	}
	if _, body := get(t, h, "/orders/ui/orders/ord-dismissed", nil); !strings.Contains(body, `<span class="pill muted">Dismissed</span>`) {
		t.Error("Dismissed has no neutral badge")
	}

	// The lists leave Dismissed out.
	for _, path := range []string{"/orders/ui/", "/orders/ui/?scope=all", "/orders/ui/rows"} {
		_, body := get(t, h, path, nil)
		if strings.Contains(body, "ord-dismissed") || !strings.Contains(body, "ord-failed") {
			t.Errorf("%s shows Dismissed or hides Failed", path)
		}
	}

	// A refusal shows its reason (here: the order's file is on the base
	// branch, without an order-id).
	req := httptest.NewRequest("POST", "/orders/ui/orders/ord-failed/dismiss", strings.NewReader(url.Values{"reason": {"gone"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `<p class="error">dismiss refused, still there: file clusters/x/demo.yaml on main</p>`) {
		t.Errorf("refusal: %d %s", rec.Code, rec.Body)
	}
}

// TestActionFormsShowRefusals: cancel, teardown and dismiss put a refusal
// (4xx/5xx, <p class="error">) into the form's .result; htmx 2 would
// otherwise drop the answer and the click looks like it did nothing (#52).
func TestActionFormsShowRefusals(t *testing.T) {
	h, _ := handler(t, nil, order("ord-open", "alice", v1alpha1.PhasePROpen), order("ord-ready", "alice", v1alpha1.PhaseReady))

	// form is the <form> of one action in a detail page.
	form := func(body, id, action string) string {
		i := strings.Index(body, `hx-post="ui/orders/`+id+`/`+action+`"`)
		if i < 0 {
			return ""
		}
		end := strings.Index(body[i:], "</form>")
		if end < 0 {
			return ""
		}
		return body[i : i+end]
	}
	// the attribute exactly as htmx must see it (html/template leaves it alone)
	const swap = `hx-on::before-swap="if (event.detail.xhr.status >= 400) { event.detail.shouldSwap = true; event.detail.isError = false; event.detail.target = this.querySelector('.result'); }"`
	for _, tc := range []struct{ id, action string }{{"ord-open", "cancel"}, {"ord-ready", "teardown"}} {
		_, body := get(t, h, "/orders/ui/orders/"+tc.id, nil)
		f := form(body, tc.id, tc.action)
		if f == "" {
			t.Fatalf("%s: no %s form", tc.id, tc.action)
		}
		if !strings.Contains(f, swap) || !strings.Contains(f, `<div class="result"></div>`) {
			t.Errorf("%s form does not show refusals:\n%s", tc.action, f)
		}
	}

	post := func(path string, v url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// Cancel after the merge is refused with the reason.
	if rec := post("/orders/ui/orders/ord-ready/cancel", nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `<p class="error">the order is merged: cancelling is not possible`) {
		t.Errorf("cancel refusal: %d %s", rec.Code, rec.Body)
	}
	// A teardown of an order that changed since it was read is refused.
	if rec := post("/orders/ui/orders/ord-ready/teardown", url.Values{"resourceVersion": {"1"}}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `<p class="error">the order changed since it was read`) {
		t.Errorf("teardown refusal: %d %s", rec.Code, rec.Body)
	}
}

// TestTimelineOwnerNote (#50): an owner taken from the XR is a note within
// the phase: the phase step keeps its own time and message, the note shows
// under it, and the timeline gets no extra step.
func TestTimelineOwnerNote(t *testing.T) {
	o := order("ord-n", "user:default/alice", v1alpha1.PhaseReady)
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseOrdered, Time: metav1.Now()},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "NativeVsphereVM demo-vm is Ready"},
		{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "owner taken from the XR: group:default/team-a"},
	}
	o.Status.Owner = "group:default/team-a"
	h, _ := handler(t, nil, o)
	_, d := get(t, h, "/orders/ui/orders/ord-n", nil)
	if !strings.Contains(d, "<small>NativeVsphereVM demo-vm is Ready</small>") ||
		!strings.Contains(d, `owner taken from the XR: group:default/team-a</small>`) || !strings.Contains(d, `class="note"`) {
		t.Errorf("detail timeline:\n%s", d)
	}
	if n := strings.Count(d, "<strong>Ready</strong>"); n != 1 {
		t.Errorf("Ready steps: %d", n)
	}
}

// TestTimelineSkippedPhase: a phase the order went past in one step (Applied
// straight to Ready, the XR Ready when first seen) is shown like done with a
// note, not as still to come; phases after the current one stay todo, and an
// order that ended off the path skips nothing.
func TestTimelineSkippedPhase(t *testing.T) {
	happy := []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseOrdered, Time: metav1.Now()},
		{Phase: v1alpha1.PhasePlaced, Time: metav1.Now()},
		{Phase: v1alpha1.PhasePROpen, Time: metav1.Now()},
		{Phase: v1alpha1.PhaseMerged, Time: metav1.Now()},
		{Phase: v1alpha1.PhaseApplied, Time: metav1.Now()},
	}
	ready := order("ord-s", "user:default/alice", v1alpha1.PhaseReady)
	ready.Status.History = append(slices.Clone(happy), v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseReady, Time: metav1.Now(), Message: "ManagedNamespace demo is Ready"})
	building := order("ord-b", "user:default/alice", v1alpha1.PhaseBuilding)
	building.Status.History = append(slices.Clone(happy), v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseBuilding, Time: metav1.Now()})
	failed := order("ord-f", "user:default/alice", v1alpha1.PhaseFailed)
	failed.Status.History = []v1alpha1.PhaseTransition{{Phase: v1alpha1.PhaseOrdered, Time: metav1.Now()}, {Phase: v1alpha1.PhaseFailed, Time: metav1.Now()}}
	h, _ := handler(t, nil, ready, building, failed)

	_, d := get(t, h, "/orders/ui/orders/ord-s", nil)
	if !strings.Contains(d, `<li class="skipped"><strong>Building</strong>`) || !strings.Contains(d, "the XR was already Ready when the service first saw it") ||
		!strings.Contains(d, `<li class="done"><strong>Applied</strong>`) || !strings.Contains(d, `<li class="current"><strong>Ready</strong>`) {
		t.Errorf("ready order timeline:\n%s", d)
	}
	_, d = get(t, h, "/orders/ui/orders/ord-b", nil)
	if strings.Contains(d, `class="skipped"`) || !strings.Contains(d, `<li class="todo"><strong>Ready</strong>`) {
		t.Errorf("building order timeline:\n%s", d)
	}
	_, d = get(t, h, "/orders/ui/orders/ord-f", nil)
	if strings.Contains(d, `class="skipped"`) {
		t.Errorf("failed order timeline:\n%s", d)
	}
}

func TestDetailShowsUsage(t *testing.T) {
	o := order("ord-u", "user:default/alice", v1alpha1.PhaseReady)
	o.Status.Usage = &v1alpha1.UsageStatus{Text: "Log in: `kubectl oidc-login` <script>", Error: "bad template"}
	h, _ := handler(t, nil, o)
	code, body := get(t, h, "/orders/ui/orders/ord-u", nil)
	// written before status.usage.parts: the text, as Markdown
	if code != 200 || !strings.Contains(body, "<h2>How to use</h2>") ||
		!strings.Contains(body, `<div class="card usage"><p>Log in: <code>kubectl oidc-login</code> &lt;script&gt;</p>`) ||
		!strings.Contains(body, "could not be rendered in full: bad template") {
		t.Errorf("%d\n%s", code, body)
	}
	if _, body := get(t, h, "/orders/ui/orders/ord-u/body", nil); !strings.Contains(body, "How to use") {
		t.Error("the live-updated body has no usage")
	}
}

// The parts: the template part first and open, the cluster part folded,
// the runtime part left to the order card; links leave in a new tab, raw
// HTML and javascript: links do not get through.
func TestDetailShowsUsageParts(t *testing.T) {
	o := order("ord-u", "user:default/alice", v1alpha1.PhaseReady)
	o.Status.Usage = &v1alpha1.UsageStatus{Text: "joined", Parts: []v1alpha1.UsagePart{
		{Kind: "template", Title: "MinioBucket dev-mcfly", Text: "Keys: ask **group** <owner> [evil](javascript:alert(1))"},
		{Kind: "cluster", Title: "Access to machinery-labul", Text: "- [Headlamp](https://headlamp.example.com)"},
		{Kind: "runtime", Title: "Status", Text: "RUNTIME-PART"},
		{Kind: "cluster", Audience: "platform", Title: "ManagementCluster machinery-labul", Text: "Headlamp **here**"},
	}}
	h, _ := handler(t, nil, o)
	_, body := get(t, h, "/orders/ui/orders/ord-u/body", nil)
	// #81: platform parts folded at the end (auth off: everyone sees them)
	if pl := strings.Index(body, `<details class="card usage" data-kind="platform" id="usage-platform"><summary><h3>Platform details</h3></summary><h4>ManagementCluster machinery-labul</h4><p>Headlamp <strong>here</strong></p>`); pl < 0 || pl < strings.Index(body, `id="usage-cluster"`) {
		t.Errorf("platform details missing or not last:\n%s", body)
	}
	tmpl := strings.Index(body, `data-kind="template"><h3>MinioBucket dev-mcfly</h3>`)
	cl := strings.Index(body, `<details class="card usage" data-kind="cluster" id="usage-cluster"><summary><h3>Access to machinery-labul</h3></summary>`)
	if tmpl < 0 || cl < 0 || tmpl > cl {
		t.Errorf("template part not first, or cluster part not folded:\n%s", body)
	}
	for _, want := range []string{
		"<strong>group</strong> &lt;owner&gt;",
		`<a href="https://headlamp.example.com" target="_blank" rel="noopener noreferrer">Headlamp</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"RUNTIME-PART", "joined", "javascript:", "<owner>"} {
		if strings.Contains(body, not) {
			t.Errorf("%q in the body:\n%s", not, body)
		}
	}

	// no template part (an order from before claim-machinery-api v0.50.0):
	// the cluster part is open
	o.Status.Usage.Parts = o.Status.Usage.Parts[1:3]
	h, _ = handler(t, nil, o)
	if _, body := get(t, h, "/orders/ui/orders/ord-u/body", nil); !strings.Contains(body, `id="usage-cluster" open>`) {
		t.Errorf("cluster part folded without a template part:\n%s", body)
	}

	// only the runtime part: nothing the card does not show already
	o.Status.Usage.Parts = o.Status.Usage.Parts[1:]
	h, _ = handler(t, nil, o)
	if _, body := get(t, h, "/orders/ui/orders/ord-u/body", nil); strings.Contains(body, "How to use") {
		t.Errorf("an empty How to use:\n%s", body)
	}
}

// #73: the inbox lists the messages, marks one read in place, links the
// order with relative URLs; the list's nav shows the unread count.
func TestInbox(t *testing.T) {
	msg := &v1alpha1.Message{
		ObjectMeta: metav1.ObjectMeta{Name: "ord-a-2", Namespace: "orders"},
		Spec: v1alpha1.MessageSpec{
			OrderID: "ord-a", Recipient: "user:default/alice", Phase: v1alpha1.PhasePROpen,
			Title: "Order ord-a: pull request open", Text: "please review <b>", Severity: "info",
			URL: "https://github.com/o/r/pull/7", Time: metav1.Now(),
		},
	}
	h, c := handler(t, nil, order("ord-a", "user:default/alice", v1alpha1.PhasePROpen), msg)
	code, body := get(t, h, "/orders/ui/inbox", nil)
	if code != 200 || !strings.Contains(body, `<tr id="msg-ord-a-2" class="unread">`) || !strings.Contains(body, "please review &lt;b&gt;") ||
		!strings.Contains(body, `href="ui/orders/ord-a"`) || !strings.Contains(body, `hx-post="ui/inbox/ord-a-2/read"`) || !strings.Contains(body, "1 unread") {
		t.Fatalf("%d\n%s", code, body)
	}
	if m := absolute.FindString(strings.Replace(body, `<base href="/orders/">`, "", 1)); m != "" {
		t.Errorf("absolute URL %q", m)
	}
	if _, list := get(t, h, "/orders/ui/", nil); !strings.Contains(list, `<a href="ui/inbox">Inbox (1)</a>`) {
		t.Errorf("no unread count in the nav:\n%s", list)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/orders/ui/inbox/ord-a-2/read", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<tr id="msg-ord-a-2" class="">`) || strings.Contains(rec.Body.String(), "Mark read") {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	m := &v1alpha1.Message{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-a-2"}, m); err != nil || !slices.Contains(m.Status.ReadBy, "anonymous") {
		t.Fatalf("readBy %v %v", m.Status.ReadBy, err)
	}
	if _, rows := get(t, h, "/orders/ui/inbox/rows?view=mine", nil); !strings.Contains(rows, `<span class="muted">read</span>`) {
		t.Errorf("rows:\n%s", rows)
	}
}

// TestExtendButton: an order with a lifetime shows it and can be extended
// by whoever may see it (#30).
func TestExtendButton(t *testing.T) {
	iss := authtest.NewIssuer(t)
	a, err := auth.New(auth.Config{Issuer: iss.URL(), Audiences: []string{"x"}, CAFile: iss.CAFile, TrustForwardedUser: true})
	if err != nil {
		t.Fatal(err)
	}
	o := order("ord-l", "user:default/alice", v1alpha1.PhaseReady)
	now := time.Now().Truncate(time.Second)
	limit := metav1.NewTime(now.Add(30 * 24 * time.Hour))
	o.Spec.Lifetime = &v1alpha1.OrderLifetime{
		Requested: metav1.Duration{Duration: 7 * 24 * time.Hour}, Source: "default",
		ExpiresAt: metav1.NewTime(now.Add(2 * 24 * time.Hour)), Limit: &limit,
	}
	h, c := handler(t, a, o, order("ord-n", "user:default/alice", v1alpha1.PhaseReady))
	alice := map[string]string{"X-Forwarded-User": "alice@sthings.example"}
	_, body := get(t, h, "/orders/ui/orders/ord-l", alice)
	for _, want := range []string{"<dt>Lifetime</dt><dd>7d", "the cluster's default", "<dt>Expires</dt>", "in 1d23h", `ui/orders/ord-l/extend`, "Empty: by 7d"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
	if _, other := get(t, h, "/orders/ui/orders/ord-n", alice); strings.Contains(other, "/extend") {
		t.Error("an order without a lifetime offers an extension")
	}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-l"}, o)
	form := url.Values{"resourceVersion": {o.ResourceVersion}, "lifetime": {"10d"}}
	req := httptest.NewRequest("POST", "/orders/ui/orders/ord-l/extend", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-User", "alice@sthings.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("extend: %d %s", rec.Code, rec.Body)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "orders", Name: "ord-l"}, o)
	if x := o.Spec.Lifetime.Extensions; len(x) != 1 || x[0].By != "user:default/alice" {
		t.Errorf("extensions %+v", x)
	}
	if !strings.Contains(rec.Body.String(), "extended 1&times;") {
		t.Errorf("body after the extension:\n%s", rec.Body)
	}
}

// TestTimelineWithdrawnTeardown (#117): Ready, an expiry teardown, then
// back to Ready after an extension. The first Ready keeps its time, the
// withdrawn teardown adds no TeardownPROpen step, and the history lists
// every entry in the order it happened.
func TestTimelineWithdrawnTeardown(t *testing.T) {
	at := func(m int) metav1.Time { return metav1.NewTime(time.Date(2026, 12, 20, 19, m, 0, 0, time.UTC)) }
	o := order("ord-w", "user:default/alice", v1alpha1.PhaseReady)
	o.Spec.Teardown = &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "service:machinery-order-service"}
	o.Status.Teardown = &v1alpha1.TeardownStatus{Attempt: 1, Outcome: v1alpha1.TeardownWithdrawn}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseOrdered, Time: at(10)},
		{Phase: v1alpha1.PhaseReady, Time: at(27), Message: "NativeProxmoxVM demo is Ready"},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: at(38), Message: "teardown pull request"},
		{Phase: v1alpha1.PhaseReady, Time: at(50), Message: "teardown withdrawn: the lifetime was extended", Event: v1alpha1.EventExpiryWithdrawn},
	}
	h, _ := handler(t, nil, o)
	_, d := get(t, h, "/orders/ui/orders/ord-w", nil)
	if !strings.Contains(d, `<li class="current"><strong>Ready</strong><small>2026-12-20 19:27:00</small><small>NativeProxmoxVM demo is Ready</small><small class="note">2026-12-20 19:50:00 teardown withdrawn`) {
		t.Errorf("Ready step:\n%s", d)
	}
	if strings.Contains(d, "<strong>TeardownPROpen</strong>") {
		t.Errorf("withdrawn teardown on the path:\n%s", d)
	}
	i27, i38, i50 := strings.Index(d, "<td>2026-12-20 19:27:00</td>"), strings.Index(d, "<td>2026-12-20 19:38:00</td>"), strings.Index(d, "<td>2026-12-20 19:50:00</td><td>Ready</td><td>ExpiryWithdrawn</td>")
	if i27 < 0 || i38 < i27 || i50 < i38 {
		t.Errorf("history order %d %d %d:\n%s", i27, i38, i50, d)
	}
}
