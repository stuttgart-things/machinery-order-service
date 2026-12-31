package v1alpha1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GitOps is where a management cluster's orders live in git.
type GitOps struct {
	// Repository is owner/name on GitHub.
	// +kubebuilder:default="stuttgart-things/stuttgart-things"
	// +optional
	Repository string `json:"repository,omitempty"`
	// BaseBranch is the branch Flux applies.
	// +kubebuilder:default=main
	// +optional
	BaseBranch string `json:"baseBranch,omitempty"`
	// OrdersPath is the directory the XR files go to, e.g.
	// clusters/labda/vsphere/machinery-orders-xrs. Passed to the template as
	// source_path = <OrdersPath>/<name>-<kind>.yaml, kind = the template's
	// spec.xr kind in lower case (<name>.yaml for a template without
	// spec.xr); empty leaves the template's default.
	// +optional
	OrdersPath string `json:"ordersPath,omitempty"`
}

// Render is what the management cluster adds to every order's parameters.
type Render struct {
	// ClusterName is passed as management_cluster; empty = the
	// ManagementCluster's name.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
	// EnvironmentConfig is passed as environment_config; empty leaves the
	// template's default (the lab's).
	// +optional
	EnvironmentConfig string `json:"environmentConfig,omitempty"`
	// ClaimAPIURL is the claim-machinery-api this cluster's orders are
	// rendered with (and their templates read from); empty = the service's
	// CLAIM_API_URL. A staging cluster names its own, so the version under
	// test renders its orders (stuttgart-things/stuttgart-things#4828). The
	// service's own token (CLAIM_API_*) is sent there too, so that API must
	// accept the same audience.
	// +kubebuilder:validation:Pattern=`^https?://`
	// +optional
	ClaimAPIURL string `json:"claimApiUrl,omitempty"`
}

// SecretKeyRef points to one key of a Secret.
type SecretKeyRef struct {
	// Namespace defaults to the service's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// +kubebuilder:default=token
	// +optional
	Key string `json:"key,omitempty"`
}

// Machinery is how the service reaches machinery on the management cluster
// for the live side. The service has no kubeconfig for the cluster.
type Machinery struct {
	// Endpoint is machinery's gRPC address, host:port.
	// +kubebuilder:validation:MinLength=1
	Endpoint string `json:"endpoint"`
	// Insecure dials without TLS (in-cluster or tests).
	// +optional
	Insecure bool `json:"insecure,omitempty"`
	// TokenSecretRef holds machinery's gRPC bearer token, if it wants one.
	// +optional
	TokenSecretRef *SecretKeyRef `json:"tokenSecretRef,omitempty"`
}

// Flux names the Kustomization that applies the orders directory, as
// machinery watches it: the order is Applied once its lastAppliedRevision
// is at or past the merge SHA.
type Flux struct {
	// Kind is the kind machinery serves the Kustomization under.
	// +kubebuilder:default=Kustomization
	// +optional
	Kind string `json:"kind,omitempty"`
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:default=flux-system
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// RevisionField is the label of the machinery info field holding
	// status.lastAppliedRevision. machinery keys info fields by label; the
	// shared watch config (stuttgart-things/flux cicd/machinery) uses
	// "Revision".
	// +kubebuilder:default=Revision
	// +optional
	RevisionField string `json:"revisionField,omitempty"`
}

// AutoMerge says which orders the service may merge itself once their
// checks pass (docs/adr/0002-auto-merge.md). Only orders that ask for it.
type AutoMerge struct {
	// Method is the merge method.
	// +kubebuilder:validation:Enum=merge;squash;rebase
	// +kubebuilder:default=merge
	// +optional
	Method string `json:"method,omitempty"`
	// Rules: an order that asks for auto-merge must match one of them.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Rules []AutoMergeRule `json:"rules,omitempty"`
}

