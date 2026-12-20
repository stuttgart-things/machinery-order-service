package approval

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

func cluster(ap *v1alpha1.Approval) *v1alpha1.ManagementCluster {
	return &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "mc"}, Spec: v1alpha1.ManagementClusterSpec{Approval: ap}}
}

func TestFind(t *testing.T) {
	if r, why := Find(cluster(nil), v1alpha1.ActionOrder, "user:default/a", nil, "t"); r != nil || !strings.Contains(why, "not enabled") {
		t.Errorf("disabled: %v %q", r, why)
	}
	mc := cluster(&v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "nobody"},
		{Name: "vms", Groups: []string{"group:default/platform"}, Templates: []string{"vm"}},
		{Name: "bob", Users: []string{"user:default/bob"}},
	}})
	if r, _ := Find(mc, v1alpha1.ActionOrder, "user:default/a", []string{"group:default/platform"}, "vm"); r == nil || r.Name != "vms" {
		t.Errorf("group: %v", r)
	}
	if r, why := Find(mc, v1alpha1.ActionOrder, "user:default/a", []string{"group:default/platform"}, "bucket"); r != nil ||
		!strings.Contains(why, "vms: template bucket not in [vm]") || !strings.Contains(why, "nobody: not for") {
		t.Errorf("template: %v %q", r, why)
	}
	if r, _ := Find(mc, v1alpha1.ActionOrder, "user:default/bob", nil, "bucket"); r == nil || r.Name != "bob" {
		t.Errorf("user: %v", r)
	}
	if Rule(mc, "bob") == nil || Rule(mc, "gone") != nil {
		t.Error("Rule")
	}
}

func TestMethod(t *testing.T) {
	mc := cluster(&v1alpha1.Approval{})
	if Method(mc) != "merge" {
		t.Error(Method(mc))
	}
	mc.Spec.AutoMerge = &v1alpha1.AutoMerge{Method: "squash"}
	if Method(mc) != "squash" {
		t.Error(Method(mc))
	}
	mc.Spec.Approval.Method = "rebase"
	if Method(mc) != "rebase" {
		t.Error(Method(mc))
	}
}

func TestSelfApproval(t *testing.T) {
	o := &v1alpha1.Order{Spec: v1alpha1.OrderSpec{RequestedBy: "user:default/alice"}}
	for _, c := range []struct{ owner, by, want string }{
		{"", "", "identity"},
		{"", "user:default/alice", "you placed"},
		{"user:default/bob", "user:default/bob", "yours"},
		{"group:default/team", "user:default/bob", ""},
		{"", "user:default/bob", ""},
	} {
		got := SelfApproval(o, c.owner, c.by)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestFindTeardown(t *testing.T) {
	mc := cluster(&v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "orders", Groups: []string{"group:default/platform"}},
	}})
	if EnabledFor(mc, v1alpha1.ActionTeardown) {
		t.Error("a rule without actions covers orders only")
	}
	if r, why := Find(mc, v1alpha1.ActionTeardown, "user:default/a", []string{"group:default/platform"}, "vm"); r != nil || !strings.Contains(why, "actions: [teardown]") {
		t.Errorf("no teardown rule: %v %q", r, why)
	}
	mc.Spec.Approval.Rules = append(mc.Spec.Approval.Rules,
		v1alpha1.ApprovalRule{Name: "deletes", Groups: []string{"group:default/platform"}, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionTeardown}})
	if r, _ := Find(mc, v1alpha1.ActionTeardown, "user:default/a", []string{"group:default/platform"}, "vm"); r == nil || r.Name != "deletes" {
		t.Errorf("teardown: %v", r)
	}
	if r, _ := Find(mc, v1alpha1.ActionOrder, "user:default/a", []string{"group:default/platform"}, "vm"); r == nil || r.Name != "orders" {
		t.Errorf("order: %v", r)
	}
	if !AllowsAction(v1alpha1.ApprovalRule{Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionOrder, v1alpha1.ActionTeardown}}, v1alpha1.ActionOrder) {
		t.Error("both")
	}
}

