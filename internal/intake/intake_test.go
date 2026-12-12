package intake_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

func order(t *testing.T, params map[string]any) *v1alpha1.Order {
	t.Helper()
	raw, err := intake.Encode(params)
	if err != nil {
		t.Fatal(err)
	}
	return &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: "ord-0123456789ab"},
		Spec: v1alpha1.OrderSpec{
			Template: "native-vm-labda-vsphere", Parameters: raw, RequestedBy: "user:default/sthings",
			Placement: v1alpha1.Placement{ManagementCluster: "machinery"},
		},
	}
}

func cluster() *v1alpha1.ManagementCluster {
	return &v1alpha1.ManagementCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "machinery"},
		Spec: v1alpha1.ManagementClusterSpec{
			GitOps: v1alpha1.GitOps{OrdersPath: "clusters/labda/vsphere/machinery-orders-xrs"},
		},
	}
}

func TestRenderAndConvention(t *testing.T) {
	f := &rendertest.Fake{}
	o := order(t, map[string]any{"name": "demo", "use_case": "dev"})
	rd, err := intake.Render(context.Background(), f, o, cluster(), "caller")
	if err != nil {
		t.Fatal(err)
	}
	if f.Tokens[0] != "caller" {
		t.Errorf("token %q", f.Tokens[0])
	}
	paths := intake.Paths(rd)
	if len(paths) != 2 || paths[0] != "clusters/labda/vsphere/machinery-orders-xrs/demo.yaml" {
		t.Errorf("paths %v", paths)
	}
	if !strings.Contains(rd.Files[0].Content, "stuttgart-things.com/order-id: ord-0123456789ab") {
		t.Errorf("order-id missing:\n%s", rd.Files[0].Content)
	}
	ref, err := intake.XRRef(rd)
	if err != nil || ref.Kind != "NativeVsphereVM" || ref.Name != "demo-vm" || ref.Namespace != "default" {
		t.Errorf("xr %+v %v", ref, err)
	}
	tmpl, _ := f.Template(context.Background(), o.Spec.Template, "")
	conv, err := intake.ConventionFor(o, rd, tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if conv.Branch != "vm-demo" || conv.Title != "feat(machinery): VM demo (dev, labda-vsphere) (MERGE = BAU)" {
		t.Errorf("convention %+v", conv)
	}
	if !strings.Contains(conv.Body, "Order ID: `ord-0123456789ab`") {
		t.Errorf("body: %s", conv.Body)
	}
}

func TestParametersReserved(t *testing.T) {
	var ie *intake.InvalidError
	for _, k := range intake.Reserved {
		_, err := intake.Parameters(order(t, map[string]any{"name": "x", k: "y"}), cluster(), "")
		if !errors.As(err, &ie) {
			t.Errorf("%s: want InvalidError, got %v", k, err)
		}
	}
	if _, err := intake.Parameters(order(t, map[string]any{}), cluster(), ""); !errors.As(err, &ie) {
		t.Errorf("missing name: %v", err)
	}
	if _, err := intake.Parameters(order(t, map[string]any{"name": "../x"}), cluster(), ""); !errors.As(err, &ie) {
		t.Errorf("bad name: %v", err)
	}
	p, err := intake.Parameters(order(t, map[string]any{"name": "x"}), cluster(), "")
	if err != nil || p["management_cluster"] != "machinery" || p["order_id"] != "ord-0123456789ab" || p["source_path"] != "clusters/labda/vsphere/machinery-orders-xrs/x.yaml" {
		t.Errorf("params %v %v", p, err)
	}
	if _, ok := p["environment_config"]; ok {
		t.Error("environment_config set without the cluster naming one")
	}
}

// The orderer goes into the render as requested_by, so the VM file carries
// the requested-by and owner annotations (#5).
func TestRenderRequestedBy(t *testing.T) {
	f := &rendertest.Fake{}
	o := order(t, map[string]any{"name": "demo", "owner": "group:default/platform-team"})
	rd, err := intake.Render(context.Background(), f, o, cluster(), "caller")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"stuttgart-things.com/requested-by: user:default/sthings",
		"stuttgart-things.com/owner: group:default/platform-team",
	} {
		if !strings.Contains(rd.Files[0].Content, want) {
			t.Errorf("%s missing:\n%s", want, rd.Files[0].Content)
		}
	}

	// The same orderer may be given; another one is refused.
	if _, err := intake.Parameters(order(t, map[string]any{"name": "x", "requested_by": "user:default/sthings"}), cluster(), ""); err != nil {
		t.Errorf("same requested_by: %v", err)
	}
	var ie *intake.InvalidError
	if _, err := intake.Parameters(order(t, map[string]any{"name": "x", "requested_by": "user:default/other"}), cluster(), ""); !errors.As(err, &ie) {
		t.Errorf("other requested_by: want InvalidError, got %v", err)
	}

	// Without spec.requestedBy the service adds nothing.
	o = order(t, map[string]any{"name": "x"})
	o.Spec.RequestedBy = ""
	if p, err := intake.Parameters(o, cluster(), ""); err != nil || p["requested_by"] != nil {
		t.Errorf("params %v %v", p, err)
	}
}

