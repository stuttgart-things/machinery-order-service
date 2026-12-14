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
	if r, why := Find(cluster(nil), "user:default/a", nil, "t"); r != nil || !strings.Contains(why, "not enabled") {
		t.Errorf("disabled: %v %q", r, why)
	}
	mc := cluster(&v1alpha1.Approval{Rules: []v1alpha1.ApprovalRule{
		{Name: "nobody"},
		{Name: "vms", Groups: []string{"group:default/platform"}, Templates: []string{"vm"}},
		{Name: "bob", Users: []string{"user:default/bob"}},
	}})
	if r, _ := Find(mc, "user:default/a", []string{"group:default/platform"}, "vm"); r == nil || r.Name != "vms" {
		t.Errorf("group: %v", r)
	}
	if r, why := Find(mc, "user:default/a", []string{"group:default/platform"}, "bucket"); r != nil ||
		!strings.Contains(why, "vms: template bucket not in [vm]") || !strings.Contains(why, "nobody: not for") {
		t.Errorf("template: %v %q", r, why)
	}
	if r, _ := Find(mc, "user:default/bob", nil, "bucket"); r == nil || r.Name != "bob" {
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
