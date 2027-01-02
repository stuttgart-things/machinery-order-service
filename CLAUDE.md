# CLAUDE.md

Guidance for Claude Code in this repository.

## Commands

```bash
export GOTOOLCHAIN=go1.27.4
task generate                       # after changing api/v1alpha1, kubebuilder markers or api/proto (also refreshes deployment/generated; needs protoc)
task test                           # needs envtest binaries (task envtest)
KUBEBUILDER_ASSETS=$(setup-envtest use 1.37.0 -p path) go test ./...
go test ./internal/controller -run TestOrderLifecycle -v
go build -o ./bin/machinery-order-service .
```

## Architecture

`main.go` → `cmd.Execute()` (cobra: `serve` default, `version`). `cmd/serve.go`
wires a controller-runtime manager (controller, leader-elected) and the HTTP
API (`apiRunnable`, every replica).

- `api/v1alpha1` - Order (namespaced, name = order ID) and ManagementCluster
  (cluster-scoped). Generated: `zz_generated.deepcopy.go`, `config/crd`,
  `config/rbac` (controller-gen v0.23.0; CI fails on a stale diff).
- `internal/intake` - order → parameters (adds `order_id`,
  `management_cluster`, `source_path`, `environment_config`; refuses them from
  the orderer), render, XR ref, PR convention (copied from claims
  `cmd/render_layout.go` `conventionFor`: branch `vm-<name>`, create-vm title).
  `source_path` is `<ordersPath>/<name>-<kind>.yaml` (`FileName`, kind from
  the template's `spec.xr`, #38); `LegacyPath` names the old `<name>.yaml`,
  which `delivery` refuses as taken only when it holds the same XR. A
  deliberate deviation: the claims CLI picks no file name (the template's
  `source_path` default or the caller's), and create-vm (Backstage,
  stuttgart-things) keeps its own; a VM it wrote as `<name>.yaml` still
  blocks a service order of the same VM through `LegacyPath`. The reverse
  direction (create-vm writing `<name>.yaml` next to a merged
  `<name>-<kind>.yaml`) is caught by the fleet repo's CI:
  `hack/check-xr-source-path.py` fails a PR that puts one XR into two files
  of one cluster's `*-xrs` directories (stuttgart-things#5598).
- `internal/layout` - copy of claims `internal/layout` (source-path/target-path
  placement, kustomization append); keep both in sync.
- `internal/render` - claim-machinery-api client; forwards the caller's token,
  else the service's (`CLAIM_API_*`). `ListTemplates`/`GetTemplate` (the
  catalog) only ever with the caller's token. `DeclaredXR` reads a template's
  `spec.xr`, the one source of its kind before rendering (catalog; #38).
- `internal/catalog` - template catalog (#51): `Parse` (declared XR, the
  `management_cluster` values the caller's profile allows), `Clusters` (not
  cordoned, open to the caller, profile value, allowedKinds, capabilities;
  not-ready clusters flagged), `Place` (ADR 0005: ready, highest
  `placementPriority`, then name), `Decorate` (adds `managementClusters`,
  `placement`). `internal/api/placement.go`: `OpenTo` (admin, no
  `orderRoles`, or one of them) and the intake's placement of an order
  without `managementCluster`. `internal/api/templates.go`
  serves it (`GET /api/v1/templates[/{name}]`), gRPC `ListTemplates`/`GetTemplate`.
- `internal/change` - change of an order (ADR 0009, #67): `Make` renders
  twice (current and changed parameters, identity parameters left to the
  login) and three-way merges the difference into the files in git
  (`MergeDocument`, yaml.v3 nodes; `keepDisk`: a VM's disk never shrinks, git's value counts); `ConflictError` = 409. API
  `internal/api/change.go` (`Change`, drift guard), controller
  `internal/controller/change.go` (`ChangePROpen` → `Changing` → `Ready`,
  branch `change-claim/<xr>`, `Order-Attempt` trailer). `spec.revisions`
  (append-only) + `status.revision` make `EffectiveRendered` follow git.
- `internal/delivery` - GitHub API only (git data API: tree, commit, ref; no
  clone); `Comment` for approve/reject. Idempotent `Open` recognises its own branch/PR by the `Order-Id:`
  commit trailer; `File.Delete` removes a file (teardown). A foreign branch
  whose head is on the base is deleted and recreated (#20). `ConflictError` =
  taken file/branch (order Failed; a teardown only records it).
- Restore (#100, ADR 0004): `internal/controller/restore.go` - an Order
  with the finalizer, no phase and another UID in
  `order.machinery.stuttgart-things.com/uid` (`Restored`) gets its status
  rebuilt from git (`restore`: PROpen / Recovered / Deleted / Failed); that
  pass announces nothing, `notify.Rebuilt` skips PROpen/Ready afterwards,
  `adoptMessages` re-owns its Messages. Notes within a phase (same phase,
  no event) are never announced (`notify.IsNote`, #98).
- `internal/recovery` - `POST /api/v1/recover` (ADR 0004, #4823): order XR
  files in `ordersPath` without an Order → Order with `spec.recovered`
  (files from the `Order-Id:` commit, its PR); the controller starts it in
  `Recovered`. `internal/delivery/read.go` has the GitHub reads (`Dir`,
  `File`, `Origin`). Intake annotates every XR with
  `stuttgart-things.com/template` (`internal/yamledit`, one-line edits).
- `internal/machinery` - gRPC client for machinery `GetResourceDetail` and
  `GetResources` (`List`; a kind outside the watch set or an RPC machinery
  lacks is `ErrKindNotWatched`, which means "answered, cannot tell").
- `internal/clusterhealth` - ManagementCluster health through machinery (#31):
  `Check` (conditions `MachineryReachable`, `FluxReady`, `CrossplaneHealthy`,
  `Ready`), `Effective`/`Blocking` (only a recent `Ready=False` blocks;
  stale after `MaxAge`). `internal/controller/cluster_controller.go` writes it
  every minute; intake (409) and the Ordered/Placed phases (wait) read it.
- `internal/capabilities` - what a cluster can build (#32): `Collect` (XRDs
  with their Configuration via the owning revision, EnvironmentConfig names
  and `…/environment` label values from machinery's `Labels` info field;
  nil = no data, also for zero XRDs), `Check` (rendered XR's apiVersion/kind
  and `spec.environmentConfig` via `intake.XREnvironment`; fail-open when
  stale after `MaxAge`; a known Configuration without a
  label key refuses, #4935), `Unverified` (unknown Configuration: a note in
  the PR body and the timeline, no refusal). Intake answers 400, the controller fails the order
  before its PR.
- `internal/controller` - the phase machine (`teardown.go`: ADR 0003,
  delete-claim PR, `TeardownPROpen` → `TearingDown` → `Deleted`). `step` loops `advance` until the
  phase stops moving. Errors that retrying cannot fix end in `Failed`
  (`fail`), others go back to controller-runtime's backoff. A Ready order is
  polled at `LivePoll` for `ReadySettle` (10 min after `usage.ReadySince`),
  then at `ReadyPoll` (`readyPoll`, #125).
- `internal/api` - REST + SSE (`Hub`, fed by the Order informer). `Create`,
  `List`, `Get`, `Cancel`, `Approve`, `Reject`, `Teardown`, `Dismiss`, `Stream`
  are shared with the UI. `Dismiss` (`dismiss.go`) closes a Failed/Cancelled order as `Dismissed`
  after checking itself that nothing of this order is left (files on the base
  branch by order-id annotation, own branches by `Order-Id:` trailer, open
  PRs, the XR machinery finds unless its order-id label is another order's);
  lists hide `Dismissed`
  (`Filter.Listed`) unless `phase=Dismissed`/`all=true`, the watch does not.
  `watch.go`: `Server.Watch`/`Watcher` (`order_id`, `until_phases`,
  `send_initial`, `resource_version`, #90) is the one watch of the REST
  watch (`StreamWatch`, query parameters) and gRPC `WatchOrders`.
- Approval (#65, ADR 0007): `internal/approval` (ManagementCluster
  `spec.approval.rules`: `Find`, `Rule`, `Method`, `SelfApproval`),
  `internal/api/approval.go` (`Approve`, `Reject` → `spec.decision`;
  `Approvable` for `?approvable=true`; `MayApprove`/`MayReject` for the UI),
  controller `approval.go` (`decided`: reject = comment, close, `Cancelled`
  with event `Rejected`; approve = comment, history note with event
  `Approved`, then `mergeWhenGreen`, the code path shared with auto-merge,
  only while the PR head is `spec.decision.commitSHA`). `PhaseTransition.event`
  (`AwaitingApproval`, `Approved`, `Rejected`) drives `notify.Messages`.
  Teardowns (#101): in `TeardownPROpen` the same endpoints decide the
  delete-claim PR (`api.DecisionAction`; rules need `actions: [teardown]`,
  `approval.AllowsAction`/`SelfApprovalTeardown`) → `spec.teardown.decision`;
  controller `teardownDecided` (reject = close, back to `FromPhase`, event
  `TeardownRejected`; approve = `approvedPR`, condition `TeardownApproval`).
  Changes (#67, ADR 0009): in `ChangePROpen` they decide the change-claim PR
  (`actions: [change]`, `SelfApprovalChange`) → `spec.change.decision`;
  controller `changeDecided` (reject = close, back, event `ChangeRejected`;
  approve = `approvedPR`, condition `ChangeApproval`); auto-merge rules with
  `actions: [change]` → `spec.change.autoMerge`, matched against the new
  revision (`mergeJob.rendered`), condition `ChangeAutoMerge`.
  VM resize run (ADR 0009 addendum 2026-12-21): `internal/resizerun`
  (`Plan` = window at the API, `spec.change.run`; `Render` fills the fleet
  repo's `hack/claim-change-run.yaml` + `BASEOS_COLLECTION` read at delivery
  through `Repo`, byte for byte as `claim-change.py render_run`, golden
  test in `testdata/`), controller `resizeRun` (`delivery.File.Upsert`,
  `status.change.run`/`runNote`); teardown deletes `resize-<xr>.yaml` too.
- `internal/grpcapi` - gRPC API (`api/proto/order/v1`, generated code next to
  the .proto, `GRPC_PORT` 9090) on top of `internal/api`'s `Server`
  (`Identify`, `Create`, `List`, `Cancel`, `Approve`, `Reject`, `Teardown`, `Dismiss`, `Hub`); no rules of
  its own.
- `internal/auth` - copy of claim-machinery-api `internal/auth` (same env
  vars); keep in sync.
- `internal/web` - UI stage 1 (`ui/` my orders, `ui/?scope=all` everything the
  caller may see, filter/sort by group via `api.Groups`), clusterbook style (`pageHead`, `--hr-*`,
  relative URLs against `<base href>`), htmx vendored in `static/`.
- `internal/notify` - homerun2 order messages (#72): `Messages` (timeline
  entries from an index on, only PROpen/Ready/Failed/Cancelled/TeardownPROpen/Deleted
  and the approval events; a rejection is the event, not Cancelled, #113;
  recovered orders skip PROpen/Ready), `Recipient` (owner, else orderer),
  `HTTP` sender. The controller (`notify.go`) sends after the status update,
  to the cluster's `spec.notifications.homerun`, else `HOMERUN_URL`.
- Inbox (#73): `api/v1alpha1` `Message` (namespaced, owned by its Order,
  named `<order>-<history index>`, `status.readBy` per user), written by the
  controller's `notify` (`store`) for every `notify.Messages` entry, also
  when homerun2 is off or the cluster `disabled`. `spec.event` is the
  entry's event; `settleMessages` sets `status.doneAt` on a "waiting for
  approval" message once the order no longer waits (decided, cancelled,
  merged, failed; #113); a done message is unread for nobody (`done` in
  REST/gRPC, "done" in the UI). `internal/api/messages.go`
  (`Messages` views mine/group/all, `MarkRead`, `Unread`), REST
  `/api/v1/messages`, gRPC `ListMessages`/`MarkMessageRead`, UI
  `internal/web/inbox.go` (`ui/inbox`).
- `internal/usage` - usage text (#72 b): `Render` = template part
  (ClaimTemplate `spec.usage`, claim-machinery-api#198, kept in
  `rendered.usage` by `intake.Render`) + cluster part (ManagementCluster
  `spec.usage`; both text/template over `DataFor`) + `Runtime` part. The controller's
  `refreshUsage` writes `status.usage` while Ready (nil once Deleted);
  served at `GET /api/v1/orders/{id}/usage`, gRPC `Order.usage`, UI "How to
  use", and in the Ready message. `Parts` keeps the parts apart
  (`status.usage.parts`; `text` stays their `Join`); the UI renders them
  with goldmark (`internal/web/markdown.go`: no `WithUnsafe`, raw HTML as
  text), the runtime part only outside the order page. Each part has an
  `Audience` (#81): `spec.usage` user, `spec.platformUsage` (template,
  kept in `rendered.platformUsage`; ManagementCluster) platform; `Join`
  takes the user parts only. `internal/api/audience.go` (`SeesPlatform`:
  admins and `USAGE_PLATFORM_ROLES`, `ForAudience`, `ForCaller`) drops the
  platform parts at every output (REST, SSE via `Filter.Platform`, gRPC,
  UI). MC `spec.usageValues` are `.cluster.values`. `.params` = `rendered.parameters`
  (what the service sent) overlaid with `rendered.effectiveParameters`
  (claim-machinery-api v0.52.0+ answers the values it rendered with, profile
  and template defaults included; `render.Client.RenderEffective`).
- Lifetime (#30, ADR 0008): `internal/lifetime` (`Resolve` the MC's
  `spec.lifetime` policy, rules also by rendered `parameters`; `Intake`, `Extend`, `ParseDuration` with `d`/`w`),
  Order `spec.lifetime` (CEL: only `expiresAt` moves, later, up to `limit`),
  `Order.ExpiresAt` = earlier of lifetime and `autoMerge.expiresAt`
  (`status.expiresAt`). `internal/api/extend.go` (`POST .../extend`, gRPC
  `ExtendOrder`, UI). Controller `expiry.go`: `expiryArmed`, `expire`
  (teardown as `service:…`, never auto-merged; only an auto-merge rule's maxLifetime is),
  `lifetimeNotes` (events `Extended`, `ExpiryWarning`), `withdrawExpiry`
  (an extension closes the service's open expiry teardown, `ExpiryWithdrawn`),
  `remindExpiry` (`ExpiryReminder`, 24h, at most 3).
- Capacity (ADR 0010, step 1): `internal/capacity` (ManagementCluster
  `spec.capacity.pools`: `Pool`, `Demand`, `Holds` = counts, `Count`,
  `Decide` = fits and is first in the queue, `ChangeRefused`, `Infos`).
  Controller `capacity.go`: `admit` before the delivery in `Placed` and in
  `WaitingForCapacity`; the place (`status.capacity.admittedAt`) is stored
  before anything goes to git, and orders are read past the cache
  (`APIReader`). It relies on one reconcile at a time by the leader: do not
  raise MaxConcurrentReconciles without a lock per pool. `startLifetime`
  counts `spec.lifetime` anew (`lifetime.Start`, CEL: `limit` moves only with
  a later `startedAt`) after the wait and at the first Ready;
  `Order.LifetimePaused`. Intake (`api.capacity`) refuses what never fits.
- `internal/targetclusters` - who may name which clusters in an order's
  cluster parameters (#106; `clusters` of xr-minio-bucket): ManagementCluster
  `spec.targetClusters` (`parameters`, default `[clusters]`; `rules` with
  users/groups, `clusters` as path.Match patterns, templates). `Check` on
  `Params` (rendered + effective parameters) in `api.Create` for non-admins
  → 403 with `fields.<param>`; no rules = only admins may name a cluster.
- `internal/ghauth` - GitHub App installation token or static token.

## Deployment and CI

- `deployment/` is a KCL module (`main.k` emits a YAML stream via
  `manifests.yaml_stream`, which the Dagger KCL module passes through). It
  reads CRDs and the ClusterRole from `deployment/generated` with
  `file.modpath()`; `task generate` refreshes them and
  `.github/workflows/check-generated.yaml` fails on drift.
- Options are `config.<field>` of `schema.k`; the example profile is
  `tests/kcl-deploy-profile.yaml` (`task render`), the release renders the
  neutral `tests/kcl-release-profile.yaml` (no ManagementClusters, route, auth
  or GitHub App; clusters patch those in with Flux). Flat keys, as the Dagger
  KCL module and the release workflow read them. Locally: `kcl run deployment -D config.claimApiUrl=...`.
- `.dagger/machinery-order-service/`: lint (findings fail CI, #97), build, build-and-test (setup-envtest in the container),
  build-image (ko, `.ko.yaml`), scan-image (Trivy). Image base: distroless
  static; version via `internal/version` ldflags.
- Workflows: `build-test` (Dagger), `render-deployment` (both KCL profiles,
  `tests/check-rendered-deployment.py`; a new `*PollInterval` option belongs in
  the example profile, so it is checked), `build-scan-image` and `release` (shared
  templates in stuttgart-things/github-workflow-templates; release pushes the
  kustomize base pinned with `config.image`).

## Rules

- The service never writes to a management cluster; git is its only write path.
- Deleting an Order never tears anything down. A teardown is a
  `delete-claim/<xr>` PR; the fleet repo's `delete-claim-xr.yaml` deletes the XR.
- Intake renders with the orderer's token and stores it in `spec.rendered`
  (immutable); the controller only renders when that is empty.
- UI URLs must stay relative (web tests check for absolute paths).

## Tests

- `cmd/serve_test.go` runs `serve` end to end (envtest, fake GitHub, fake
  claim-machinery-api, in-process machinery gRPC).
- `internal/controller` uses envtest with `githubfake`, `rendertest`,
  `machinerytest`; tests skip without envtest binaries.
- `internal/api`, `internal/web` use the controller-runtime fake client and
  `internal/auth/authtest` (a TLS OIDC issuer).