// With the service's own token, a requested_by the template binds to the
// login is left to claim-machinery-api; with the orderer's it is sent.
func TestRenderRequestedByIdentityBound(t *testing.T) {
	f := &rendertest.Fake{Identity: map[string]string{"requested_by": "user"}}
	o := order(t, map[string]any{"name": "demo"})
	if _, err := intake.Render(context.Background(), f, o, cluster(), ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Params[0]["requested_by"]; ok {
		t.Errorf("service token: requested_by sent: %v", f.Params[0])
	}
	if _, err := intake.Render(context.Background(), f, o, cluster(), "caller"); err != nil {
		t.Fatal(err)
	}
	if f.Params[1]["requested_by"] != "user:default/sthings" {
		t.Errorf("caller token: params %v", f.Params[1])
	}
}

func TestXREnvironment(t *testing.T) {
	xr := func(spec string) *v1alpha1.Rendered {
		return &v1alpha1.Rendered{Files: []v1alpha1.RenderedFile{{
			Path: "clusters/labul/proxmox/machinery-labul-orders-xrs/demo.yaml",
			Content: "apiVersion: resources.stuttgart-things.com/v1alpha1\nkind: NativeProxmoxVM\nmetadata:\n  name: demo-vm\n" +
				"  annotations:\n    stuttgart-things.com/source-path: clusters/labul/proxmox/machinery-labul-orders-xrs/demo.yaml\n" + spec,
		}}}
	}
	for _, tc := range []struct{ name, spec, want string }{
		{"set", "spec:\n  environmentConfig: labul\n  vm:\n    cpu: 2\n", "labul"},
		{"unset", "spec:\n  vm:\n    cpu: 2\n", ""},
		{"not a string", "spec:\n  environmentConfig:\n    name: labul\n", ""},
		{"no spec", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := intake.XREnvironment(xr(tc.spec)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	// no document names its own file
	if got := intake.XREnvironment(&v1alpha1.Rendered{Files: []v1alpha1.RenderedFile{{Path: "x.yaml", Content: "kind: ConfigMap\n"}}}); got != "" {
		t.Errorf("no XR: %q", got)
	}
}

// TestRenderStatus (#44): the request's errors keep their 4xx,
// claim-machinery-api's trouble is a 502 or 503 with the cause.
func TestRenderStatus(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		msg    string
	}{
		{&intake.InvalidError{Msg: "parameters: bad"}, 400, "parameters: bad"},
		{&render.APIError{Status: 404, Message: "not found"}, 400, `unknown template "minio-bucket"`},
		{&render.APIError{Status: 400, Message: "invalid parameters", Fields: map[string]string{"size": "no"}}, 400, "invalid parameters"},
		{&render.APIError{Status: 403, Message: "not yours"}, 403, "not yours"},
		{&render.APIError{Status: 503, Message: "upstream connect error"}, 503, "claim-machinery-api answered 503: upstream connect error"},
		{&render.APIError{Status: 504, Message: "timeout"}, 502, "claim-machinery-api answered 504: timeout"},
		{&render.APIError{Status: 500, Message: "boom"}, 502, "claim-machinery-api answered 500: boom"},
		{errors.New("claim-machinery-api: dial tcp: connection refused"), 502, "connection refused"},
	} {
		status, msg, _ := intake.RenderStatus(c.err, "minio-bucket")
		if status != c.status || !strings.Contains(msg, c.msg) {
			t.Errorf("%v: %d %q, want %d %q", c.err, status, msg, c.status, c.msg)
		}
	}
}

// The order's file carries the kind of the XR the template declares (#38),
// so a VM and a bucket of the same name do not collide; without spec.xr it
// stays <name>.yaml. LegacyPath names the old file for the delivery check.
func TestFileNameCarriesKind(t *testing.T) {
	const dir = "orders/"
	mc := cluster()
	mc.Spec.GitOps.OrdersPath = "orders"
	if got := intake.FileName("foo", "MinioBucket"); got != "foo-miniobucket.yaml" {
		t.Errorf("FileName: %s", got)
	}
	if got := intake.FileName("foo", ""); got != "foo.yaml" {
		t.Errorf("FileName without kind: %s", got)
	}
	p, err := intake.Parameters(order(t, map[string]any{"name": "foo"}), mc, "NativeVsphereVM")
	if err != nil || p["source_path"] != dir+"foo-nativevspherevm.yaml" {
		t.Errorf("params %v %v", p, err)
	}

	f := &rendertest.Fake{XR: &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}}
	rd, err := intake.Render(context.Background(), f, order(t, map[string]any{"name": "foo"}), mc, "caller")
	if err != nil {
		t.Fatal(err)
	}
	if got := intake.Paths(rd); len(got) == 0 || got[0] != dir+"foo-nativevspherevm.yaml" {
		t.Errorf("paths %v", got)
	}
	if len(f.TemplateTokens) != 1 || f.TemplateTokens[0] != "caller" {
		t.Errorf("template read with %v, want once with the caller's token", f.TemplateTokens)
	}
	if file, legacy := intake.LegacyPath(rd); file != dir+"foo-nativevspherevm.yaml" || legacy != dir+"foo.yaml" {
		t.Errorf("LegacyPath: %q %q", file, legacy)
	}

	// no spec.xr: the old name, no legacy path
	rd, err = intake.Render(context.Background(), &rendertest.Fake{}, order(t, map[string]any{"name": "foo"}), mc, "caller")
	if err != nil {
		t.Fatal(err)
	}
	if got := intake.Paths(rd); len(got) == 0 || got[0] != dir+"foo.yaml" {
		t.Errorf("paths without spec.xr %v", got)
	}
	if file, legacy := intake.LegacyPath(rd); file != "" || legacy != "" {
		t.Errorf("LegacyPath without spec.xr: %q %q", file, legacy)
	}
}

// requested_by set by the orderer (no spec.requestedBy) and no ordersPath:
// the template is still read to see whether it binds requested_by.
func TestRenderRequestedByWithoutOrdersPath(t *testing.T) {
	f := &rendertest.Fake{Identity: map[string]string{"requested_by": "user"}}
	mc := cluster()
	mc.Spec.GitOps.OrdersPath = ""
	o := order(t, map[string]any{"name": "foo", "requested_by": "user:default/x"})
	o.Spec.RequestedBy = ""
	if _, err := intake.Render(context.Background(), f, o, mc, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Params[0]["requested_by"]; ok || len(f.TemplateTokens) != 1 {
		t.Errorf("params %v, template reads %d", f.Params[0], len(f.TemplateTokens))
	}
}

// The template read before the render (#38) is the first call with the
// orderer's token: its refusal reaches the client as claim-machinery-api's
// status, message and fields, not as raw JSON, and nothing is rendered.
func TestRenderTemplateRefused(t *testing.T) {
	var renders int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			renders++
			return
		}
		switch r.URL.Path {
		case "/api/v1/claim-templates/secret":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"template secret: not allowed for this caller"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid parameters","fields":{"profile":"unknown"}}`))
		}
	}))
	defer srv.Close()
	c := &render.Client{BaseURL: srv.URL}

	for _, tc := range []struct {
		template string
		status   int
		msg      string
		fields   map[string]string
	}{
		{"secret", 403, "template secret: not allowed for this caller", nil},
		{"bad", 400, "invalid parameters", map[string]string{"profile": "unknown"}},
	} {
		o := order(t, map[string]any{"name": "foo"})
		o.Spec.Template = tc.template
		_, err := intake.Render(context.Background(), c, o, cluster(), "caller")
		if err == nil {
			t.Fatalf("%s: rendered", tc.template)
		}
		status, msg, fields := intake.RenderStatus(err, tc.template)
		if status != tc.status || msg != tc.msg || len(fields) != len(tc.fields) || fields["profile"] != tc.fields["profile"] {
			t.Errorf("%s: %d %q %v, want %d %q %v", tc.template, status, msg, fields, tc.status, tc.msg, tc.fields)
		}
	}
	if renders != 0 {
		t.Errorf("%d renders after a refused template read", renders)
	}
}