// AutoMergeRule allows auto-merge for some orderers, templates and
// parameter values.
//
// +kubebuilder:validation:XValidation:rule="!has(self.maxLifetime) || (has(self.actions) && 'teardown' in self.actions)",message="maxLifetime needs the teardown action: an expired order is torn down under the rule"
type AutoMergeRule struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Users are orderers (user:default/<name>). A rule without users and
	// groups matches nobody.
	// +optional
	Users []string `json:"users,omitempty"`
	// Groups are the orderer's groups (group:default/<name>).
	// +optional
	Groups []string `json:"groups,omitempty"`
	// Templates the rule covers; empty = any.
	// +optional
	Templates []string `json:"templates,omitempty"`
	// Parameters limit rendered parameter values (defaults included): each
	// listed parameter must have one of the values.
	// +optional
	Parameters map[string][]string `json:"parameters,omitempty"`
	// ParameterPrefixes limit rendered parameter values by prefix: each
	// listed parameter must start with one of the prefixes, e.g.
	// name: [persona-] so test orders can be told apart from real ones.
	// +optional
	ParameterPrefixes map[string][]string `json:"parameterPrefixes,omitempty"`
	// Actions the rule allows: order (the order's own pull request) and
	// teardown (its delete-claim pull request, docs/adr/0003-teardown.md).
	// Empty = [order].
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=3
	Actions []AutoMergeAction `json:"actions,omitempty"`
	// MaxLifetime limits how long an order under the rule lives, e.g. 1h for
	// throwaway test VMs (#27). The intake records the expiry in
	// spec.autoMerge.expiresAt; once it is reached the service tears the
	// order down (cancels it before the merge) and merges the teardown under
	// this rule. Needs the teardown action.
	// +optional
	MaxLifetime *metav1.Duration `json:"maxLifetime,omitempty"`
}

// Lifetime limits how long the cluster's orders live (#30,
// docs/adr/0008-order-lifetime.md). An order gets a lifetime when the
// orderer asks for one or the policy has a default; it is warned before it
// runs out, may be extended up to the maximum, and its teardown is asked for
// by the service once it ran out. Unset: orders live until someone tears
// them down, as before.
//
// +kubebuilder:validation:XValidation:rule="!has(self.default) || !has(self.max) || duration(self.default) <= duration(self.max)",message="default must not exceed max"
type Lifetime struct {
	// Default is the lifetime of an order that asks for none; unset: such
	// an order does not expire.
	// +optional
	Default *metav1.Duration `json:"default,omitempty"`
	// Max is the longest lifetime an order may ask for, counted from the
	// intake; extensions end there too. Unset: no limit.
	// +optional
	Max *metav1.Duration `json:"max,omitempty"`
	// WarnBefore is how long before the expiry the orderer (or the owner)
	// is warned. Unset: 24h; 0s: no warning.
	// +optional
	WarnBefore *metav1.Duration `json:"warnBefore,omitempty"`
	// Rules override Default and Max for some orderers and templates; the
	// first rule that matches wins, a field it leaves unset comes from
	// above.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Rules []LifetimeRule `json:"rules,omitempty"`
}

// LifetimeRule is a lifetime policy for some orderers and templates. Unlike
// an auto-merge rule it grants nothing, so a rule without users and groups
// matches every orderer.
//
// +kubebuilder:validation:XValidation:rule="!has(self.default) || !has(self.max) || duration(self.default) <= duration(self.max)",message="default must not exceed max"
type LifetimeRule struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Users are orderers (user:default/<name>); with Groups empty too, any.
	// +optional
	Users []string `json:"users,omitempty"`
	// Groups are the orderer's groups (group:default/<name>).
	// +optional
	Groups []string `json:"groups,omitempty"`
	// Templates the rule covers; empty = any.
	// +optional
	Templates []string `json:"templates,omitempty"`
	// Parameters the order must have, with exactly these values (defaults
	// filled in by the template or the profile count); empty = any.
	// +optional
	Parameters map[string]string `json:"parameters,omitempty"`
	// +optional
	Default *metav1.Duration `json:"default,omitempty"`
	// +optional
	Max *metav1.Duration `json:"max,omitempty"`
}

// AutoMergeAction is what a rule lets the service merge (auto-merge) or
// its approvers decide (approval).
// +kubebuilder:validation:Enum=order;teardown;change
type AutoMergeAction string

