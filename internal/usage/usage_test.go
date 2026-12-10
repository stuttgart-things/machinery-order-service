package usage

import (
	"strings"
	"testing"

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
		{Kind: KindTemplate, Title: "ManagedNamespace mos-martin", Text: "Namespace mos-martin"},
		{Kind: KindCluster, Title: "Access to machinery-hv", Text: "Login on machinery-hv"},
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
