package controller_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
)

// requestChange appends a revision whose XR file has old replaced by new,
// as the API does after its three-way merge (internal/change).
// mods adjust spec.change before it is written.
func requestChange(t *testing.T, e *env, id string, attempt int, old, new string, mods ...func(*v1alpha1.ChangeRequest)) {
	t.Helper()
	ctx := context.Background()
	o := &v1alpha1.Order{}
	if err := e.c.Get(ctx, client.ObjectKey{Namespace: "default", Name: id}, o); err != nil {
		t.Fatal(err)
	}
	rd := o.EffectiveRendered().DeepCopy()
	for i := range rd.Files {
		rd.Files[i].Content = strings.Replace(rd.Files[i].Content, old, new, 1)
	}
	params, _ := intake.Decode(rd.Parameters)
	params["size"] = "large"
	rd.Parameters, _ = intake.Encode(params)
	asked, _ := intake.Encode(map[string]any{"size": "large"})
	now := metav1.Now()
	o.Spec.Change = &v1alpha1.ChangeRequest{Attempt: attempt, RequestedBy: "user:default/persona-developer", RequestedAt: &now, Reason: "more cpu", Parameters: asked}
	for _, m := range mods {
		m(o.Spec.Change)
	}
	o.Spec.Revisions = append(o.Spec.Revisions, v1alpha1.Revision{Attempt: attempt, Rendered: *rd})
	if err := e.c.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
}

func TestChange(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	const id = "ord-0000000000c1"
	readyOrder(t, e, id, "grow")
	o := e.wait(t, id, "Ready", phase(v1alpha1.PhaseReady))
	file := o.EffectiveRendered().Files[0].Path

	// Attempt 1, merged: Changing, then Ready with the revision in effect.
	requestChange(t, e, id, 1, "    name: grow\n", "    name: grow\n    cpu: 8\n")
	o = e.wait(t, id, "ChangePROpen", phase(v1alpha1.PhaseChangePROpen))
	pr := pullOn(e, "change-claim/grow-vm")
	if !strings.HasPrefix(pr.Title, "Change claim: NativeVsphereVM/grow-vm (size: ") || !slices.Contains(pr.Labels, "change-claim") ||
		!strings.Contains(pr.Body, "**Reason:** more cpu") || !strings.Contains(pr.Body, "size: ") {
		t.Errorf("change PR %+v", pr)
	}
	if got, _ := e.git.File("change-claim/grow-vm", file); !strings.Contains(got, "cpu: 8") {
		t.Errorf("branch file\n%s", got)
	}
	if o.Status.Change.FromPhase != v1alpha1.PhaseReady || o.Status.Revision != 0 {
		t.Errorf("change %+v revision %d", o.Status.Change, o.Status.Revision)
	}
	e.git.Merge(pr.Number)
	o = e.wait(t, id, "changed", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeChanged
	})
	if o.Status.Revision != 1 || !strings.Contains(o.EffectiveRendered().Files[0].Content, "cpu: 8") {
		t.Errorf("revision %d", o.Status.Revision)
	}
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChange); c == nil || c.Reason != "Changed" {
		t.Errorf("condition %+v", c)
	}
	if !slices.ContainsFunc(o.Status.History, func(h v1alpha1.PhaseTransition) bool { return h.Phase == v1alpha1.PhaseChanging }) {
		t.Error("no Changing in the history")
	}
	if slices.Contains(e.git.Branches(), "change-claim/grow-vm") {
		t.Error("merged change branch left behind")
	}

	// Attempt 2, withdrawn: back to Ready, revision 1 stays.
	requestChange(t, e, id, 2, "    cpu: 8\n", "    cpu: 16\n")
	e.wait(t, id, "ChangePROpen 2", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseChangePROpen && o.Status.Change.Attempt == 2
	})
	e.git.ClosePR(pullOn(e, "change-claim/grow-vm").Number)
	o = e.wait(t, id, "withdrawn", func(o *v1alpha1.Order) bool {
		return o.Status.Phase == v1alpha1.PhaseReady && o.Status.Change.Outcome == v1alpha1.ChangeWithdrawn
	})
	if o.Status.Revision != 1 {
		t.Errorf("revision %d after a withdrawn change", o.Status.Revision)
	}

	// Attempt 3: the file changed on main by hand; the delivery refuses it.
	hand := "# by hand\n"
	cur, _ := e.git.File("main", file)
	hand += cur
	e.git.Commit("main", "by hand", map[string]*string{file: &hand})
	requestChange(t, e, id, 3, "    cpu: 8\n", "    cpu: 4\n")
	o = e.wait(t, id, "failed", func(o *v1alpha1.Order) bool {
		return o.Status.Change != nil && o.Status.Change.Attempt == 3 && o.Status.Change.Outcome == v1alpha1.ChangeFailed
	})
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionChange); o.Status.Phase != v1alpha1.PhaseReady || c == nil || !strings.Contains(c.Message, "changed on main") {
		t.Errorf("phase %s condition %+v", o.Status.Phase, c)
	}

	// A teardown afterwards removes the file the change wrote.
	requestTeardown(t, e, id, 1, nil)
	e.wait(t, id, "TeardownPROpen", phase(v1alpha1.PhaseTeardownPROpen))
	if _, ok := e.git.File("delete-claim/grow-vm", file); ok {
		t.Error("teardown branch still has the file")
	}
}