const (
	ActionOrder    AutoMergeAction = "order"
	ActionTeardown AutoMergeAction = "teardown"
	// ActionChange: a change of an order (docs/adr/0009-change-an-order.md).
	ActionChange AutoMergeAction = "change"
)

// Approval says who may approve or reject this cluster's orders (and,
// with rules for the teardown action, their teardowns) through the API
// (POST /api/v1/orders/{id}/approve and /reject, docs/adr/0007-approval.md).
// Unset: both answer 403, a human merges or closes the pull request in
// GitHub as before.
type Approval struct {
	// Method is the merge method of an approved order's pull request;
	// empty = spec.autoMerge.method, else merge.
	// +kubebuilder:validation:Enum=merge;squash;rebase
	// +optional
	Method string `json:"method,omitempty"`
	// Rules: an approver must match one of them. The orderer does not
	// approve their own order, unless the rule has selfApproval.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Rules []ApprovalRule `json:"rules,omitempty"`
}

// ApprovalRule lets some users and groups approve or reject some
// templates' orders.
type ApprovalRule struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Users are approvers (user:default/<name>). A rule without users and
	// groups matches nobody.
	// +optional
	Users []string `json:"users,omitempty"`
	// Groups are the approver's groups (group:default/<name>), from the
	// token's roles.
	// +optional
	Groups []string `json:"groups,omitempty"`
	// Templates the rule covers; empty = any.
	// +optional
	Templates []string `json:"templates,omitempty"`
	// Actions the rule lets its approvers decide: order (the order's own
	// pull request) and teardown (its delete-claim pull request, #101).
	// Empty = [order], so a rule written before teardown approval keeps
	// its meaning.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=3
	Actions []AutoMergeAction `json:"actions,omitempty"`
	// SelfApproval lets the rule's approvers approve what is their own as
	// well: an order they placed or own, and a teardown they asked for or
	// of such an order. Meant for platform engineers, whose own orders
	// would otherwise wait for a colleague. Off by default; the pull
	// request comment and the history call it a self-approval.
	// +optional
	SelfApproval bool `json:"selfApproval,omitempty"`
}

// TargetClusters says who may name which clusters in an order's cluster
// parameters (#106): a parameter like xr-minio-bucket's `clusters` hands
// keys (and, with write access, write access) to the clusters it names, so
// naming a cluster is a right of its own, not of whoever may order the
// template. Checked at intake on the rendered parameters (defaults and
// profile values included). Admins (AUTH_ADMIN_ROLES) may name any
// cluster. Unset: only admins may name a cluster at all.
type TargetClusters struct {
	// Parameters are the template parameters that name clusters, as a
	// comma-separated string or a list. Empty = [clusters].
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	Parameters []string `json:"parameters,omitempty"`
	// Rules: every cluster an order names must be allowed by one of them
	// for the orderer. No rules: only admins may name clusters.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Rules []TargetClusterRule `json:"rules,omitempty"`
}

// TargetClusterRule lets some users and groups name some clusters.
type TargetClusterRule struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Users are orderers (user:default/<name>). A rule without users and
	// groups matches nobody.
	// +optional
	Users []string `json:"users,omitempty"`
	// Groups are the orderer's groups (group:default/<name>), from the
	// token's roles.
	// +optional
	Groups []string `json:"groups,omitempty"`
	// Clusters the rule allows: names or shell patterns (apps-*, * for
	// any). A rule without clusters allows none.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +listType=set
	Clusters []string `json:"clusters"`
	// Templates the rule covers; empty = any.
	// +optional
	Templates []string `json:"templates,omitempty"`
}

// Resources are amounts by name, e.g. memory: 8Gi, disk: 40Gi. The names are
// free; a demand may only use names of the pool's total.
type Resources map[string]resource.Quantity

// Capacity are the capacity pools of a cluster
// (docs/adr/0010-wait-for-capacity.md).
type Capacity struct {
	// Pools: the first one matching an order applies.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Pools []CapacityPool `json:"pools,omitempty"`
}

