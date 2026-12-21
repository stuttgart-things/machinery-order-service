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

// AllowsAction reports whether rule r lets its approvers decide the
// action; a rule without actions covers orders only (#101).
func AllowsAction(r v1alpha1.ApprovalRule, action v1alpha1.AutoMergeAction) bool {
	if len(r.Actions) == 0 {
		return action == v1alpha1.ActionOrder
	}
	return slices.Contains(r.Actions, action)
}

// EnabledFor reports whether the cluster has an approval rule for the
// action.
func EnabledFor(mc *v1alpha1.ManagementCluster, action v1alpha1.AutoMergeAction) bool {
	if !Enabled(mc) {
		return false
	}
	return slices.ContainsFunc(mc.Spec.Approval.Rules, func(r v1alpha1.ApprovalRule) bool { return AllowsAction(r, action) })
}

// DisabledFor is the refusal when the cluster has approval rules, but none
// for the action.
func DisabledFor(mc string, action v1alpha1.AutoMergeAction) string {
	switch action {
	case v1alpha1.ActionTeardown:
		return fmt.Sprintf("approving teardowns through the API is not enabled for this cluster (no rule of ManagementCluster %s has actions: [teardown]); merge or close the pull request in GitHub", mc)
	case v1alpha1.ActionChange:
		return fmt.Sprintf("approving changes through the API is not enabled for this cluster (no rule of ManagementCluster %s has actions: [change]); merge or close the pull request in GitHub", mc)
	}
	return Disabled(mc)
}

// Covers reports whether rule r covers the template.
func Covers(r v1alpha1.ApprovalRule, template string) bool {
	return len(r.Templates) == 0 || slices.Contains(r.Templates, template)
}

// Find returns the first rule of mc that lets by decide the action on an
// order of the template, or nil and why none does.
func Find(mc *v1alpha1.ManagementCluster, action v1alpha1.AutoMergeAction, by string, groups []string, template string) (*v1alpha1.ApprovalRule, string) {
	if !EnabledFor(mc, action) {
		return nil, DisabledFor(mc.Name, action)
	}
	var why []string
	for i := range mc.Spec.Approval.Rules {
		r := mc.Spec.Approval.Rules[i]
		switch {
		case !AllowsAction(r, action):
			why = append(why, fmt.Sprintf("%s: not for %ss", r.Name, action))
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

// Owner is the order's owner (user:… or group:…), "" if none: the owner
// parameter of the rendered order, else status.owner
// (docs/adr/0001-order-visibility.md).
func Owner(o *v1alpha1.Order) string {
	if owner := o.OwnerParameter(); owner != "" {
		return owner
	}
	return o.Status.Owner
}

// Self says why by may not approve the action on o as their own, ""
// when it is not theirs: SelfApproval for the order, SelfApprovalTeardown
// for its teardown.
func Self(o *v1alpha1.Order, action v1alpha1.AutoMergeAction, by string) string {
	switch action {
	case v1alpha1.ActionTeardown:
		return SelfApprovalTeardown(o, Owner(o), by)
	case v1alpha1.ActionChange:
		return SelfApprovalChange(o, Owner(o), by)
	}
	return SelfApproval(o, Owner(o), by)
}

// FindSelf returns the first rule of mc with selfApproval that lets by
// decide the action on an order of the template, or nil.
func FindSelf(mc *v1alpha1.ManagementCluster, action v1alpha1.AutoMergeAction, by string, groups []string, template string) *v1alpha1.ApprovalRule {
	if !Enabled(mc) {
		return nil
	}
	for i := range mc.Spec.Approval.Rules {
		r := mc.Spec.Approval.Rules[i]
		if r.SelfApproval && AllowsAction(r, action) && Allows(r, by, groups) && Covers(r, template) {
			return &r
		}
	}
	return nil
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

// SelfApprovalTeardown is SelfApproval for the teardown of o (#101): the
// orderer and the owner do not approve it, and neither does whoever asked
// for the teardown. Rejecting is fine: it withdraws the teardown.
func SelfApprovalTeardown(o *v1alpha1.Order, owner, by string) string {
	switch {
	case by == "":
		return "approving needs a caller identity"
	case o.Spec.Teardown != nil && by == o.Spec.Teardown.RequestedBy:
		return "you asked for this teardown: someone else approves it (rejecting withdraws it)"
	case by == o.Spec.RequestedBy:
		return "you placed this order: someone else approves its teardown"
	case owner == by:
		return "this order is yours (owner " + owner + "): someone else approves its teardown"
	}
	return ""
}

// SelfApprovalChange is SelfApproval for a change of o
// (docs/adr/0009-change-an-order.md): the orderer and the owner do not
// approve it, and neither does whoever asked for the change. Rejecting is
// fine: it withdraws the change.
func SelfApprovalChange(o *v1alpha1.Order, owner, by string) string {
	switch {
	case by == "":
		return "approving needs a caller identity"
	case o.Spec.Change != nil && by == o.Spec.Change.RequestedBy:
		return "you asked for this change: someone else approves it (rejecting withdraws it)"
	case by == o.Spec.RequestedBy:
		return "you placed this order: someone else approves its change"
	case owner == by:
		return "this order is yours (owner " + owner + "): someone else approves its change"
	}
	return ""
}
