package resizerun_test

import (
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/resizerun"
)

// testdata: claim-change-run.yaml and the BASEOS_COLLECTION lines of
// stuttgart-things hack/ as of 2026-12-21; *.golden are render_run's output
// for the same input (python3 hack/claim-change.py's render_run).
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ts(s string) *metav1.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	v := metav1.NewTime(t)
	return &v
}

func TestRenderMatchesClaimChange(t *testing.T) {
	tmpl := read(t, "claim-change-run.yaml")
	coll, err := resizerun.BaseOSCollection(read(t, "claim-change.py"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(coll, "/sthings-baseos-26.1114.1534.tar.gz") || strings.Contains(coll, `"`) {
		t.Fatalf("collection %q", coll)
	}
	for _, tc := range []struct {
		golden, source string
		vm             resizerun.VM
		nb, ex         string
	}{
		{"proxmox.golden", "clusters/labul/proxmox/machinery-labul-orders-xrs/demo-vm-nativeproxmoxvm.yaml",
			resizerun.VM{Kind: "NativeProxmoxVM", Name: "demo-vm", CPU: "8", Mem: "16384", Disk: "100", ManagementCluster: "machinery-labul"},
			"2026-12-21T18:00:00Z", "2026-12-21T21:00:00Z"},
		{"vsphere.golden", "clusters/labda/vsphere/x-xrs/demo-vs.yaml",
			resizerun.VM{Kind: "NativeVsphereVM", Name: "demo-vs", CPU: "4", Mem: "8192", Disk: "64", ManagementCluster: "machinery"},
			"2026-12-21T10:07:00Z", "2026-12-22T10:07:00Z"},
	} {
		got, err := resizerun.Render(tmpl, coll, &tc.vm, tc.source,
			&v1alpha1.ChangeRun{Reboot: v1alpha1.RebootAt, NotBefore: ts(tc.nb), Expires: ts(tc.ex)})
		if err != nil {
			t.Fatal(err)
		}
		if want := read(t, tc.golden); got != want {
			t.Errorf("%s: render differs from claim-change.py\n--- got\n%s", tc.golden, got)
		}
	}
}

func TestRenderRefuses(t *testing.T) {
	tmpl := read(t, "claim-change-run.yaml")
	run := &v1alpha1.ChangeRun{Reboot: v1alpha1.RebootNow, NotBefore: ts("2026-12-21T10:00:00Z"), Expires: ts("2026-12-22T10:00:00Z")}
	vm := resizerun.VM{Kind: "NativeProxmoxVM", Name: "demo-vm", CPU: "8", Mem: "16384", Disk: "100", ManagementCluster: "machinery-labul"}
	if _, err := resizerun.Render(tmpl, "", &vm, "a/b.yaml", run); err != nil {
		t.Fatalf("an empty collection is the fleet repo's business: %v", err)
	}
	if _, err := resizerun.Render(tmpl+"\n# @@NEW@@\n", "c", &vm, "a/b.yaml", run); err == nil {
		t.Error("an unknown placeholder must refuse")
	}
	bad := vm
	bad.ManagementCluster = ""
	if _, err := resizerun.Render(tmpl, "c", &bad, "a/b.yaml", run); err == nil {
		t.Error("no management cluster must refuse")
	}
	bad = vm
	bad.Name = strings.Repeat("x", 41)
	if _, err := resizerun.Render(tmpl, "c", &bad, "a/b.yaml", run); err == nil {
		t.Error("a name over 40 characters must refuse")
	}
}

func TestPlan(t *testing.T) {
	now := func(s string) time.Time { return ts(s).Time }
	for _, tc := range []struct {
		mode, now, nb, ex string
	}{
		// window("evening") of claim-change.py for the same now
		{"evening", "2026-12-21T09:00:00Z", "2026-12-21T18:00:00Z", "2026-12-21T21:00:00Z"},
		{"evening", "2026-12-21T20:30:00Z", "2026-12-21T18:00:00Z", "2026-12-21T21:00:00Z"},
		{"evening", "2026-12-21T21:30:00Z", "2026-12-22T18:00:00Z", "2026-12-22T21:00:00Z"},
		{"evening", "2026-07-01T12:00:00Z", "2026-07-01T17:00:00Z", "2026-07-01T20:00:00Z"},
		{"evening", "2026-03-28T22:00:00Z", "2026-03-29T17:00:00Z", "2026-03-29T20:00:00Z"},
		{"", "2026-12-21T09:00:00Z", "2026-12-21T18:00:00Z", "2026-12-21T21:00:00Z"},
		{"now", "2026-12-21T09:00:00Z", "2026-12-21T09:00:00Z", "2026-12-22T09:00:00Z"},
	} {
		run, err := resizerun.Plan(tc.mode, nil, now(tc.now))
		if err != nil {
			t.Fatal(err)
		}
		if got := resizerun.ISO(run.NotBefore.Time) + " " + resizerun.ISO(run.Expires.Time); got != tc.nb+" "+tc.ex {
			t.Errorf("%s at %s: %s, want %s %s", tc.mode, tc.now, got, tc.nb, tc.ex)
		}
	}
	at := now("2026-12-22T07:30:45Z")
	run, err := resizerun.Plan("at", &at, now("2026-12-21T09:00:00Z"))
	if err != nil || resizerun.ISO(run.NotBefore.Time) != "2026-12-22T07:30:00Z" || resizerun.ISO(run.Expires.Time) != "2026-12-23T07:30:00Z" {
		t.Errorf("at: %+v %v", run, err)
	}
	if run, err := resizerun.Plan("none", nil, at); err != nil || run.NotBefore != nil || run.Reboot != "none" {
		t.Errorf("none: %+v %v", run, err)
	}
	late := now("2027-02-01T00:00:00Z")
	past := now("2026-12-21T08:00:00Z")
	for _, c := range []struct {
		mode string
		at   *time.Time
	}{{"at", nil}, {"at", &late}, {"at", &past}, {"now", &at}, {"sometime", nil}} {
		if _, err := resizerun.Plan(c.mode, c.at, now("2026-12-21T09:00:00Z")); err == nil {
			t.Errorf("%s %v: want an error", c.mode, c.at)
		}
	}
}

func TestSize(t *testing.T) {
	claim := `---
apiVersion: resources.stuttgart-things.com/v1alpha1
kind: NativeProxmoxVM
metadata:
  name: demo-vm
  annotations:
    stuttgart-things.com/source-path: x/demo-vm-nativeproxmoxvm.yaml
    stuttgart-things.com/management-cluster: machinery-labul
spec:
  vm:
    cpu: "4"
    memory: 8192
    disk: "64"
`
	vm, err := resizerun.Size(claim)
	if err != nil || vm == nil {
		t.Fatal(vm, err)
	}
	if vm.CPU != "4" || vm.Mem != "8192" || vm.Disk != "64" || vm.ManagementCluster != "machinery-labul" || vm.Name != "demo-vm" {
		t.Errorf("%+v", vm)
	}
	big, _ := resizerun.Size(strings.Replace(claim, `cpu: "4"`, `cpu: "8"`, 1))
	if !resizerun.Resized(vm, big) || resizerun.Resized(vm, vm) {
		t.Error("Resized")
	}
	if vm, err := resizerun.Size(strings.Replace(claim, "NativeProxmoxVM", "MinioBucket", 1)); vm != nil || err != nil {
		t.Errorf("a kind without a run: %+v %v", vm, err)
	}
	if got := resizerun.Path("a/b/demo-vm-nativeproxmoxvm.yaml", "demo-vm"); got != "a/b/resize-demo-vm.yaml" {
		t.Error(got)
	}
}