// What a pool does with an order that does not fit now.
const (
	WhenFullWait   = "wait"
	WhenFullReject = "reject"
)

// CapacityPool is what a group of orders shares. The service counts the
// demand of its own orders against Total; it measures nothing.
type CapacityPool struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Match says which orders the pool is for.
	Match CapacityMatch `json:"match"`
	// Total is what the orders may take together: what is there, minus
	// everything else that uses it and a reserve.
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=16
	Total Resources `json:"total"`
	// Demand is what one order takes.
	Demand CapacityDemand `json:"demand"`
	// WhenFull: wait (the order waits its turn) or reject (it is refused).
	// +kubebuilder:validation:Enum=wait;reject
	// +kubebuilder:default=wait
	// +optional
	WhenFull string `json:"whenFull,omitempty"`
	// MaxWait is how long an order waits at most; then it is cancelled.
	// +kubebuilder:default="24h"
	// +optional
	MaxWait *metav1.Duration `json:"maxWait,omitempty"`
}

// CapacityMatch selects orders.
type CapacityMatch struct {
	// Templates are the templates of the orders.
	// +kubebuilder:validation:MinItems=1
	Templates []string `json:"templates"`
	// Parameters the order must have, with exactly these values (defaults
	// filled in by the template or the profile count).
	// +optional
	Parameters map[string]string `json:"parameters,omitempty"`
}

// CapacityDemand is the demand by the value of one parameter.
type CapacityDemand struct {
	// Parameter is the parameter that says how big the order is, e.g. size.
	// +kubebuilder:validation:MinLength=1
	Parameter string `json:"parameter"`
	// Values is the demand per value. An order with a value that is not
	// listed is refused: nothing uncounted gets in.
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=32
	Values map[string]Resources `json:"values"`
}

