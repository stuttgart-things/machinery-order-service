package v1alpha1

import (
	"encoding/json"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// Label and annotation keys an order carries, on the Order CR and on every
// document it writes to git (stuttgart-things/stuttgart-things#4296).
const (
	// OrderIDKey is the order ID: an annotation on every rendered document,
	// and a label on the XR and on the Order CR.
	OrderIDKey = "stuttgart-things.com/order-id"
	// RequestedByKey holds the orderer on the Order CR.
	RequestedByKey = "stuttgart-things.com/requested-by"
	// TemplateKey is the ClaimTemplate an order was rendered from, an
	// annotation on the order's XR document (#4823): it lets a recovered
	// Order name its template.
	TemplateKey = "stuttgart-things.com/template"
	// OwnerKey is the order's owner (user:… or group:…) on its XR
	// document; whoever it names may see the order.
	OwnerKey = "stuttgart-things.com/owner"
	// AdoptedByKey is who adopted a hand-written XR (user:default/<name>),
	// an annotation the adopt pull request adds to the XR document.
	AdoptedByKey = "stuttgart-things.com/adopted-by"
	// Finalizer keeps an Order until it is safe to forget it. Deleting an
	// Order never tears anything down.
	Finalizer = "order.machinery.stuttgart-things.com/finalizer"
	// UIDKey is the annotation in which the controller keeps the UID of the
	// Order it added the finalizer to. A backup tool (K10, Velero) restores
	// the finalizer and this annotation but neither the status nor the UID,
	// so an Order with the finalizer, no phase and another UID here lost its
	// status (#100).
	UIDKey = "order.machinery.stuttgart-things.com/uid"
	// ServiceRequester is the requester of what the service asks for
	// itself: the teardown of an expired order (#27, #30).
	ServiceRequester = "service:machinery-order-service"
)

// Phase is where an order stands, across git and the live side.
// +kubebuilder:validation:Enum=Ordered;Placed;WaitingForCapacity;PROpen;Merged;Applied;Recovered;Building;Ready;ChangePROpen;Changing;TeardownPROpen;TearingDown;Deleted;Cancelled;Failed;Dismissed
type Phase string

const (
	PhaseOrdered Phase = "Ordered"
	PhasePlaced  Phase = "Placed"
	// PhaseWaitingForCapacity: the order does not fit into its capacity
	// pool now (docs/adr/0010-wait-for-capacity.md); nothing is in git yet.
	// It goes back to Placed, and is delivered, once it fits.
	PhaseWaitingForCapacity Phase = "WaitingForCapacity"
	PhasePROpen             Phase = "PROpen"
	PhaseMerged             Phase = "Merged"
	PhaseApplied            Phase = "Applied"
	// PhaseRecovered: the Order was rebuilt from git after its CR was lost
	// (spec.recovered, docs/adr/0004-recover-adopt.md); it follows the live
	// XR from here like an applied order.
	PhaseRecovered Phase = "Recovered"
	PhaseBuilding  Phase = "Building"
	PhaseReady     Phase = "Ready"
	// PhaseChangePROpen: the change-claim pull request of spec.change is
	// open (docs/adr/0009-change-an-order.md).
	PhaseChangePROpen Phase = "ChangePROpen"
	// PhaseChanging: the change is merged; the order waits until Flux applied
	// it and the XR is ready again, then it is Ready.
	PhaseChanging Phase = "Changing"
	// PhaseTeardownPROpen: the teardown's delete-claim pull request is open
	// (docs/adr/0003-teardown.md).
	PhaseTeardownPROpen Phase = "TeardownPROpen"
	// PhaseTearingDown: the teardown is merged; the fleet repo's
	// delete-claim-xr.yaml deletes the XR, the order waits until machinery no
	// longer sees it.
	PhaseTearingDown Phase = "TearingDown"
	// PhaseDeleted: the XR is gone. After a teardown this is final; without
	// one (the XR was Ready and got lost) it is not terminal: should the XR
	// come back, the order follows it again.
	PhaseDeleted   Phase = "Deleted"
	PhaseCancelled Phase = "Cancelled"
	PhaseFailed    Phase = "Failed"
	// PhaseDismissed: a Failed or Cancelled order with nothing left (no file
	// on the base branch, no branch, no open pull request, no XR) that a
	// person closed (POST /api/v1/orders/{id}/dismiss). Final: the CR and
	// its history stay, the default lists leave it out.
	PhaseDismissed Phase = "Dismissed"
)

// Phases are all phases, in the order of the Enum marker above (a test
// keeps them in step).
var Phases = []Phase{
	PhaseOrdered, PhasePlaced, PhaseWaitingForCapacity, PhasePROpen, PhaseMerged, PhaseApplied,
	PhaseRecovered, PhaseBuilding, PhaseReady, PhaseChangePROpen,
	PhaseChanging, PhaseTeardownPROpen,
	PhaseTearingDown, PhaseDeleted, PhaseCancelled, PhaseFailed, PhaseDismissed,
}

// Terminal reports whether nothing moves an order out of the phase any more.
func (p Phase) Terminal() bool {
	return p == PhaseCancelled || p == PhaseFailed || p == PhaseDismissed
}

// Dismissable reports whether a dismiss may close an order in the phase.
func (p Phase) Dismissable() bool {
	return p == PhaseFailed || p == PhaseCancelled
}

// Teardownable reports whether a teardown may start from the phase: the
// order's files are on the base branch and no teardown runs.
func (p Phase) Teardownable() bool {
	switch p {
	case PhaseMerged, PhaseApplied, PhaseRecovered, PhaseBuilding, PhaseReady, PhaseDeleted:
		return true
	}
	return false
}

// Changeable reports whether a change may start from the phase
// (docs/adr/0009-change-an-order.md): only a Ready order.
func (p Phase) Changeable() bool {
	return p == PhaseReady
}

// BeforeMerge reports whether the order's files are not on the default
// branch yet, so cancelling it only closes its pull request.
func (p Phase) BeforeMerge() bool {
	return p == "" || p == PhaseOrdered || p == PhasePlaced || p == PhaseWaitingForCapacity || p == PhasePROpen
}

// DeliveryMode is how the files reach git.
// +kubebuilder:validation:Enum=pullRequest
type DeliveryMode string

const (
	// DeliveryPullRequest opens a pull request against the base branch.
	DeliveryPullRequest DeliveryMode = "pullRequest"
)

// PlacedByService is Placement.PlacedBy of an order the service placed.
const PlacedByService = "service"

// Placement says where an order goes.
type Placement struct {
	// ManagementCluster is the name of the ManagementCluster that applies the
	// order. The first version knows pinned placement only, so it is required.
	// +kubebuilder:validation:MinLength=1
	ManagementCluster string `json:"managementCluster"`
	// PlacedBy is "service" when the orderer named no management cluster
	// and the service chose it (docs/adr/0005-placement.md); empty when the
	// orderer named it.
	// +kubebuilder:validation:Enum=service
	// +optional
	PlacedBy string `json:"placedBy,omitempty"`
	// InfraTarget is the infrastructure the order lands on (later, with the
	// scheduler); informational for now.
	// +optional
	InfraTarget string `json:"infraTarget,omitempty"`
}

// OrderSpec is what was ordered. Only Cancel, Teardown, Decision, Change,
// Revisions (appended) and an extension of Lifetime change after the
// intake.
//
// +kubebuilder:validation:XValidation:rule="self.template == oldSelf.template && self.placement == oldSelf.placement",message="template and placement are immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.rendered) || (has(self.rendered) && self.rendered == oldSelf.rendered)",message="rendered is immutable once set"
// +kubebuilder:validation:XValidation:rule="has(self.autoMerge) == has(oldSelf.autoMerge) && (!has(self.autoMerge) || self.autoMerge == oldSelf.autoMerge)",message="autoMerge is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.lifetime) == has(oldSelf.lifetime) && (!has(self.lifetime) || (self.lifetime.requested == oldSelf.lifetime.requested && self.lifetime.expiresAt >= oldSelf.lifetime.expiresAt && has(self.lifetime.limit) == has(oldSelf.lifetime.limit) && (!has(oldSelf.lifetime.startedAt) || (has(self.lifetime.startedAt) && self.lifetime.startedAt >= oldSelf.lifetime.startedAt)) && (!has(self.lifetime.limit) || self.lifetime.limit == oldSelf.lifetime.limit || (self.lifetime.limit > oldSelf.lifetime.limit && has(self.lifetime.startedAt) && (!has(oldSelf.lifetime.startedAt) || self.lifetime.startedAt > oldSelf.lifetime.startedAt)))))",message="lifetime is fixed at intake; an extension only moves expiresAt later, up to limit; limit moves only with a later startedAt"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.decision) || (has(self.decision) && (self.decision == oldSelf.decision || (oldSelf.decision.decision == 'Approved' && self.decision.decision == 'Rejected')))",message="decision is immutable once set; only an approval may be followed by a rejection"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.teardown) || !has(oldSelf.teardown.decision) || (has(self.teardown) && (self.teardown.attempt != oldSelf.teardown.attempt || (has(self.teardown.decision) && (self.teardown.decision == oldSelf.teardown.decision || (oldSelf.teardown.decision.decision == 'Approved' && self.teardown.decision.decision == 'Rejected')))))",message="teardown.decision is immutable once set within an attempt; only an approval may be followed by a rejection"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.change) || !has(oldSelf.change.decision) || (has(self.change) && (self.change.attempt != oldSelf.change.attempt || (has(self.change.decision) && (self.change.decision == oldSelf.change.decision || (oldSelf.change.decision.decision == 'Approved' && self.change.decision.decision == 'Rejected')))))",message="change.decision is immutable once set within an attempt; only an approval may be followed by a rejection"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.revisions) || (has(self.revisions) && size(self.revisions) >= size(oldSelf.revisions))",message="revisions are only appended"
type OrderSpec struct {
	// Template is the claim-machinery-api ClaimTemplate to render.
	// +kubebuilder:validation:MinLength=1
	Template string `json:"template"`
	// Parameters are the template parameters as the orderer gave them, a JSON
	// object. The service adds order_id, management_cluster, source_path and
	// environment_config from the placement.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	Parameters *runtime.RawExtension `json:"parameters,omitempty"`
	// RequestedBy is the orderer (user:default/<name>), taken from the token.
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// RequestedByGroups are the orderer's Backstage groups when the order came
	// in (from the token's roles). The UI groups orders by them when the
	// order names no owner; visibility does not use them (ADR 0001).
	// +optional
	// +listType=set
	RequestedByGroups []string `json:"requestedByGroups,omitempty"`
	// Reason is a free-text note from the orderer, shown in the PR body.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Reason string `json:"reason,omitempty"`
	// Placement pins the order to a management cluster.
	Placement Placement `json:"placement"`
	// Rendered is the order as the API rendered it at intake, with the
	// orderer's token (so claim-machinery-api bound requested_by/owner to the
	// login). When it is empty, the controller renders with the service's own
	// identity and keeps the result in status.rendered.
	// +optional
	Rendered *Rendered `json:"rendered,omitempty"`
	// Delivery is how the files reach git.
	// +kubebuilder:default=pullRequest
	// +optional
	Delivery DeliveryMode `json:"delivery,omitempty"`
	// Cancel asks to withdraw the order. Before the merge the pull request is
	// closed and the order ends Cancelled; after the merge it is refused
	// (spec.teardown removes a merged order, docs/adr/0003-teardown.md).
	// +optional
	Cancel bool `json:"cancel,omitempty"`
	// AutoMerge is set when the orderer asked the service to merge the pull
	// request itself and a rule of the ManagementCluster allowed it at intake
	// (docs/adr/0002-auto-merge.md). Unset: a human merges.
	// +optional
	AutoMerge *OrderAutoMerge `json:"autoMerge,omitempty"`
	// Lifetime is how long the order lives (#30,
	// docs/adr/0008-order-lifetime.md): set at intake from the orderer's
	// lifetime or the ManagementCluster's default. Once expiresAt is reached
	// the order is cancelled before its merge, or the service asks for its
	// teardown after it. POST /api/v1/orders/{id}/extend moves expiresAt
	// later, up to limit. Unset: no expiry (spec.autoMerge.expiresAt aside).
	// +optional
	Lifetime *OrderLifetime `json:"lifetime,omitempty"`
	// Teardown asks to remove what the order built, through a delete-claim
	// pull request (docs/adr/0003-teardown.md). Set by
	// POST /api/v1/orders/{id}/teardown; a new request raises Attempt.
	// +optional
	Teardown *TeardownRequest `json:"teardown,omitempty"`
	// Decision is an approval or rejection through the API while the pull
	// request is open (POST /api/v1/orders/{id}/approve|reject,
	// docs/adr/0007-approval.md). Approved: the service merges the pull
	// request once its checks pass; Rejected: it closes it and the order
	// ends Cancelled.
	// +optional
	Decision *OrderDecision `json:"decision,omitempty"`
	// Change asks to change what the order built, through a change-claim
	// pull request (docs/adr/0009-change-an-order.md). Set by
	// POST /api/v1/orders/{id}/change together with its revision; a new
	// request raises Attempt.
	// +optional
	Change *ChangeRequest `json:"change,omitempty"`
	// Revisions are the renders of the changes, one per change attempt,
	// appended and never edited. spec.rendered stays what was ordered;
	// status.revision names the revision that is in git
	// (EffectiveRendered).
	// +optional
	// +listType=map
	// +listMapKey=attempt
	Revisions []Revision `json:"revisions,omitempty"`
	// Recovered is set when the Order was rebuilt from git instead of
	// ordered (POST /api/v1/recover, docs/adr/0004-recover-adopt.md):
	// spec.rendered holds the files as they are on the base branch, and the
	// order starts in phase Recovered.
	// +optional
	Recovered *RecoveredFrom `json:"recovered,omitempty"`
	// Adopted is set when the Order takes over a hand-written XR
	// (POST /api/v1/adopt, docs/adr/0004-recover-adopt.md): spec.rendered
	// is the XR's file with only the order-id label and annotation and the
	// template annotation added; the pull request replaces that file.
	// +optional
	Adopted *AdoptedFrom `json:"adopted,omitempty"`
}

// AdoptedFrom is the hand-written XR an Order took over.
type AdoptedFrom struct {
	// Path is the XR's file.
	Path string `json:"path"`
	// ContentSHA256 is the hex SHA-256 of the file as it was when adopted:
	// the pull request is refused when the file changed since.
	ContentSHA256 string `json:"contentSHA256"`
	// XRScope is the XR's scope as machinery saw it when adopted (Cluster
	// or Namespaced); empty when unknown. A cluster-scoped XR is followed
	// without a namespace, whatever its file says (#45).
	// +kubebuilder:validation:Enum=Cluster;Namespaced
	// +optional
	XRScope string `json:"xrScope,omitempty"`
	// By is who adopted it (user:default/<name>).
	// +optional
	By string `json:"by,omitempty"`
	// At is when.
	At metav1.Time `json:"at"`
}

// RecoveredTeardown is the open teardown pull request a recovered Order
// picks up.
type RecoveredTeardown struct {
	PullRequest PullRequest `json:"pullRequest"`
	Branch      string      `json:"branch"`
	// CommitSHA is the branch head.
	// +optional
	CommitSHA string `json:"commitSHA,omitempty"`
}

// RecoveredFrom is where a recovered Order was found.
type RecoveredFrom struct {
	// Path is the XR's file on the base branch.
	Path string `json:"path"`
	// CommitSHA is the commit on the base branch that brought the order in
	// (its Order-Id trailer); empty when none was found.
	// +optional
	CommitSHA string `json:"commitSHA,omitempty"`
	// PullRequest is the order's pull request, when one was found: merged,
	// or open (state open, the order was not merged yet: the Order starts
	// in PROpen; CommitSHA is then the branch head).
	// +optional
	PullRequest *PullRequest `json:"pullRequest,omitempty"`
	// Branch is the open pull request's branch.
	// +optional
	Branch string `json:"branch,omitempty"`
	// Teardown is an open delete-claim pull request of the order: the
	// Order starts in TeardownPROpen (spec.teardown is attempt 1).
	// +optional
	Teardown *RecoveredTeardown `json:"teardown,omitempty"`
	// XRScope is the XR's scope as machinery saw it when recovered (Cluster
	// or Namespaced); empty when unknown (#45).
	// +kubebuilder:validation:Enum=Cluster;Namespaced
	// +optional
	XRScope string `json:"xrScope,omitempty"`
	// By is who asked for the recovery (user:default/<name>).
	// +optional
	By string `json:"by,omitempty"`
	// At is when the Order was recovered.
	At metav1.Time `json:"at"`
}

// Decisions of OrderDecision.
const (
	DecisionApproved = "Approved"
	DecisionRejected = "Rejected"
)

// OrderDecision is who approved or rejected an order's pull request
// through the API, and why.
type OrderDecision struct {
	// +kubebuilder:validation:Enum=Approved;Rejected
	Decision string `json:"decision"`
	// By is the approver or rejecter (user:default/<name>), from the token.
	By string      `json:"by"`
	At metav1.Time `json:"at"`
	// Rule is the ManagementCluster's approval rule that allowed it; empty
	// when the orderer rejected their own order.
	// +optional
	Rule string `json:"rule,omitempty"`
	// Comment is the approver's comment or the rejection's reason.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Comment string `json:"comment,omitempty"`
	// CommitSHA is the order's commit (status.delivery.commitSHA) when it
	// was approved: the service merges only while the pull request's head
	// is this commit, so nothing pushed after the approval is merged
	// unseen.
	// +optional
	CommitSHA string `json:"commitSHA,omitempty"`
}

// TeardownRequest is one request to tear an order down.
type TeardownRequest struct {
	// Attempt numbers the requests; status.teardown.attempt says which one
	// the status is about.
	// +kubebuilder:validation:Minimum=1
	Attempt int `json:"attempt"`
	// RequestedBy is who asked (user:default/<name>).
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// +optional
	RequestedAt *metav1.Time `json:"requestedAt,omitempty"`
	// Reason is shown in the pull request body.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Reason string `json:"reason,omitempty"`
	// AutoMerge names the rule that allowed the service to merge the
	// teardown pull request itself. Unset: a human merges.
	// +optional
	AutoMerge *OrderAutoMerge `json:"autoMerge,omitempty"`
	// Decision is an approval or rejection of this attempt's delete-claim
	// pull request through the API while it is open
	// (POST /api/v1/orders/{id}/approve|reject in TeardownPROpen, #101,
	// docs/adr/0007-approval.md). Approved: the service merges it once its
	// checks pass; Rejected: it closes it and the order goes back to the
	// phase the teardown started from. CommitSHA is the teardown's commit.
	// +optional
	Decision *OrderDecision `json:"decision,omitempty"`
}

// ChangeRequest is one request to change an order
// (docs/adr/0009-change-an-order.md).
type ChangeRequest struct {
	// Attempt numbers the requests; spec.revisions holds the render of each
	// attempt and status.change.attempt says which one the status is about.
	// +kubebuilder:validation:Minimum=1
	Attempt int `json:"attempt"`
	// RequestedBy is who asked (user:default/<name>).
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// +optional
	RequestedAt *metav1.Time `json:"requestedAt,omitempty"`
	// Reason is shown in the pull request body.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Reason string `json:"reason,omitempty"`
	// Parameters are the changed parameters only, as the caller gave them.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	Parameters *runtime.RawExtension `json:"parameters,omitempty"`
	// AutoMerge names the rule that allowed the service to merge the change
	// pull request itself (a rule with actions: [change]). Unset: a human
	// or an approver decides.
	// +optional
	AutoMerge *OrderAutoMerge `json:"autoMerge,omitempty"`
	// Decision is an approval or rejection of this attempt's change pull
	// request through the API while it is open (POST
	// /api/v1/orders/{id}/approve|reject in ChangePROpen). Approved: the
	// service merges it once its checks pass; Rejected: it closes it and
	// the order goes back to the phase the change started from.
	// +optional
	Decision *OrderDecision `json:"decision,omitempty"`
	// Run is when the one-shot resize run applies a VM's new size in the
	// guest (restart, then grow partition, LVM and filesystems;
	// docs/adr/0009-change-an-order.md "The VM resize run"). Decided when
	// the change is asked for; unset for a kind without a run.
	// +optional
	Run *ChangeRun `json:"run,omitempty"`
}

// Reboot modes of a resize run, as the fleet repo's claim-change.py names
// them.
const (
	RebootNow     = "now"
	RebootEvening = "evening"
	RebootAt      = "at"
	RebootNone    = "none"
)

// ChangeRun is the window of a VM resize run.
type ChangeRun struct {
	// Reboot is now (right after the merge), evening (19:00-22:00
	// Europe/Berlin), at (from notBefore) or none (no run: the VM's owner
	// restarts it and grows its filesystems).
	// +kubebuilder:validation:Enum=now;evening;at;none
	Reboot string `json:"reboot"`
	// NotBefore and Expires bound the run (UTC); unset with reboot none.
	// +optional
	NotBefore *metav1.Time `json:"notBefore,omitempty"`
	// +optional
	Expires *metav1.Time `json:"expires,omitempty"`
}

// Revision is the render of one change attempt. Immutable once written.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="a revision is immutable"
type Revision struct {
	// Attempt is the spec.change.attempt this revision belongs to.
	// +kubebuilder:validation:Minimum=1
	Attempt int `json:"attempt"`
	// Rendered are the order's files as the change writes them, and the
	// parameters after the change.
	Rendered Rendered `json:"rendered"`
}

// ChangeStatus is where the change of spec.change stands.
type ChangeStatus struct {
	// Attempt is the spec.change.attempt this status is about.
	Attempt int `json:"attempt"`
	// FromPhase is the phase the order was in when the change started; a
	// withdrawn or failed change leaves the order there.
	// +optional
	FromPhase Phase `json:"fromPhase,omitempty"`
	// Outcome is empty while the change runs, Withdrawn when its pull
	// request was closed unmerged, Failed when it could not be delivered,
	// Changed once it is applied and the XR is ready.
	// +optional
	// +kubebuilder:validation:Enum=Withdrawn;Failed;Changed
	Outcome string `json:"outcome,omitempty"`
	// Delivery is the change's pull request.
	// +optional
	Delivery *DeliveryStatus `json:"delivery,omitempty"`
	// Run is the resize run file the change pull request writes, empty
	// without one.
	// +optional
	Run string `json:"run,omitempty"`
	// RunNote says why the change writes no resize run although the size
	// changes (reboot none, a name too long, no run template in the
	// repository).
	// +optional
	RunNote string `json:"runNote,omitempty"`
}

// Change outcomes.
const (
	ChangeWithdrawn = "Withdrawn"
	ChangeFailed    = "Failed"
	ChangeChanged   = "Changed"
)

// ChangePending reports whether spec.change asks for a change the
// controller has not started yet.
func (o *Order) ChangePending() bool {
	c := o.Spec.Change
	return c != nil && (o.Status.Change == nil || o.Status.Change.Attempt != c.Attempt)
}

// ChangeRunning reports whether a change was asked for or started and has
// no outcome yet.
func (o *Order) ChangeRunning() bool {
	return o.ChangePending() || (o.Status.Change != nil && o.Status.Change.Outcome == "")
}

// RevisionFor is the revision of a change attempt, nil if there is none.
func (o *Order) RevisionFor(attempt int) *Revision {
	for i := range o.Spec.Revisions {
		if o.Spec.Revisions[i].Attempt == attempt {
			return &o.Spec.Revisions[i]
		}
	}
	return nil
}

// TeardownStatus is where the teardown of spec.teardown stands.
type TeardownStatus struct {
	// Attempt is the spec.teardown.attempt this status is about.
	Attempt int `json:"attempt"`
	// FromPhase is the phase the order was in when the teardown started; a
	// withdrawn teardown goes back to it.
	// +optional
	FromPhase Phase `json:"fromPhase,omitempty"`
	// Outcome is empty while the teardown runs, Withdrawn when its pull
	// request was closed unmerged, Failed when it could not be delivered,
	// Deleted once the XR is gone.
	// +optional
	// +kubebuilder:validation:Enum=Withdrawn;Failed;Deleted
	Outcome string `json:"outcome,omitempty"`
	// Delivery is the teardown's pull request.
	// +optional
	Delivery *DeliveryStatus `json:"delivery,omitempty"`
}

// Teardown outcomes.
const (
	TeardownWithdrawn = "Withdrawn"
	TeardownFailed    = "Failed"
	TeardownDeleted   = "Deleted"
)

// TeardownPending reports whether spec.teardown asks for a teardown the
// controller has not started yet.
func (o *Order) TeardownPending() bool {
	t := o.Spec.Teardown
	return t != nil && (o.Status.Teardown == nil || o.Status.Teardown.Attempt != t.Attempt)
}

// TeardownRunning reports whether a teardown was asked for or started and
// has no outcome yet.
func (o *Order) TeardownRunning() bool {
	return o.TeardownPending() || (o.Status.Teardown != nil && o.Status.Teardown.Outcome == "")
}

// TornDown reports whether a teardown deleted what the order built.
func (o *Order) TornDown() bool {
	return o.Status.Teardown != nil && o.Status.Teardown.Outcome == TeardownDeleted
}

// OrderAutoMerge records which rule allowed the auto-merge.
type OrderAutoMerge struct {
	// Rule is the name of the ManagementCluster's auto-merge rule.
	// +kubebuilder:validation:MinLength=1
	Rule string `json:"rule"`
	// ExpiresAt is when the order runs out: intake time plus the rule's
	// maxLifetime, fixed at intake. The controller then tears the order down
	// (or cancels it before the merge). Unset: no limit.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// OrderLifetime is the lifetime of an order (#30).
//
// +kubebuilder:validation:XValidation:rule="!has(self.limit) || self.expiresAt <= self.limit",message="expiresAt must not be after limit"
type OrderLifetime struct {
	// Requested is the lifetime asked for at intake: the orderer's, else
	// the cluster's default. An extension without a duration extends by it.
	Requested metav1.Duration `json:"requested"`
	// Source is where Requested came from: orderer or default.
	// +kubebuilder:validation:Enum=orderer;default
	// +optional
	Source string `json:"source,omitempty"`
	// Rule is the ManagementCluster's lifetime rule that applied, if any.
	// +optional
	Rule string `json:"rule,omitempty"`
	// ExpiresAt is when the order runs out; extensions move it later.
	ExpiresAt metav1.Time `json:"expiresAt"`
	// Limit is the latest ExpiresAt an extension may reach: the intake plus
	// the policy's max, fixed at intake. Unset: no limit.
	// +optional
	Limit *metav1.Time `json:"limit,omitempty"`
	// StartedAt is when the lifetime started to count, when that was not
	// the intake: an order in a capacity pool starts anew when it leaves
	// the queue and when it is Ready for the first time; ExpiresAt and
	// Limit move along (docs/adr/0010-wait-for-capacity.md).
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// Extensions are the extensions, oldest first.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=100
	Extensions []LifetimeExtension `json:"extensions,omitempty"`
}

// LifetimeExtension is one extension of an order's lifetime.
type LifetimeExtension struct {
	// By is who extended it (user:default/<name>).
	// +optional
	By string      `json:"by,omitempty"`
	At metav1.Time `json:"at"`
	// From is ExpiresAt before the extension, To after it.
	From metav1.Time `json:"from"`
	To   metav1.Time `json:"to"`
}

// LifetimeStatus is what the controller did about the lifetime.
type LifetimeStatus struct {
	// WarnedFor is the expiresAt the last warning was about; an extension
	// arms the warning again.
	// +optional
	WarnedFor *metav1.Time `json:"warnedFor,omitempty"`
	// Extensions is how many of spec.lifetime.extensions are in the
	// history.
	// +optional
	Extensions int `json:"extensions,omitempty"`
	// Reminders counts the reminders about the open teardown pull request
	// of an expired order (attempt ReminderAttempt).
	// +optional
	Reminders int `json:"reminders,omitempty"`
	// +optional
	ReminderAttempt int `json:"reminderAttempt,omitempty"`
	// +optional
	RemindedAt *metav1.Time `json:"remindedAt,omitempty"`
}

// LifetimePaused reports whether the order's lifetime does not count now:
// it waits for capacity, or it left the queue and its lifetime was not
// started anew yet (docs/adr/0010-wait-for-capacity.md).
func (o *Order) LifetimePaused() bool {
	lt, c := o.Spec.Lifetime, o.Status.Capacity
	if lt == nil {
		return false
	}
	if o.Status.Phase == PhaseWaitingForCapacity {
		return true
	}
	return c != nil && c.WaitingSince != nil && c.AdmittedAt != nil && (lt.StartedAt == nil || lt.StartedAt.Before(c.AdmittedAt))
}

// ExpiresAt is when the order runs out, nil when it does not: the earlier
// of its lifetime (spec.lifetime, unless LifetimePaused) and its auto-merge
// rule's maxLifetime (spec.autoMerge.expiresAt).
func (o *Order) ExpiresAt() *metav1.Time {
	var e *metav1.Time
	if am := o.Spec.AutoMerge; am != nil && am.ExpiresAt != nil {
		e = am.ExpiresAt
	}
	if lt := o.Spec.Lifetime; lt != nil && !o.LifetimePaused() && (e == nil || lt.ExpiresAt.Before(e)) {
		e = &lt.ExpiresAt
	}
	return e
}

// ExpiresByLifetime reports whether ExpiresAt is the order's lifetime
// rather than its auto-merge rule's maxLifetime.
func (o *Order) ExpiresByLifetime() bool {
	e := o.ExpiresAt()
	return e != nil && o.Spec.Lifetime != nil && e.Equal(&o.Spec.Lifetime.ExpiresAt)
}

// ExpiredAt reports whether the order ran out by now.
func (o *Order) ExpiredAt(now time.Time) bool {
	e := o.ExpiresAt()
	return e != nil && !now.Before(e.Time)
}

// RenderedFile is one file of the rendered order.
type RenderedFile struct {
	// Path is relative to the repository root.
	Path string `json:"path"`
	// Content is the file as written.
	Content string `json:"content"`
}

// Rendered is the order as claim-machinery-api rendered it.
type Rendered struct {
	// Parameters are the parameters sent to claim-machinery-api, a JSON
	// object.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	Parameters *runtime.RawExtension `json:"parameters,omitempty"`
	// EffectiveParameters are the parameters the template was rendered
	// with, as claim-machinery-api answered them (v0.52.0+): Parameters
	// plus what the orderer's profile and the template filled in
	// (defaults, fixed and hidden values). The usage text reads them over
	// Parameters, so a profile default that differs from the template's
	// is described as rendered. Empty with an older claim-machinery-api.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	EffectiveParameters *runtime.RawExtension `json:"effectiveParameters,omitempty"`
	// Files are the files the order writes, in render order.
	Files []RenderedFile `json:"files"`
	// RenderedAt is when it was rendered.
	RenderedAt metav1.Time `json:"renderedAt"`
	// Usage is the ClaimTemplate's spec.usage when it was rendered
	// (claim-machinery-api#198): the template part of status.usage, a Go
	// text/template like the ManagementCluster's spec.usage.
	// +optional
	// +kubebuilder:validation:MaxLength=16384
	Usage string `json:"usage,omitempty"`
	// PlatformUsage is the ClaimTemplate's spec.platformUsage when it was
	// rendered (claim-machinery-api#200): the platform-facing template
	// part (#81).
	// +optional
	// +kubebuilder:validation:MaxLength=16384
	PlatformUsage string `json:"platformUsage,omitempty"`
}

// Scopes of an XR (ObjectRef.Scope).
const (
	ScopeCluster    = "Cluster"
	ScopeNamespaced = "Namespaced"
)

// ObjectRef names the XR the order creates.
type ObjectRef struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	// Namespace is the XR's namespace; empty for a cluster-scoped XR.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// Scope is Cluster or Namespaced once the service knows it (machinery
	// answered); empty = unknown. With Scope unknown and a namespace set, a
	// lookup that finds nothing tries once without the namespace, and takes
	// only a cluster-scoped object (#45).
	// +kubebuilder:validation:Enum=Cluster;Namespaced
	// +optional
	Scope string `json:"scope,omitempty"`
}

// PullRequest is the pull request that delivers the order.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	// State is open, closed or merged.
	State string `json:"state"`
}

