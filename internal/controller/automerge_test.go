package controller_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
)

func autoMergeOrder(t *testing.T, e *env, id, name, rule string) {
	t.Helper()
	o := &v1alpha1.Order{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "default"},
		Spec: v1alpha1.OrderSpec{
			Template:    "native-vm-labda-vsphere",
			Parameters:  &runtime.RawExtension{Raw: []byte(`{"name":"` + name + `","size":"small"}`)},
			Placement:   v1alpha1.Placement{ManagementCluster: "machinery"},
			RequestedBy: "user:default/persona-developer",
			AutoMerge:   &v1alpha1.OrderAutoMerge{Rule: rule},
		},
	}
	if err := e.c.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
}

func autoMergeCond(reason, contains string) func(*v1alpha1.Order) bool {
	return func(o *v1alpha1.Order) bool {
		c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionAutoMerge)
		return c != nil && c.Reason == reason && strings.Contains(c.Message, contains)
	}
}

func TestChecksError(t *testing.T) {
	err := errors.New("reading check runs of 9d0a946: GET https://api.github.com/...: 403 Resource not accessible by integration []")
	if got := controller.ChecksError(err); !strings.Contains(got, "needs checks: read and statuses: read") || strings.Contains(got, "api.github.com") {
		t.Errorf("%q", got)
	}
}

func TestAutoMerge(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	ctx := context.Background()
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(ctx, client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.AutoMerge = &v1alpha1.AutoMerge{Method: "squash", Rules: []v1alpha1.AutoMergeRule{{
		Name: "personas", Groups: []string{"group:default/ai-personas"},
		Parameters: map[string][]string{"size": {"small"}},
	}}}
	if err := e.c.Update(ctx, mc); err != nil {
		t.Fatal(err)
	}

	// Checks pending, then failed, then passed: merged only at the end.
	autoMergeOrder(t, e, "ord-0000000000a1", "am-checks", "personas")
	e.wait(t, "ord-0000000000a1", "PROpen", phase(v1alpha1.PhasePROpen))
	pr := e.git.Pulls()[0]
	if !strings.Contains(pr.Body, "**Auto-merge:**") || !strings.Contains(pr.Body, "rule `personas`") {
		t.Errorf("PR body:\n%s", pr.Body)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "in_progress"})
	o := e.wait(t, "ord-0000000000a1", "waiting for checks", autoMergeCond("Waiting", "validate"))
	if want := "pull request " + o.Status.Delivery.PullRequest.URL + "; auto-merge: waiting for checks: validate"; o.Status.Message != want {
		t.Errorf("message %q, want %q", o.Status.Message, want)
	}
	e.git.SetChecks(pr.HeadSHA, githubfake.Check{Name: "validate", Status: "completed", Conclusion: "failure"})
	o = e.wait(t, "ord-0000000000a1", "checks failed", autoMergeCond("ChecksFailed", "validate (failure)"))
	if !strings.HasSuffix(o.Status.Message, "; auto-merge: stopped, failed: validate (failure); a human decides") {
		t.Errorf("message %q", o.Status.Message)
	}
	if p := e.git.Pulls()[0]; p.Merged {
		t.Fatal("merged with a failed check")
	}
	// #59: the newest run of a check cancelled -> waiting, not failed.
	e.git.SetChecks(pr.HeadSHA,
		githubfake.Check{Name: "validate", Status: "completed", Conclusion: "failure"},
		githubfake.Check{Name: "validate", Status: "completed", Conclusion: "cancelled"})
	e.wait(t, "ord-0000000000a1", "waiting on a cancelled check", autoMergeCond("Waiting", "validate (cancelled)"))
	if p := e.git.Pulls()[0]; p.Merged {
		t.Fatal("merged with a cancelled check")
	}
	// #59: an older cancelled run (another workflow run, e.g. on opened,
	// cancelled by the one on labeled) does not block once a newer run of
	// the same name passed; it is counted once.
	e.git.SetChecks(pr.HeadSHA,
		githubfake.Check{Name: "validate", Status: "completed", Conclusion: "cancelled"},
		githubfake.Check{Name: "validate", Status: "completed", Conclusion: "success"},
		githubfake.Check{Name: "deploy", Status: "completed", Conclusion: "skipped"})
	o = e.wait(t, "ord-0000000000a1", "Merged", phase(v1alpha1.PhaseMerged))
	if c := meta.FindStatusCondition(o.Status.Conditions, controller.ConditionAutoMerge); c == nil || c.Reason != "Merged" || !strings.Contains(c.Message, "2 checks passed") {
		t.Errorf("condition %+v", c)
	}
	if m := e.git.MergeMethods(); len(m) != 1 || m[0] != "squash" {
		t.Errorf("merge methods %v", m)
	}

	// A rule that is gone leaves the PR to a human.
	autoMergeOrder(t, e, "ord-0000000000a2", "am-gone", "removed")
	o = e.wait(t, "ord-0000000000a2", "rule gone", autoMergeCond("RuleGone", "removed"))
	if !strings.Contains(o.Status.Message, "auto-merge: stopped, rule removed is gone") {
		t.Errorf("message %q", o.Status.Message)
	}

	// No checks at all: merged once the settle time is over.
	autoMergeOrder(t, e, "ord-0000000000a3", "am-none", "personas")
	e.wait(t, "ord-0000000000a3", "Merged without checks", phase(v1alpha1.PhaseMerged))

	for _, p := range e.git.Pulls() {
		if p.Head == "vm-am-gone" && p.Merged {
			t.Error("merged the order whose rule is gone")
		}
	}
}
