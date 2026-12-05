package catalog_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/catalog"
	"github.com/stuttgart-things/machinery-order-service/internal/clusterhealth"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

func parse(t *testing.T, tmpl map[string]any) *catalog.Template {
	t.Helper()
	raw, _ := json.Marshal(tmpl)
	ct, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

func mc(name string, mut func(*v1alpha1.ManagementCluster)) v1alpha1.ManagementCluster {
	m := v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.ManagementClusterSpec{Lab: "lab"}}
	if mut != nil {
		mut(&m)
	}
	return m
}

func names(cs []catalog.Cluster) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestParseClusterValues(t *testing.T) {
	for name, tc := range map[string]struct {
		mc   map[string]any
		want []string
	}{
		"no parameter":              {nil, nil},
		"free":                      {map[string]any{"default": "a"}, nil},
		"template's hidden default": {map[string]any{"default": "a", "hidden": true}, nil},
		"enum":                      {map[string]any{"default": "a", "enum": []any{"a", "b"}}, []string{"a", "b"}},
		"profile fixed":             {map[string]any{"default": "b", "hidden": true, "fixed": true, "enum": []any{"b"}}, []string{"b"}},
		"profile hidden":            {map[string]any{"default": "c", "hidden": true, "fixed": true}, []string{"c"}},
		// a profile's hidden keeps the template's enum: the default wins
		"profile hidden, enum kept": {map[string]any{"default": "a", "enum": []any{"a", "b"}, "hidden": true, "fixed": true}, []string{"a"}},
		"fixed, no default":         {map[string]any{"hidden": true, "fixed": true}, []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			got := parse(t, rendertest.ClaimTemplate("t", "", "", tc.mc)).ClusterValues
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseXR(t *testing.T) {
	ct := parse(t, rendertest.ClaimTemplate("t", "storage.example.com/v1alpha1", "Bucket", nil))
	if ct.XR == nil || ct.XR.Kind != "Bucket" || ct.XR.APIVersion != "storage.example.com/v1alpha1" || ct.Name != "t" {
		t.Errorf("%+v", ct)
	}
	if parse(t, rendertest.ClaimTemplate("t", "", "", nil)).XR != nil {
		t.Error("xr without spec.xr")
	}
	raw, _ := json.Marshal(rendertest.ClaimTemplate("t", "", "Bucket", nil))
	if _, err := catalog.Parse(raw); err == nil {
		t.Error("spec.xr without apiVersion accepted")
	}
}

func TestClusters(t *testing.T) {
	now := time.Now()
	vm := "compute.example.com/v1alpha1"
	mcs := []v1alpha1.ManagementCluster{
		mc("b", nil),
		mc("a", nil),
		mc("cordoned", func(m *v1alpha1.ManagementCluster) { m.Spec.Cordoned = true }),
		mc("buckets", func(m *v1alpha1.ManagementCluster) { m.Spec.AllowedKinds = []string{"Bucket"} }),
		mc("renamed", func(m *v1alpha1.ManagementCluster) { m.Spec.Render.ClusterName = "other-name" }),
	}
	for name, tc := range map[string]struct {
		tmpl map[string]any
		want []string
	}{
		"free, no xr: not where allowedKinds is set": {
			rendertest.ClaimTemplate("t", "", "", map[string]any{"default": "a", "hidden": true}),
			[]string{"a", "b", "renamed"}},
		"declared VM: not on the bucket cluster": {
			rendertest.ClaimTemplate("t", vm, "VM", nil), []string{"a", "b", "renamed"}},
		"declared Bucket: everywhere but cordoned": {
			rendertest.ClaimTemplate("t", "storage.example.com/v1alpha1", "Bucket", nil), []string{"a", "b", "buckets", "renamed"}},
		"enum": {
			rendertest.ClaimTemplate("t", vm, "VM", map[string]any{"enum": []any{"b", "cordoned"}}), []string{"b"}},
		"enum by clusterName": {
			rendertest.ClaimTemplate("t", vm, "VM", map[string]any{"enum": []any{"other-name", "renamed"}}), []string{"renamed"}},
		"fixed": {
			rendertest.ClaimTemplate("t", vm, "VM", map[string]any{"default": "a", "fixed": true, "hidden": true}), []string{"a"}},
		"fixed with the enum kept": {
			rendertest.ClaimTemplate("t", vm, "VM", map[string]any{"default": "a", "enum": []any{"a", "b"}, "fixed": true, "hidden": true}), []string{"a"}},
		"not orderable": {
			func() map[string]any {
				m := rendertest.ClaimTemplate("t", vm, "VM", nil)
				m["mayOrder"] = false
				return m
			}(), []string{}},
		"orderable": {
			func() map[string]any {
				m := rendertest.ClaimTemplate("t", vm, "VM", nil)
				m["mayOrder"] = true
				return m
			}(), []string{"a", "b", "renamed"}},
		"fixed to a cluster that takes no VMs": {
			rendertest.ClaimTemplate("t", vm, "VM", map[string]any{"default": "buckets", "fixed": true}), []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			got := names(catalog.Clusters(parse(t, tc.tmpl), mcs, now, nil))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClustersCapabilitiesAndReady(t *testing.T) {
	now := time.Now()
	fresh := metav1.NewTime(now)
	noVM := mc("novm", func(m *v1alpha1.ManagementCluster) {
		m.Status.Capabilities = &v1alpha1.Capabilities{ObservedAt: fresh, Kinds: []v1alpha1.OfferedKind{{Group: "storage.example.com", Kind: "Bucket", Versions: []string{"v1alpha1"}}}}
	})
	stale := mc("stale", func(m *v1alpha1.ManagementCluster) {
		m.Status.Capabilities = &v1alpha1.Capabilities{ObservedAt: metav1.NewTime(now.Add(-24 * time.Hour))}
	})
	down := mc("down", func(m *v1alpha1.ManagementCluster) {
		m.Status.CheckedAt = &fresh
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: clusterhealth.Ready, Status: metav1.ConditionFalse, Reason: "FluxNotReady", Message: "flux is down"})
	})
	cs := catalog.Clusters(parse(t, rendertest.ClaimTemplate("t", "compute.example.com/v1alpha1", "VM", nil)), []v1alpha1.ManagementCluster{noVM, stale, down}, now, nil)
	if got := names(cs); !reflect.DeepEqual(got, []string{"down", "stale"}) {
		t.Fatalf("got %v: a cluster without the kind stays out, stale capabilities let it through", got)
	}
	if cs[0].Ready || !strings.Contains(cs[0].ReadyMessage, "flux is down") {
		t.Errorf("not ready cluster: %+v", cs[0])
	}
	if !cs[1].Ready || cs[1].ReadyMessage != "" || cs[1].Lab != "lab" {
		t.Errorf("ready cluster: %+v", cs[1])
	}
}

func TestDecorate(t *testing.T) {
	raw := []byte(`{"metadata":{"name":"t"},"spec":{"type":"x","parameters":[{"name":"n","default":1.50}]},"profile":{"match":"profile"}}`)
	out, err := catalog.Decorate(raw, []catalog.Cluster{{Name: "a", Ready: true}}, &catalog.Placement{ManagementCluster: "a", Reason: "why"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(out, &m)
	if string(m["spec"]) != `{"type":"x","parameters":[{"name":"n","default":1.50}]}` || string(m["profile"]) != `{"match":"profile"}` {
		t.Errorf("changed: %s", out)
	}
	if string(m[catalog.Field]) != `[{"name":"a","ready":true}]` {
		t.Errorf("clusters: %s", m[catalog.Field])
	}
	if string(m[catalog.PlacementField]) != `{"managementCluster":"a","reason":"why"}` {
		t.Errorf("placement: %s", m[catalog.PlacementField])
	}
	out, _ = catalog.Decorate(raw, nil, nil)
	if strings.Contains(string(out), catalog.PlacementField) {
		t.Errorf("placement without one: %s", out)
	}
}

func TestClustersOpen(t *testing.T) {
	mcs := []v1alpha1.ManagementCluster{
		mc("open", nil),
		mc("staging", func(m *v1alpha1.ManagementCluster) {
			m.Spec.OrderRoles = []string{"order-staging"}
			m.Spec.PlacementPriority = 3
		}),
	}
	tmpl := parse(t, rendertest.ClaimTemplate("t", "compute.example.com/v1alpha1", "VM", nil))
	onlyOpen := func(m *v1alpha1.ManagementCluster) bool { return len(m.Spec.OrderRoles) == 0 }
	if got := names(catalog.Clusters(tmpl, mcs, time.Now(), onlyOpen)); !reflect.DeepEqual(got, []string{"open"}) {
		t.Errorf("closed cluster listed: %v", got)
	}
	cs := catalog.Clusters(tmpl, mcs, time.Now(), nil)
	if got := names(cs); !reflect.DeepEqual(got, []string{"open", "staging"}) || cs[1].PlacementPriority != 3 {
		t.Errorf("all: %+v", cs)
	}
}

func TestPlace(t *testing.T) {
	vm := parse(t, rendertest.ClaimTemplate("vm", "compute.example.com/v1alpha1", "VM", nil))
	undeclared := parse(t, rendertest.ClaimTemplate("free", "", "", nil))
	for name, tc := range map[string]struct {
		tmpl    *catalog.Template
		cs      []catalog.Cluster
		want    string
		because string
	}{
		"one": {vm, []catalog.Cluster{{Name: "a", Ready: true}}, "a",
			"the only ready management cluster that takes VM for you"},
		"priority": {vm, []catalog.Cluster{{Name: "a", Ready: true}, {Name: "z", Ready: true, PlacementPriority: 2}, {Name: "m", Ready: true, PlacementPriority: 1}}, "z",
			"placementPriority 2, the highest of 3 ready management clusters that take VM for you"},
		"priority, then name": {vm, []catalog.Cluster{{Name: "c", Ready: true, PlacementPriority: 2}, {Name: "b", Ready: true, PlacementPriority: 2}, {Name: "a", Ready: true}}, "b",
			"placementPriority 2, the highest of 3 ready management clusters that take VM for you; the first by name among those with this priority"},
		"name": {vm, []catalog.Cluster{{Name: "b", Ready: true}, {Name: "a", Ready: true}}, "a",
			"placementPriority 0, the highest of 2 ready management clusters that take VM for you; the first by name among those with this priority"},
		"not ready skipped": {vm, []catalog.Cluster{{Name: "down", PlacementPriority: 9}, {Name: "a", Ready: true}}, "a",
			"the only ready management cluster that takes VM for you"},
		"none": {vm, []catalog.Cluster{}, "", "no management cluster accepts VM for your roles"},
		"none ready": {vm, []catalog.Cluster{{Name: "x"}, {Name: "y"}}, "",
			"no management cluster accepts VM for your roles (not ready: x, y)"},
		"no declared kind": {undeclared, nil, "", "no management cluster accepts template free for your roles"},
	} {
		t.Run(name, func(t *testing.T) {
			p := catalog.Place(tc.tmpl, tc.cs)
			if p.ManagementCluster != tc.want || p.Reason != tc.because {
				t.Errorf("got %+v", p)
			}
		})
	}
}
