package usage

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func order() *v1alpha1.Order {
	return &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: "ord-ccb504a2d168"},
		Spec: v1alpha1.OrderSpec{
			Template:    "xr-namespace",
			RequestedBy: "user:default/martin",
			Placement:   v1alpha1.Placement{ManagementCluster: "machinery-hv"},
			Rendered: &v1alpha1.Rendered{Parameters: &runtime.RawExtension{
				Raw: []byte(`{"name":"mos-martin","owner":"group:default/mos"}`),
			}},
		},
		Status: v1alpha1.OrderStatus{
			XRRef: &v1alpha1.ObjectRef{Kind: "ManagedNamespace", Name: "mos-martin"},
			Live: &v1alpha1.LiveStatus{Found: true, Ready: true, Info: map[string]string{
				"namespace": "mos-martin", "cluster": "harvester",
			}},
			History: []v1alpha1.PhaseTransition{{
				Phase: v1alpha1.PhaseReady, Time: metav1.Date(2026, 12, 9, 10, 0, 0, 0, metav1.Now().Location()),
			}},
		},
	}
}

func cluster(usage string) *v1alpha1.ManagementCluster {
	return &v1alpha1.ManagementCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "machinery-hv"},
		Spec:       v1alpha1.ManagementClusterSpec{Lab: "harvester", Usage: usage},
	}
}

func TestRenderClusterAndRuntime(t *testing.T) {
	text, err := Render(order(), cluster("OIDC kubeconfig via kubelogin; then `kubectl -n {{ .params.name }} get pods` ({{ .order.owner }}, {{ .live.info.namespace }}, [{{ .live.info.missing }}])"))
	if err != nil {
		t.Fatal(err)
	}
	want := "OIDC kubeconfig via kubelogin; then `kubectl -n mos-martin get pods` (group:default/mos, mos-martin, [])\n\n" +
		"**ManagedNamespace `mos-martin`** on ManagementCluster `machinery-hv` (harvester), Ready since 2026-12-09T10:00:00Z.\n\n" +
		"- cluster: `harvester`\n- namespace: `mos-martin`"
	if text != want {
		t.Fatalf("got\n%s\nwant\n%s", text, want)
	}
}

func TestRenderWithoutClusterUsage(t *testing.T) {
	o := order()
	o.Status.Live.Address = "10.31.103.7"
	text, err := Render(o, cluster(""))
	if err != nil || strings.HasPrefix(text, "\n") || !strings.Contains(text, "- Address: `10.31.103.7`\n- cluster: `harvester`") {
		t.Fatalf("%v\n%s", err, text)
	}
	// no cluster at all: the order's placement names it
	if text, _ := Render(o, nil); !strings.Contains(text, "on ManagementCluster `machinery-hv`.") && !strings.Contains(text, "on ManagementCluster `machinery-hv`, Ready") {
		t.Fatal(text)
	}
}

func TestRenderBrokenTemplateKeepsRuntime(t *testing.T) {
	text, err := Render(order(), cluster("{{ .params.name "))
	if err == nil || !strings.Contains(err.Error(), "ManagementCluster machinery-hv") {
		t.Fatalf("err %v", err)
	}
	if !strings.HasPrefix(text, "**ManagedNamespace") {
		t.Fatal(text)
	}
	if _, err := Render(order(), cluster(`{{ range $i := .params.name }}{{ end }}{{ printf "%099999d" 1 }}`)); err == nil {
		t.Fatal("no error for a range over a string / an oversized text")
	}
}

func TestRenderLimit(t *testing.T) {
	if _, err := Execute(`{{ printf "%020000d" 1 }}`, Data{}); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("err %v", err)
	}
}