func TestSelfApprovalTeardown(t *testing.T) {
	o := &v1alpha1.Order{Spec: v1alpha1.OrderSpec{
		RequestedBy: "user:default/alice",
		Teardown:    &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/carol"},
	}}
	for _, c := range []struct{ owner, by, want string }{
		{"", "", "identity"},
		{"", "user:default/carol", "asked for this teardown"},
		{"", "user:default/alice", "you placed"},
		{"user:default/bob", "user:default/bob", "yours"},
		{"group:default/team", "user:default/bob", ""},
		{"", "user:default/dave", ""},
	} {
		got := SelfApprovalTeardown(o, c.owner, c.by)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestFindSelf(t *testing.T) {
	platform := []string{"group:default/platform"}
	mc := cluster(&v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "others", Groups: platform, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionOrder, v1alpha1.ActionTeardown}},
	}})
	if r := FindSelf(mc, v1alpha1.ActionOrder, "user:default/a", platform, "vm"); r != nil {
		t.Errorf("no rule has selfApproval: %v", r)
	}
	mc.Spec.Approval.Rules = append(mc.Spec.Approval.Rules,
		v1alpha1.ApprovalRule{Name: "self", Groups: platform, Templates: []string{"vm"}, SelfApproval: true})
	if r := FindSelf(mc, v1alpha1.ActionOrder, "user:default/a", platform, "vm"); r == nil || r.Name != "self" {
		t.Errorf("order: %v", r)
	}
	for _, c := range []struct {
		action   v1alpha1.AutoMergeAction
		groups   []string
		template string
	}{
		{v1alpha1.ActionTeardown, platform, "vm"},                 // the rule covers orders only
		{v1alpha1.ActionOrder, []string{"group:default/x"}, "vm"}, // not an approver
		{v1alpha1.ActionOrder, platform, "cluster"},               // template not covered
	} {
		if r := FindSelf(mc, c.action, "user:default/a", c.groups, c.template); r != nil {
			t.Errorf("%+v: %v", c, r)
		}
	}
	if FindSelf(cluster(nil), v1alpha1.ActionOrder, "user:default/a", platform, "vm") != nil {
		t.Error("no approval")
	}
}

func TestSelf(t *testing.T) {
	o := &v1alpha1.Order{Spec: v1alpha1.OrderSpec{
		RequestedBy: "user:default/alice",
		Teardown:    &v1alpha1.TeardownRequest{Attempt: 1, RequestedBy: "user:default/carol"},
	}}
	if Self(o, v1alpha1.ActionOrder, "user:default/carol") != "" {
		t.Error("carol did not place the order")
	}
	if !strings.Contains(Self(o, v1alpha1.ActionTeardown, "user:default/carol"), "asked for this teardown") {
		t.Error("carol asked for the teardown")
	}
	if !strings.Contains(Self(o, v1alpha1.ActionOrder, "user:default/alice"), "you placed") {
		t.Error("alice placed the order")
	}
}

func TestChangeRules(t *testing.T) {
	platform := []string{"group:default/platform"}
	mc := cluster(&v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "both", Groups: platform, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionOrder, v1alpha1.ActionTeardown}},
	}})
	if EnabledFor(mc, v1alpha1.ActionChange) {
		t.Error("a rule without change does not cover changes")
	}
	if r, why := Find(mc, v1alpha1.ActionChange, "user:default/a", platform, "vm"); r != nil || !strings.Contains(why, "actions: [change]") {
		t.Errorf("no change rule: %v %q", r, why)
	}
	mc.Spec.Approval.Rules = append(mc.Spec.Approval.Rules,
		v1alpha1.ApprovalRule{Name: "changes", Groups: platform, Actions: []v1alpha1.AutoMergeAction{v1alpha1.ActionChange}})
	if !EnabledFor(mc, v1alpha1.ActionChange) {
		t.Error("enabled")
	}
	if r, _ := Find(mc, v1alpha1.ActionChange, "user:default/a", platform, "vm"); r == nil || r.Name != "changes" {
		t.Errorf("change: %v", r)
	}

	o := &v1alpha1.Order{Spec: v1alpha1.OrderSpec{
		RequestedBy: "user:default/alice",
		Change:      &v1alpha1.ChangeRequest{Attempt: 1, RequestedBy: "user:default/carol"},
	}}
	for _, c := range []struct{ owner, by, want string }{
		{"", "", "identity"},
		{"", "user:default/carol", "asked for this change"},
		{"", "user:default/alice", "you placed"},
		{"user:default/bob", "user:default/bob", "yours"},
		{"", "user:default/dave", ""},
	} {
		got := SelfApprovalChange(o, c.owner, c.by)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
	if !strings.Contains(Self(o, v1alpha1.ActionChange, "user:default/carol"), "asked for this change") {
		t.Error("Self for a change")
	}
}