// ManagementClusterSpec describes a cluster that applies orders: Flux pulls
// its orders directory, Crossplane builds the XRs.
type ManagementClusterSpec struct {
	// Lab is informational (labda, labul).
	// +optional
	Lab string `json:"lab,omitempty"`
	// +optional
	GitOps GitOps `json:"gitops,omitempty"`
	// +optional
	Render Render `json:"render,omitempty"`
	// Machinery is the live side.
	// +optional
	Machinery *Machinery `json:"machinery,omitempty"`
	// Flux is the applied check. Without it an order goes from Merged to
	// Building once machinery sees its XR.
	// +optional
	Flux *Flux `json:"flux,omitempty"`
	// AutoMerge allows the service to merge some orders' pull requests
	// itself. Unset: every pull request waits for a human.
	// +optional
	AutoMerge *AutoMerge `json:"autoMerge,omitempty"`
	// Approval lets people approve or reject open orders through the API
	// (docs/adr/0007-approval.md). Unset: only a merge or close in GitHub
	// decides.
	// +optional
	Approval *Approval `json:"approval,omitempty"`
	// Lifetime limits how long orders live (#30, docs/adr/0008-order-lifetime.md).
	// +optional
	Lifetime *Lifetime `json:"lifetime,omitempty"`
	// TargetClusters says who may name which clusters in an order's
	// cluster parameters (#106). Unset: only admins may name a cluster.
	// +optional
	TargetClusters *TargetClusters `json:"targetClusters,omitempty"`
	// Capacity limits how much the orders may take together; an order that
	// does not fit waits (docs/adr/0010-wait-for-capacity.md). Unset: no
	// limit.
	// +optional
	Capacity *Capacity `json:"capacity,omitempty"`
	// Cordoned refuses new orders.
	// +optional
	Cordoned bool `json:"cordoned,omitempty"`
	// AllowedKinds are the XR kinds this cluster takes orders for, as
	// `Kind` (any group) or `Kind.group` (e.g. `MinioBucket` or
	// `MinioBucket.storage.stuttgart-things.com`). Empty: every kind
	// (as before). An order whose rendered XR is not listed is refused
	// before its pull request (REST/gRPC: 400; a kubectl Order: Failed).
	//
	// Which kinds a cluster builds is infrastructure, so it is set here;
	// who may order which template is the template's orderRoles
	// (claim-machinery-api). The scheduler (#25) will use AllowedKinds as a
	// filter when it picks a cluster, next to Cordoned, Ready and
	// status.capabilities.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:Pattern=`^[A-Z][A-Za-z0-9]*(\.[a-z0-9]([-a-z0-9.]*[a-z0-9])?)?$`
	// +listType=set
	AllowedKinds []string `json:"allowedKinds,omitempty"`
	// OrderRoles are the roles (the caller's token roles, as a template's
	// orderRoles) of which a caller who is no admin needs at least one to
	// order on this cluster, by naming it or through placement
	// (docs/adr/0005-placement.md). Empty: open to every caller. Admins
	// (AUTH_ADMIN_ROLES) may always order here.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=set
	OrderRoles []string `json:"orderRoles,omitempty"`
	// PlacementPriority orders the candidates when the service places an
	// order that names no management cluster: the highest wins, then the
	// name (ascending). Default 0.
	// +optional
	PlacementPriority int32 `json:"placementPriority,omitempty"`
	// AdoptKinds are the XR kinds POST /api/v1/adopt may take over on this
	// cluster, written like allowedKinds. Empty: adopt is off (403). A kind
	// goes in only once its teardown works through the fleet repo -- not
	// ClusterStack (hack/claim-deletion.py refuses it,
	// docs/adr/0004-recover-adopt.md).
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:Pattern=`^[A-Z][A-Za-z0-9]*(\.[a-z0-9]([-a-z0-9.]*[a-z0-9])?)?$`
	// +listType=set
	AdoptKinds []string `json:"adoptKinds,omitempty"`
	// AdoptPaths are the repository directories of this cluster's
	// hand-written XRs. Adopt takes files from these only, and recovery
	// reads them besides ordersPath -- there only files with an order-id,
	// so an adopted order whose CR is lost comes back.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=set
	AdoptPaths []string `json:"adoptPaths,omitempty"`
	// AdoptExclude are XR names (metadata.name) that POST /api/v1/adopt
	// refuses on this cluster: hand-written XRs the service must not take
	// over (docs/adr/0004-recover-adopt.md).
	// +optional
	// +kubebuilder:validation:MaxItems=128
	// +listType=set
	AdoptExclude []string `json:"adoptExclude,omitempty"`
	// Notifications is where the messages about this cluster's orders go
	// (#72). Unset: the service's global omni-pitcher (HOMERUN_URL), if any.
	// +optional
	Notifications *Notifications `json:"notifications,omitempty"`
	// Usage is how to use what this cluster builds (#72), for whoever
	// consumes it (user-facing, #81): Markdown, a Go text/template over
	// .order, .params, .xr, .live and .cluster (see README "Usage text").
	// Login, where to see your resources, links; never secrets, only where
	// to get them. The service renders it into an order's status.usage
	// while the order is Ready.
	// +optional
	// +kubebuilder:validation:MaxLength=8192
	Usage string `json:"usage,omitempty"`
	// PlatformUsage is the platform-facing part (#81): how the platform
	// runs what this cluster builds (Headlamp, kubelogin, Crossplane and
	// Flux on the cluster), like Usage. Only admins and the
	// USAGE_PLATFORM_ROLES see it.
	// +optional
	// +kubebuilder:validation:MaxLength=8192
	PlatformUsage string `json:"platformUsage,omitempty"`
	// UsageValues are values the usage texts of this cluster's orders
	// read as .cluster.values (#81), e.g. minioConsole, minioEndpoint: a
	// ClaimTemplate's text links what the cluster provides without naming
	// a lab.
	// +optional
	// +kubebuilder:validation:MaxProperties=64
	UsageValues map[string]string `json:"usageValues,omitempty"`
}

// Notifications routes the order messages of a cluster.
type Notifications struct {
	// Disabled pitches no messages for this cluster's orders to homerun2,
	// also not to the global omni-pitcher. The service's inbox (#73) still
	// gets them.
	// +optional
	Disabled bool `json:"disabled,omitempty"`
	// Homerun is the lab's homerun2 omni-pitcher, in place of the global one.
	// +optional
	Homerun *Homerun `json:"homerun,omitempty"`
}