// The template part (claim-machinery-api#198) comes first; a broken part
// is left out with an error, the others stay.
func TestRenderTemplatePart(t *testing.T) {
	o := order()
	o.Spec.Rendered.Usage = "Namespace {{ .params.name }} by {{ .order.requestedBy }}"
	text, err := Render(o, cluster("Login via kubelogin on {{ .cluster.name }}"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "Namespace mos-martin by user:default/martin\n\nLogin via kubelogin on machinery-hv\n\n**ManagedNamespace") {
		t.Fatalf("got\n%s", text)
	}

	o.Spec.Rendered.Usage = "{{ .params.name "
	text, err = Render(o, cluster("Login via kubelogin"))
	if err == nil || !strings.Contains(err.Error(), "ClaimTemplate xr-namespace") {
		t.Fatalf("err %v", err)
	}
	if !strings.HasPrefix(text, "Login via kubelogin\n\n**ManagedNamespace") {
		t.Fatalf("got\n%s", text)
	}
}

// Parts are what Render joins, each with its kind and title; Join gives
// Render's text back.
func TestParts(t *testing.T) {
	o := order()
	o.Spec.Rendered.Usage = "Namespace {{ .params.name }}"
	parts, err := Parts(o, cluster("Login on {{ .cluster.name }}"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Part{
		{Kind: KindTemplate, Audience: AudienceUser, Title: "ManagedNamespace mos-martin", Text: "Namespace mos-martin"},
		{Kind: KindCluster, Audience: AudienceUser, Title: "Access to machinery-hv", Text: "Login on machinery-hv"},
	}
	if len(parts) != 3 || parts[0] != want[0] || parts[1] != want[1] || parts[2].Kind != KindRuntime || parts[2].Title != "Status" {
		t.Fatalf("parts %+v", parts)
	}
	text, _ := Render(o, cluster("Login on {{ .cluster.name }}"))
	if Join(parts) != text {
		t.Fatalf("Join %q, Render %q", Join(parts), text)
	}

	// before the XR is known the template names the part; a template
	// that renders to nothing and an unknown cluster leave theirs out
	o.Status.XRRef = nil
	o.Spec.Rendered.Usage = "Namespace"
	parts, _ = Parts(o, nil)
	if len(parts) != 2 || parts[0].Title != "xr-namespace" || parts[1].Kind != KindRuntime {
		t.Fatalf("parts %+v", parts)
	}
	o.Spec.Rendered.Usage = "{{ if false }}x{{ end }}"
	if parts, _ = Parts(o, nil); len(parts) != 1 {
		t.Fatalf("parts %+v", parts)
	}
}

// #81: platform parts next to the user parts, Join only the user ones;
// the cluster's usageValues as .cluster.values.
func TestPartsAudience(t *testing.T) {
	o := order()
	o.Spec.Rendered.Usage = "Bucket {{ .params.name }}: {{ .cluster.values.minioConsole }}/browser/{{ .params.name }}"
	o.Spec.Rendered.PlatformUsage = "XR {{ .xr.kind }}"
	mc := cluster("Log in")
	mc.Spec.PlatformUsage = "Headlamp on {{ .cluster.name }}"
	mc.Spec.UsageValues = map[string]string{"minioConsole": "https://console.example.com"}
	parts, err := Parts(o, mc)
	if err != nil {
		t.Fatal(err)
	}
	want := []Part{
		{Kind: KindTemplate, Audience: AudienceUser, Title: "ManagedNamespace mos-martin", Text: "Bucket mos-martin: https://console.example.com/browser/mos-martin"},
		{Kind: KindTemplate, Audience: AudiencePlatform, Title: "ManagedNamespace mos-martin", Text: "XR ManagedNamespace"},
		{Kind: KindCluster, Audience: AudienceUser, Title: "Access to machinery-hv", Text: "Log in"},
		{Kind: KindCluster, Audience: AudiencePlatform, Title: "ManagementCluster machinery-hv", Text: "Headlamp on machinery-hv"},
	}
	if len(parts) != 5 || parts[4].Kind != KindRuntime || parts[4].Audience != AudienceUser {
		t.Fatalf("parts %+v", parts)
	}
	for i, w := range want {
		if parts[i] != w {
			t.Errorf("part %d: %+v, want %+v", i, parts[i], w)
		}
	}
	text := Join(parts)
	if strings.Contains(text, "XR ManagedNamespace") || strings.Contains(text, "Headlamp") || !strings.HasPrefix(text, "Bucket mos-martin") {
		t.Fatalf("Join has platform parts or misses user ones:\n%s", text)
	}
	if Platform("") || !Platform(AudiencePlatform) {
		t.Fatal("Platform: an empty audience is user-facing")
	}

	// a cluster without usageValues: .cluster.values.x is empty, no error
	mc.Spec.UsageValues = nil
	if parts, err = Parts(o, mc); err != nil || parts[0].Text != "Bucket mos-martin: /browser/mos-martin" {
		t.Fatalf("%v %+v", err, parts[0])
	}
}

func TestRefParts(t *testing.T) {
	for in, want := range map[string][2]string{
		"user:default/mcfly": {"user", "mcfly"},
		"Group:default/mos":  {"group", "mos"},
		"user:mcfly":         {"user", "mcfly"},
		"mcfly":              {"", "mcfly"},
		"":                   {"", ""},
	} {
		if k, n := RefParts(in); k != want[0] || n != want[1] {
			t.Errorf("RefParts(%q) = %q, %q, want %q, %q", in, k, n, want[0], want[1])
		}
	}
	text, err := Execute("{{ .order.ownerKind }}s/{{ .order.ownerName }}", DataFor(order(), nil))
	if err != nil || text != "groups/mos" {
		t.Fatalf("%v %q", err, text)
	}
}

// .params: what was sent, overlaid with the parameters the template was
// rendered with (a profile default the template does not have).
func TestDataForEffectiveParameters(t *testing.T) {
	o := order()
	o.Spec.Rendered.EffectiveParameters = &runtime.RawExtension{Raw: []byte(`{"name":"mos-martin","provider_config":"minio-labda"}`)}
	p := DataFor(o, cluster(""))["params"].(map[string]any)
	if p["provider_config"] != "minio-labda" || p["name"] != "mos-martin" || p["owner"] != "group:default/mos" {
		t.Errorf("params %v", p)
	}
	o.Spec.Rendered.EffectiveParameters = nil
	if p := DataFor(o, cluster(""))["params"].(map[string]any); p["provider_config"] != nil {
		t.Errorf("without effective parameters: %v", p)
	}
}

// TestReadySince (#117): notes within Ready and a return from a withdrawn
// teardown keep the time the resource became Ready; a rebuild restarts it.
func TestReadySince(t *testing.T) {
	at := func(m int) metav1.Time { return metav1.NewTime(time.Date(2026, 12, 20, 19, m, 0, 0, time.UTC)) }
	o := &v1alpha1.Order{}
	o.Status.History = []v1alpha1.PhaseTransition{
		{Phase: v1alpha1.PhaseBuilding, Time: at(10)},
		{Phase: v1alpha1.PhaseReady, Time: at(27)},
		{Phase: v1alpha1.PhaseReady, Time: at(30), Event: v1alpha1.EventExtended},
		{Phase: v1alpha1.PhaseTeardownPROpen, Time: at(38)},
		{Phase: v1alpha1.PhaseReady, Time: at(50), Event: v1alpha1.EventExpiryWithdrawn},
		{Phase: v1alpha1.PhaseReady, Time: at(55), Event: v1alpha1.EventExtended},
	}
	if got := readySince(o); got != "2026-12-20T19:27:00Z" {
		t.Errorf("after a withdrawn teardown: %s", got)
	}
	o.Status.History = append(o.Status.History,
		v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseChanging, Time: at(57)},
		v1alpha1.PhaseTransition{Phase: v1alpha1.PhaseReady, Time: at(59)})
	if got := readySince(o); got != "2026-12-20T19:59:00Z" {
		t.Errorf("after a change: %s", got)
	}
}