// The template's spec.usage is kept with the render (#72), read with the
// same token and only once.
func TestRenderKeepsTemplateUsage(t *testing.T) {
	f := &rendertest.Fake{Usage: "kubectl -n {{ .params.name }} get pods"}
	mc := cluster()
	rd, err := intake.Render(context.Background(), f, order(t, map[string]any{"name": "foo"}), mc, "caller")
	if err != nil {
		t.Fatal(err)
	}
	if rd.Usage != f.Usage {
		t.Errorf("usage %q", rd.Usage)
	}
	if len(f.TemplateTokens) != 1 || f.TemplateTokens[0] != "caller" {
		t.Errorf("template read with %v, want once with the caller's token", f.TemplateTokens)
	}
}

// The parameters the template was rendered with (profile and template
// defaults) land in rendered.effectiveParameters; an API that sends none
// leaves it empty, parameters stay what was sent.
func TestRenderEffectiveParameters(t *testing.T) {
	f := &rendertest.Fake{}
	rd, err := intake.Render(context.Background(), f, order(t, map[string]any{"name": "demo"}), cluster(), "caller")
	if err != nil {
		t.Fatal(err)
	}
	if rd.EffectiveParameters != nil {
		t.Errorf("no effective parameters from the API, got %s", rd.EffectiveParameters.Raw)
	}

	f = &rendertest.Fake{Effective: map[string]any{"provider_config": "minio-labda", "name": "ignored"}}
	rd, err = intake.Render(context.Background(), f, order(t, map[string]any{"name": "demo"}), cluster(), "caller")
	if err != nil {
		t.Fatal(err)
	}
	var eff, sent map[string]any
	if rd.EffectiveParameters == nil || json.Unmarshal(rd.EffectiveParameters.Raw, &eff) != nil {
		t.Fatalf("effective parameters missing")
	}
	if eff["provider_config"] != "minio-labda" || eff["name"] != "demo" {
		t.Errorf("effective %v", eff)
	}
	if json.Unmarshal(rd.Parameters.Raw, &sent) != nil || sent["provider_config"] != nil {
		t.Errorf("parameters must stay what was sent: %v", sent)
	}
}