// Homerun is a homerun2 omni-pitcher.
type Homerun struct {
	// URL is the omni-pitcher's base URL; the service posts to <url>/pitch.
	// +kubebuilder:validation:Pattern=`^https?://`
	URL string `json:"url"`
	// TokenSecretRef holds the omni-pitcher's bearer token, if it wants one.
	// +optional
	TokenSecretRef *SecretKeyRef `json:"tokenSecretRef,omitempty"`
}

// ManagementClusterStatus is what the service last saw of the cluster,
// through machinery (#31). Conditions: MachineryReachable, FluxReady,
// CrossplaneHealthy and their summary Ready. Ready=False refuses new orders
// like spec.cordoned, as long as CheckedAt is recent.
type ManagementClusterStatus struct {
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// CheckedAt is when the service last checked the cluster. Older than a
	// few check intervals, the conditions count as Unknown.
	// +optional
	CheckedAt *metav1.Time `json:"checkedAt,omitempty"`
	// ObservedGeneration is the spec generation the check used.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Capabilities is what the cluster can build, as machinery last saw it
	// (#32). Unset while machinery does not watch the XRDs.
	// +optional
	Capabilities *Capabilities `json:"capabilities,omitempty"`
}

// Capabilities is derived from what is installed on the cluster, not from
// a list someone keeps.
type Capabilities struct {
	// ObservedAt is when machinery last answered for them. Older than a
	// few check intervals, intake does not check against them.
	ObservedAt metav1.Time `json:"observedAt"`
	// Kinds are the composite resource kinds the cluster offers (XRDs that
	// are not Established=False), by kind.
	// +optional
	// +listType=atomic
	Kinds []OfferedKind `json:"kinds,omitempty"`
	// EnvironmentConfigs are the names of the cluster's EnvironmentConfigs;
	// nil while machinery does not watch them. Informational: an XR selects
	// one by a label value, not by its name.
	// +optional
	// +listType=atomic
	EnvironmentConfigs []string `json:"environmentConfigs,omitempty"`
	// Environments are the values of the EnvironmentConfigs' environment
	// labels, by label key (keys ending in /environment, e.g.
	// proxmox-vm.resources.stuttgart-things.com/environment: [default,
	// labul]). An XR's spec.environmentConfig is matched against them.
	// Unset while machinery does not render labels (machinery#117).
	// +optional
	Environments map[string][]string `json:"environments,omitempty"`
}

// OfferedKind is one XRD.
type OfferedKind struct {
	Kind  string `json:"kind"`
	Group string `json:"group"`
	// Versions are the XRD's versions.
	// +optional
	// +listType=atomic
	Versions []string `json:"versions,omitempty"`
	// Configuration is the package the XRD comes from, if any, and
	// ConfigurationVersion its tag.
	// +optional
	Configuration string `json:"configuration,omitempty"`
	// +optional
	ConfigurationVersion string `json:"configurationVersion,omitempty"`
}

// ManagementCluster is a cluster orders can be placed on.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=mc
// +kubebuilder:printcolumn:name="Lab",type=string,JSONPath=`.spec.lab`
// +kubebuilder:printcolumn:name="Orders",type=string,JSONPath=`.spec.gitops.ordersPath`
// +kubebuilder:printcolumn:name="Cordoned",type=boolean,JSONPath=`.spec.cordoned`
// +kubebuilder:printcolumn:name="Allowed",type=string,JSONPath=`.spec.allowedKinds`
// +kubebuilder:printcolumn:name="Priority",type=integer,JSONPath=`.spec.placementPriority`,priority=1
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ManagementCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ManagementClusterSpec   `json:"spec,omitempty"`
	Status ManagementClusterStatus `json:"status,omitempty"`
}

// ManagementClusterList is a list of ManagementClusters.
//
// +kubebuilder:object:root=true
type ManagementClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ManagementCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ManagementCluster{}, &ManagementClusterList{})
}