// DeliveryStatus is the git side of an order.
type DeliveryStatus struct {
	// Repository is owner/name.
	Repository string `json:"repository,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Branch     string `json:"branch,omitempty"`
	// CommitSHA is the commit on Branch with the order's files.
	CommitSHA string `json:"commitSHA,omitempty"`
	// +optional
	PullRequest *PullRequest `json:"pullRequest,omitempty"`
	// MergeSHA is the commit on the base branch that brought the files in.
	MergeSHA string `json:"mergeSHA,omitempty"`
	// Kustomizations are the kustomization.yaml files the order appended to.
	// +optional
	Kustomizations []string `json:"kustomizations,omitempty"`
}

// FluxStatus is whether Flux on the management cluster applied the merge.
type FluxStatus struct {
	// LastAppliedRevision of the management cluster's Kustomization, as
	// machinery reports it (e.g. main@sha1:<sha>).
	LastAppliedRevision string `json:"lastAppliedRevision,omitempty"`
	// +optional
	AppliedAt *metav1.Time `json:"appliedAt,omitempty"`
}

// UsageStatus is the rendered usage text of an order.
type UsageStatus struct {
	// Text is Markdown, the user-facing parts joined (#81). It never holds
	// secrets, only where to get them.
	Text string `json:"text"`
	// RenderedAt is when Text last changed.
	RenderedAt metav1.Time `json:"renderedAt"`
	// Error is why the cluster's usage template could not be rendered;
	// Text then holds only the runtime part.
	// +optional
	Error string `json:"error,omitempty"`
	// Parts are the parts, in that order: the template's, the cluster's,
	// the runtime part, each user-facing or platform-facing (Audience).
	// Text is the user-facing ones joined, the one text for clients that
	// do not show them apart. The API gives platform parts only to admins
	// and the USAGE_PLATFORM_ROLES (#81).
	// +optional
	// +listType=atomic
	Parts []UsagePart `json:"parts,omitempty"`
}

// UsagePart is one part of an order's usage text.
type UsagePart struct {
	// Kind is where the part comes from: the ClaimTemplate's spec.usage
	// (template), the ManagementCluster's (cluster) or the service
	// (runtime: the XR and its live status).
	// +kubebuilder:validation:Enum=template;cluster;runtime
	Kind string `json:"kind"`
	// Audience is who the part is for: user (whoever consumes what the
	// order built; also when empty) or platform (#81).
	// +optional
	// +kubebuilder:validation:Enum=user;platform
	Audience string `json:"audience,omitempty"`
	// Title is a plain-text heading, e.g. "Access to machinery-labul".
	// +optional
	Title string `json:"title,omitempty"`
	// Text is Markdown, like UsageStatus.Text.
	Text string `json:"text"`
}

// LiveStatus is the XR as machinery sees it.
type LiveStatus struct {
	Found         bool   `json:"found"`
	Ready         bool   `json:"ready"`
	StatusMessage string `json:"statusMessage,omitempty"`
	// Address is machinery's connection details (for a VM, its IP).
	Address string `json:"address,omitempty"`
	// Info are machinery's extra status fields.
	// +optional
	Info map[string]string `json:"info,omitempty"`
	// +optional
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
	// LastSeenAt is when machinery last saw the XR. Once it is gone, address
	// and info keep what it reported then.
	// +optional
	LastSeenAt *metav1.Time `json:"lastSeenAt,omitempty"`
}

// Events of a timeline entry (PhaseTransition.Event).
const (
	// EventAwaitingApproval: the pull request is open on a cluster with
	// spec.approval; it waits for an approval (docs/adr/0007-approval.md).
	EventAwaitingApproval = "AwaitingApproval"
	// EventApproved: someone approved the order (a note in PROpen).
	EventApproved = "Approved"
	// EventRejected: someone rejected the order (the Cancelled entry).
	EventRejected = "Rejected"
	// EventTeardownAwaitingApproval: the teardown pull request is open on a
	// cluster whose approval rules cover teardowns (#101).
	EventTeardownAwaitingApproval = "TeardownAwaitingApproval"
	// EventTeardownApproved: someone approved the teardown (a note in
	// TeardownPROpen).
	EventTeardownApproved = "TeardownApproved"
	// EventTeardownRejected: someone rejected the teardown (the entry of
	// the phase the order goes back to).
	EventTeardownRejected = "TeardownRejected"
	// EventChangeAwaitingApproval: the ChangePROpen entry of an order whose
	// cluster has an approval rule for changes (docs/adr/0009-change-an-order.md).
	EventChangeAwaitingApproval = "ChangeAwaitingApproval"
	// EventChangeApproved: someone approved the change (a note in
	// ChangePROpen).
	EventChangeApproved = "ChangeApproved"
	// EventChangeRejected: someone rejected the change (the entry of the
	// phase the order goes back to).
	EventChangeRejected = "ChangeRejected"
	// EventChanged: the change is applied and the XR is ready again (the
	// Ready entry after Changing).
	EventChanged = "Changed"
	// EventChangeWithdrawn: the change pull request was closed without a
	// merge, or lost; the order is back where the change started.
	EventChangeWithdrawn = "ChangeWithdrawn"
	// EventExpiryWarning: the order runs out soon (a note, #30).
	EventExpiryWarning = "ExpiryWarning"
	// EventExtended: someone extended the order's lifetime (a note).
	EventExtended = "Extended"
	// EventExpiryWithdrawn: the service closed its own teardown pull
	// request because the lifetime was extended (the entry of the phase
	// the order goes back to; not announced, Extended was).
	EventExpiryWithdrawn = "ExpiryWithdrawn"
	// EventExpiryReminder: the teardown pull request of an expired order is
	// still open (a note in TeardownPROpen).
	EventExpiryReminder = "ExpiryReminder"
	// EventWaitingForCapacity: the order does not fit now and waits (the
	// WaitingForCapacity entry, docs/adr/0010-wait-for-capacity.md).
	EventWaitingForCapacity = "WaitingForCapacity"
	// EventCapacityAvailable: a waiting order fits and is delivered (the
	// Placed entry after WaitingForCapacity).
	EventCapacityAvailable = "CapacityAvailable"
)

// CapacityStatus is where an order stands in its capacity pool.
type CapacityStatus struct {
	// Pool is the ManagementCluster's spec.capacity pool.
	Pool string `json:"pool"`
	// Demand is what the order takes from it.
	// +optional
	Demand Resources `json:"demand,omitempty"`
	// WaitingSince is when it started to wait; unset when it never did.
	// +optional
	WaitingSince *metav1.Time `json:"waitingSince,omitempty"`
	// Deadline is when a waiting order is cancelled (the pool's maxWait).
	// +optional
	Deadline *metav1.Time `json:"deadline,omitempty"`
	// Position in the pool's queue while it waits, from 1.
	// +optional
	Position int `json:"position,omitempty"`
	// Reason is what it waits for.
	// +optional
	Reason string `json:"reason,omitempty"`
	// AdmittedAt is when it got its place in the pool. From then on it
	// counts, until it is gone.
	// +optional
	AdmittedAt *metav1.Time `json:"admittedAt,omitempty"`
}

// PhaseTransition is one step of the order's timeline.
type PhaseTransition struct {
	Phase   Phase       `json:"phase"`
	Time    metav1.Time `json:"time"`
	Message string      `json:"message,omitempty"`
	// Event names what happened beyond the phase (AwaitingApproval,
	// Approved, Rejected, and the same for teardowns), so notifications can
	// tell them apart.
	// +kubebuilder:validation:Enum=AwaitingApproval;Approved;Rejected;TeardownAwaitingApproval;TeardownApproved;TeardownRejected;ChangeAwaitingApproval;ChangeApproved;ChangeRejected;Changed;ChangeWithdrawn;ExpiryWarning;Extended;ExpiryWithdrawn;ExpiryReminder;WaitingForCapacity;CapacityAvailable
	// +optional
	Event string `json:"event,omitempty"`
}

// OrderStatus is where the order stands.
type OrderStatus struct {
	// OrderID is the order ID, the same as the Order's name.
	OrderID string `json:"orderID,omitempty"`
	// +optional
	Phase Phase `json:"phase,omitempty"`
	// Message explains the phase, or the last error.
	// +optional
	Message string `json:"message,omitempty"`
	// Placement is where the order went.
	// +optional
	Placement *Placement `json:"placement,omitempty"`
	// Rendered is set when the controller rendered the order (spec.rendered
	// was empty).
	// +optional
	Rendered *Rendered `json:"rendered,omitempty"`
	// Files are the repository paths of every file the order writes.
	// +optional
	Files []string `json:"files,omitempty"`
	// +optional
	XRRef *ObjectRef `json:"xrRef,omitempty"`
	// +optional
	Delivery *DeliveryStatus `json:"delivery,omitempty"`
	// +optional
	Flux *FluxStatus `json:"flux,omitempty"`
	// +optional
	Live *LiveStatus `json:"live,omitempty"`
	// Usage is how to use what the order built (#72): rendered while the
	// order is Ready, from the ManagementCluster's spec.usage and the live
	// status; gone once the XR is.
	// +optional
	Usage *UsageStatus `json:"usage,omitempty"`
	// History is the phase timeline, oldest first. An entry that repeats
	// the previous entry's phase is a note within that phase (the owner
	// taken from the XR, #50), not a transition.
	// +optional
	History []PhaseTransition `json:"history,omitempty"`
	// Teardown is the teardown's progress (spec.teardown).
	// +optional
	Teardown *TeardownStatus `json:"teardown,omitempty"`
	// Change is where the latest change stands
	// (docs/adr/0009-change-an-order.md).
	// +optional
	Change *ChangeStatus `json:"change,omitempty"`
	// Revision is the spec.revisions attempt that is in git: set when its
	// change pull request is merged. 0 = spec.rendered (or status.rendered).
	// +optional
	Revision int `json:"revision,omitempty"`
	// ExpiresAt is when the order runs out (Order.ExpiresAt: spec.lifetime
	// or spec.autoMerge), kept by the controller for kubectl and clients;
	// unset when it does not, or no longer can (terminal, torn down).
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
	// Lifetime is what the controller did about spec.lifetime (warnings,
	// extensions in the history, reminders).
	// +optional
	Lifetime *LifetimeStatus `json:"lifetime,omitempty"`
	// Capacity is where the order stands in its capacity pool; unset for an
	// order without one (docs/adr/0010-wait-for-capacity.md).
	// +optional
	Capacity *CapacityStatus `json:"capacity,omitempty"`
	// Owner is the stuttgart-things.com/owner annotation of the order's XR
	// as machinery reports it, taken only from an XR whose order-id label
	// is this order's. It counts for visibility only when spec.rendered has
	// no owner parameter (docs/adr/0001-order-visibility.md); removing the
	// annotation empties it.
	// +optional
	Owner string `json:"owner,omitempty"`
	// AdoptedBy is the stuttgart-things.com/adopted-by annotation of the
	// order's XR, under the same rule as Owner.
	// +optional
	AdoptedBy string `json:"adoptedBy,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Order is one order of a resource through machinery-order-service. Its name
// is the order ID.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ord
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.template`
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.placement.managementCluster`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="PR",type=string,JSONPath=`.status.delivery.pullRequest.url`,priority=1
// +kubebuilder:printcolumn:name="Requested-By",type=string,JSONPath=`.spec.requestedBy`,priority=1
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Order struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OrderSpec   `json:"spec,omitempty"`
	Status OrderStatus `json:"status,omitempty"`
}

// OrderList is a list of Orders.
//
// +kubebuilder:object:root=true
type OrderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Order `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Order{}, &OrderList{})
}

// EffectiveRendered is the rendered order as it is in git: the revision of
// the latest merged change (status.revision, docs/adr/0009-change-an-order.md),
// else the intake's, else the controller's.
func (o *Order) EffectiveRendered() *Rendered {
	if o.Status.Revision > 0 {
		if rv := o.RevisionFor(o.Status.Revision); rv != nil {
			return &rv.Rendered
		}
	}
	if o.Spec.Rendered != nil {
		return o.Spec.Rendered
	}
	return o.Status.Rendered
}

// OwnerParameter is the owner parameter of the rendered order (user:… or
// group:…), "" if none. It always wins over Status.Owner.
func (o *Order) OwnerParameter() string {
	if rd := o.EffectiveRendered(); rd != nil && rd.Parameters != nil {
		var p map[string]any
		if json.Unmarshal(rd.Parameters.Raw, &p) == nil {
			owner, _ := p["owner"].(string)
			return owner
		}
	}
	return ""
}
