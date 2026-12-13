// Package approval decides who may approve or reject an order through the
// API (docs/adr/0007-approval.md): a rule of the order's ManagementCluster
// (spec.approval.rules) names the approvers and the templates.
package approval

import (
	"fmt"
	"slices"
	"strings"

	v1alpha1 "github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/automerge"
)

// Disabled is the refusal when the cluster has no approval rules.
func Disabled(mc string) string {
	return fmt.Sprintf("approval through the API is not enabled for this cluster (ManagementCluster %s has no spec.approval.rules); merge or close the pull request in GitHub", mc)
}

// Enabled reports whether the cluster has approval rules.
func Enabled(mc *v1alpha1.ManagementCluster) bool {
	return mc != nil && mc.Spec.Approval != nil && len(mc.Spec.Approval.Rules) > 0
}

// Allows reports whether rule r lets by (with its groups) decide. A rule
// without users and groups allows nobody.
func Allows(r v1alpha1.ApprovalRule, by string, groups []string) bool {
	if by != "" && slices.Contains(r.Users, by) {
		return true
	}
	return slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(r.Groups, g) })
}

// Covers reports whether rule r covers the template.
func Covers(r v1alpha1.ApprovalRule, template string) bool {
	return len(r.Templates) == 0 || slices.Contains(r.Templates, template)
}

// Find returns the first rule of mc that lets by decide on an order of the
// template, or nil and why none does.
func Find(mc *v1alpha1.ManagementCluster, by string, groups []string, template string) (*v1alpha1.ApprovalRule, string) {
	if !Enabled(mc) {
		return nil, Disabled(mc.Name)
	}
	var why []string
	for i := range mc.Spec.Approval.Rules {
		r := mc.Spec.Approval.Rules[i]
		switch {
		case !Allows(r, by, groups):
			why = append(why, fmt.Sprintf("%s: not for %s", r.Name, by))
		case !Covers(r, template):
			why = append(why, fmt.Sprintf("%s: template %s not in %v", r.Name, template, r.Templates))
		default:
			return &r, ""
		}
	}
	return nil, strings.Join(why, "; ")
}

// Rule returns the rule of mc named name, or nil.
func Rule(mc *v1alpha1.ManagementCluster, name string) *v1alpha1.ApprovalRule {
	if !Enabled(mc) {
		return nil
	}
	for i := range mc.Spec.Approval.Rules {
		if mc.Spec.Approval.Rules[i].Name == name {
			return &mc.Spec.Approval.Rules[i]
		}
	}
	return nil
}

// Method is the merge method of an approved order: spec.approval.method,
// else the auto-merge method, else merge.
func Method(mc *v1alpha1.ManagementCluster) string {
	if ap := mc.Spec.Approval; ap != nil && ap.Method != "" {
		return ap.Method
	}
	return automerge.Method(mc.Spec.AutoMerge)
}

// SelfApproval says why by may not approve o, "" when nothing stands in
// the way: nobody approves an order they placed, or one placed for them
// (its owner is by's own user ref). Rejecting is fine: it withdraws the
// order.
func SelfApproval(o *v1alpha1.Order, owner, by string) string {
	switch {
	case by == "":
		return "approving needs a caller identity"
	case by == o.Spec.RequestedBy:
		return "you placed this order: someone else approves it (rejecting withdraws it)"
	case owner == by:
		return "this order is yours (owner " + owner + "): someone else approves it"
	}
	return ""
}
