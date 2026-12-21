package controller_test

import (
	"os"
	"path"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/resizerun"
)

func window(reboot string) func(*v1alpha1.ChangeRequest) {
	return func(c *v1alpha1.ChangeRequest) {
		nb := metav1.NewTime(time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC))
		ex := metav1.NewTime(nb.Add(3 * time.Hour))
		c.Run = &v1alpha1.ChangeRun{Reboot: reboot, NotBefore: &nb, Expires: &ex}
		if reboot == v1alpha1.RebootNone {
			c.Run.NotBefore, c.Run.Expires = nil, nil
		}
	}
}

// TestChangeResizeRun: a change that resizes a VM writes resize-<xr>.yaml
// next to the claim from the fleet repo's run template (ADR 0009), and a
// teardown removes it with the claim.
func TestChangeResizeRun(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	const id = "ord-0000000000r1"
	readyOrder(t, e, id, "big")
	o := e.wait(t, id, "Ready", phase(v1alpha1.PhaseReady))
	file := o.EffectiveRendered().Files[0].Path
	run := path.Join(path.Dir(file), "resize-big-vm.yaml")

	// No template in the repository yet: the change goes ahead without a run.
	requestChange(t, e, id, 1, "    name: big\n", "    name: big\n    cpu: 8\n", window(v1alpha1.RebootEvening))
	o = e.wait(t, id, "ChangePROpen", phase(v1alpha1.PhaseChangePROpen))
	if o.Status.Change.Run != "" || !strings.Contains(o.Status.Change.RunNote, resizerun.TemplatePath) {
		t.Errorf("change status %+v", o.Status.Change)
	}
	if pr := pullOn(e, "change-claim/big-vm"); !strings.Contains(pr.Body, "**No resize run:**") {
		t.Errorf("PR body\n%s", pr.Body)
	}
	e.git.ClosePR(pullOn(e, "change-claim/big-vm").Number)
	e.wait(t, id, "withdrawn", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeWithdrawn
	})

	tmpl, err := os.ReadFile("../resizerun/testdata/claim-change-run.yaml")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../resizerun/testdata/claim-change.py")
	if err != nil {
		t.Fatal(err)
	}
	ts, sc := string(tmpl), string(script)
	e.git.Commit("main", "run template", map[string]*string{resizerun.TemplatePath: &ts, resizerun.ScriptPath: &sc})

	// reboot none: no run, a note.
	requestChange(t, e, id, 2, "    name: big\n", "    name: big\n    cpu: 8\n", window(v1alpha1.RebootNone))
	o = e.wait(t, id, "ChangePROpen 2", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseChangePROpen && o.Status.Change.Attempt == 2
	})
	if o.Status.Change.Run != "" || o.Status.Change.RunNote != "reboot none was asked for" {
		t.Errorf("change status %+v", o.Status.Change)
	}
	e.git.ClosePR(pullOn(e, "change-claim/big-vm").Number)
	e.wait(t, id, "withdrawn 2", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Attempt == 2 && o.Status.Change.Outcome == v1alpha1.ChangeWithdrawn
	})

	// evening: the run next to the claim, as claim-change.py renders it.
	requestChange(t, e, id, 3, "    name: big\n", "    name: big\n    cpu: 8\n", window(v1alpha1.RebootEvening))
	o = e.wait(t, id, "ChangePROpen 3", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseChangePROpen && o.Status.Change.Attempt == 3
	})
	if o.Status.Change.Run != run || o.Status.Change.RunNote != "" {
		t.Fatalf("change status %+v", o.Status.Change)
	}
	got, ok := e.git.File("change-claim/big-vm", run)
	if !ok {
		t.Fatalf("no %s on the change branch", run)
	}
	for _, want := range []string{"name: resize-big-vm\n", `value: "resize-big-vm-202612211800"`, `value: "8"`, `value: "None"`,
		"stuttgart-things.com/applies: \"NativeVsphereVM/default/big-vm\"", "sthings-baseos-26.1114.1534.tar.gz", "stuttgart-things.com/source-path: " + run} {
		if !strings.Contains(got, want) {
			t.Errorf("run lacks %q\n%s", want, got)
		}
	}
	pr := pullOn(e, "change-claim/big-vm")
	if !strings.Contains(pr.Body, "**Resize run** `"+run+"` (evening)") || !strings.Contains(pr.Body, "2026-12-21 19:00 CET") || !strings.Contains(pr.Body, "`"+run+"`") {
		t.Errorf("PR body\n%s", pr.Body)
	}
	e.git.Merge(pr.Number)
	e.wait(t, id, "changed", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeChanged
	})
	if _, ok := e.git.File("main", run); !ok {
		t.Fatal("run not on main after the merge")
	}

	// A second resize overwrites the run that is still there.
	requestChange(t, e, id, 4, "    cpu: 8\n", "    cpu: 16\n", window(v1alpha1.RebootEvening))
	e.wait(t, id, "ChangePROpen 4", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseChangePROpen && o.Status.Change.Attempt == 4 && o.Status.Change.Run == run
	})
	if got, _ := e.git.File("change-claim/big-vm", run); !strings.Contains(got, `value: "16"`) {
		t.Errorf("run not rewritten\n%s", got)
	}
	e.git.ClosePR(pullOn(e, "change-claim/big-vm").Number)
	e.wait(t, id, "withdrawn 4", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Attempt == 4 && o.Status.Change.Outcome == v1alpha1.ChangeWithdrawn
	})

	// The teardown removes the run with the claim.
	requestTeardown(t, e, id, 1, nil)
	e.wait(t, id, "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
	if _, ok := e.git.File("delete-claim/big-vm", run); ok {
		t.Error("teardown branch still has the run")
	}
	if _, ok := e.git.File("delete-claim/big-vm", file); ok {
		t.Error("teardown branch still has the claim")
	}
}
