# machinery-order-service

Takes orders for machinery resources (VMs first), renders them through
[claim-machinery-api](https://github.com/stuttgart-things/claim-machinery-api)
and delivers them to the GitOps repository as pull requests. It follows each
order through git, Flux and machinery until the resource is Ready.

Design: stuttgart-things/stuttgart-things#4296. This repository is the
skeleton, stuttgart-things/stuttgart-things#4297.

**The service is the one facade for ordering.** Clients (Backstage, the
claims CLI) need only its URL: they read the template catalog through it
(`GET /api/v1/templates`, [below](#template-catalog)), order, follow and tear
down through it. claim-machinery-api stays behind it as the renderer, always
called with the caller's own token.

```
claims CLI / Backstage ──REST + ZITADEL token──▶ machinery-order-service (infra cluster)
   1. Order CR (Ordered), requestedBy from the token
   2. placement: pinned to a ManagementCluster (Placed); waits while the
      cluster is not ready (health through machinery, below)
   3. render through claim-machinery-api with the orderer's token, plus
      order_id, management_cluster, source_path, environment_config
   4. git: XR file + kustomization entry (+ extra files) on a branch,
      commit trailer "Order-Id: <id>", pull request (PROpen)
                         │
            git (stuttgart-things) ── Flux ──▶ machinery / machinery-labul
                         │                        Crossplane builds the XR
   5. status: PR merged (Merged) → Flux lastAppliedRevision at or past the
      merge (Applied) → machinery sees the XR (Building) → Ready
```

**The service never applies anything to a management cluster.** Its only
write path is git. Deleting an Order never tears anything down: before the
merge its pull request is closed, after the merge only the record goes.
Removing what an order built is a **teardown** ([ADR 0003](docs/adr/0003-teardown.md)):
the service opens a `delete-claim/<xr>` pull request that removes the order's
file, and after its merge the fleet repo's `delete-claim-xr.yaml` deletes the
XR. The service deletes its own branches once their pull request is merged or
closed, and replaces a leftover branch of the same name whose commits are all
on the base branch.

## Phases

| Phase | Meaning |
|---|---|
| `Ordered` | accepted |
| `Placed` | pinned to `spec.placement.managementCluster` |
| `WaitingForCapacity` | only in a capacity pool ([Capacity](#capacity)): the order does not fit now and waits its turn, nothing is in git yet. Back to `Placed`, and on, once it fits |
| `PROpen` | files on branch `vm-<name>`, pull request open |
| `Merged` | merged; `status.delivery.mergeSHA` |
| `Applied` | the cluster's Flux Kustomization is at or past the merge |
| `Recovered` | the Order was rebuilt from git after its CR was lost (`POST /api/v1/recover`, `spec.recovered`, [ADR 0004](docs/adr/0004-recover-adopt.md)); from here it follows the live XR like `Applied` |
| `Building` | machinery sees the XR, not Ready yet |
| `Ready` | machinery reports the XR Ready (`status.live`: address, info) |
| `TeardownPROpen` | teardown requested, `delete-claim/<xr>` pull request open (`status.teardown`); closed unmerged = withdrawn, back to the phase before |
| `TearingDown` | teardown merged; waiting until `delete-claim-xr.yaml` deleted the XR. A failed `Delete-XR` check shows in condition `Teardown` with the retry command |
| `Deleted` | machinery no longer sees the XR. After a teardown this is final; otherwise (the XR was Ready and got lost) the order follows it again should it come back. `status.live` keeps the last address and info, `lastSeenAt` says when |
| `Cancelled` | cancelled before the merge, rejected through the API ([Approval](#approval)), or the PR was closed unmerged |
| `Failed` | cannot go on as is: invalid parameters, a taken name or branch, cordoned cluster. A cluster that is **not ready** does not fail an order: it waits in `Ordered`/`Placed` with the reason in `status.message` |
| `Dismissed` | a `Failed` or `Cancelled` order of which nothing is left, closed by a person (`POST /api/v1/orders/{id}/dismiss`). Final; the CR and its history stay (who, when, why in `status.history`). Not an error, and left out of the default lists |

## API

| Method | Path | |
|---|---|---|
| `POST` | `/api/v1/orders` | `{"template", "managementCluster", "parameters", "reason", "autoMerge", "lifetime"}` → 201 Order, already `Ordered` with a message on what follows, `Location` header. Without `managementCluster` the service places the order ([Placement](#placement)): `spec.placement.placedBy: service`, 409 when no cluster takes it for the caller. 403 when a caller who is no admin names a cluster not open to it (`orderRoles`). 400 with `fields` when claim-machinery-api rejects parameters, 400 with the valid names for an unknown cluster, 409 for a cordoned or not ready cluster, 400 (field `managementCluster`) when the cluster does not offer the rendered XR's kind/version, 403 when `autoMerge` matches no rule of the cluster, 400 (field `lifetime`) for a lifetime past the cluster's max ([Lifetime](#lifetime)) |
| `GET` | `/api/v1/orders` | `?mine=true` (placed by the caller), `?team=true` (the `owner` is one of the caller's groups, whoever placed it; with `mine=true` both must hold), `?phase=`, `?cluster=`, `?all=true`, `?approvable=true` (the `PROpen` orders, `TeardownPROpen` teardowns and `ChangePROpen` changes the caller may approve now, [Approval](#approval); the phase tells them apart); without the rendered files. Only the orders the caller may see (below). `Dismissed` orders only with `?phase=Dismissed` or `?all=true` |
| `GET` | `/api/v1/orders/watch` | Server-Sent Events, `event: order` with `{"type", "order"}`, same filters and visibility; an order turning `Dismissed` is sent once more (so a client drops it). The options of gRPC `WatchOrders`: `?order_id=` follows one order (404 before the stream when the caller may not see it, like `GET /api/v1/orders/{id}`); `?until_phases=PROpen,Ready` (with `order_id`, known phases, 400 otherwise) ends the stream after the event in which the order reaches one of them, and `Cancelled`, `Failed`, `Dismissed` and deletion always end a watch on `order_id`; an order already there is sent once and the stream ends. `?send_initial=true` sends the matching orders as they are now (`ADDED`; the list leaves `Dismissed` out), then type `SYNCED` (`"order": null`), then the changes; `?resource_version=` with it sends only the orders changed after it |
| `GET` | `/api/v1/orders/{id}` | one order with its files; 404 when the caller may not see it |
| `POST` | `/api/v1/orders/{id}/cancel` | `{"resourceVersion"}` optional: 409 when the order moved. Only before the merge, by whoever may see it |
| `POST` | `/api/v1/orders/{id}/approve` | `{"comment", "resourceVersion"}` → 202: the service merges the pull request once its checks pass ([Approval](#approval)). Only in `PROpen` and once (409); 403 when the cluster has no `spec.approval.rules`, no rule matches the caller, or the caller placed the order (or is its owner). In `TeardownPROpen` it approves the teardown (rules with `actions: [teardown]`; also 403 for whoever asked for the teardown), in `ChangePROpen` the change (rules with `actions: [change]`; also 403 for whoever asked for the change) |
| `POST` | `/api/v1/orders/{id}/reject` | `{"reason", "resourceVersion"}` → 202, `reason` required: the service closes the pull request with a comment, the order ends `Cancelled`. Only in `PROpen` (409); 403 without approval rules or a matching rule; the orderer may always reject their own order. In `TeardownPROpen` it closes the teardown pull request and the order goes back to where the teardown started; whoever asked for the teardown may always reject it. In `ChangePROpen` it closes the change pull request and the order stays as it was; whoever asked for the change may always reject it |
| `POST` | `/api/v1/orders/{id}/teardown` | `{"reason", "autoMerge", "resourceVersion"}` → 202. Only merged orders, by whoever may see them; 409 before the merge, while a teardown runs or after one completed; 403 when `autoMerge` is asked by someone other than the orderer or matches no rule with `actions: [teardown]` |
| `POST` | `/api/v1/orders/{id}/change` | `{"parameters", "reason", "autoMerge", "resourceVersion", "reboot", "rebootAt"}` → 202 Order with `spec.change` and a new revision: the service opens a `change-claim/<xr>` pull request ([ADR 0009](docs/adr/0009-change-an-order.md)). For a VM (`NativeProxmoxVM`, `NativeVsphereVM`) whose size changes it adds the resize run `resize-<xr>.yaml` next to the claim: `reboot` = `now`, `evening` (default, 19:00-22:00 Europe/Berlin), `at` (from `rebootAt`, RFC 3339, at most 30 days ahead) or `none` (no run); window in `spec.change.run`, file in `status.change.run`. Only `Ready` orders and only parameters the template marks `changeable` (400 otherwise), by whoever may see them; 409 while a change or teardown runs or when the order's files changed on the base branch; 403 when `autoMerge` is asked by someone other than the orderer or matches no rule with `actions: [change]` (checked against the parameters after the change) |
| `POST` | `/api/v1/orders/{id}/extend` | `{"lifetime"}` (e.g. `7d`, from now) or `{"until"}`, both optional, plus `resourceVersion` → 200 Order with the new `spec.lifetime.expiresAt` ([Lifetime](#lifetime)). Empty: by the lifetime given at intake, up to `limit`. 400 past `limit` or when not later; 409 without a lifetime, once torn down or final, while a human's teardown runs. By whoever may see the order. In `TeardownPROpen` of the service's expiry teardown the service then closes that pull request |
| `POST` | `/api/v1/orders/{id}/dismiss` | `{"reason", "resourceVersion"}` optional → 200 Order in `Dismissed` (again 200 when it is already). Only `Failed` or `Cancelled` orders (409 otherwise), by whoever may see them. The service checks first that nothing of the order is left and answers 409 with what still exists, also in `fields` (`file:<path>`, `branch:<name>`, `pullRequest:<n>`, `xr:<kind>/[<namespace>/]<name>`): only what belongs to this order counts, so a later order of the same name does not block. A file of the order (`status.files`, the rendered files) on the base branch counts when one of its documents carries this order's `stuttgart-things.com/order-id` annotation, or when it carries no order-id at all or cannot be parsed; a file with only other orders' ids does not. A branch recorded in `status.delivery` or `status.teardown.delivery`, or of the name the service would have given it (also when nothing was recorded), counts when its head commit carries this order's `Order-Id:` trailer or none; another order's trailer does not. An open pull request counts with one of those own branches or with a number the order recorded. Its XR (`status.xrRef`), as machinery on the cluster sees it, counts when its `stuttgart-things.com/order-id` label is this order's or missing (also what a machinery before v1.20.0 reports); an XR of the name labelled for another order does not. 503 when machinery cannot be asked or the cluster has none (the XR is not known to be gone), 409 when the ManagementCluster is gone, 501 without GitHub access configured. Fail-safe: an order with an XR that cannot be verified (its cluster has no machinery, or its ManagementCluster was deleted) stays undismissable |
| `POST` | `/api/v1/recover` | `{"managementCluster", "dryRun"}` (no cluster = all) → 200 `{"results": [{"managementCluster", "existing", "recovered", "skipped"}]}`. Admins only (403). Rebuilds the Orders whose CRs are gone from the order files on the base branch: same order ID, `requested-by` (else `adopted-by`) and `owner` from the file, files and pull request from the `Order-Id:` commit, phase `Recovered`. Open pull requests with an `Order-Id:` trailer are picked up too: an unmerged order starts in `PROpen`, an order with an open `delete-claim/...` PR in `TeardownPROpen`. `dryRun` creates nothing ([ADR 0004](docs/adr/0004-recover-adopt.md)) |
| `POST` | `/api/v1/adopt` | `{"managementCluster", "path", "owner", "template", "parameters", "reason", "dryRun"}` → 201 (dry run 200) `{"orderID", "path", "kind", "name", "scope", "template", "owner", "added"}`. Admins only, and only where the cluster opens it: `spec.adoptKinds` (empty = off, 403) and a file in `spec.adoptPaths`. Takes over the hand-written XR in `path` as an order: a pull request `adopt/<xr>` adds only the `order-id` label and annotation, the `template` and `adopted-by` annotations and, when the file names none, `owner` (then required in the request). `template` optional (checked: its rendered XR must be of the XR's kind), else `adopted:<Kind>`. Refused: `spec.adoptExclude` of the cluster (403), a kind outside `allowedKinds`, an XR with an order-id already (409), a file in the orders directory ([ADR 0004](docs/adr/0004-recover-adopt.md)) |
| `GET` | `/api/v1/templates` | `{"kind": "TemplateList", "items": [...]}`: the templates the caller may order, each with `managementClusters` and `placement` ([Template catalog](#template-catalog)). 401 without a bearer token |
| `GET` | `/api/v1/templates/{name}` | one template's effective schema for the caller plus `managementClusters` and `placement`. claim-machinery-api's 4xx as it is; 404 when the caller may not order it (`mayOrder: false`) or no management cluster takes it |
| `GET` | `/api/v1/management-clusters` | `{"items": [{"name", "lab", "cordoned", "ready", "readyMessage", "conditions", "checkedAt", "capabilities", "repository", "ordersPath", "autoMerge", "approval", "targetClusters", "lifetime", "capacity", "allowedKinds", "orderRoles", "placementPriority", "open"}]}`: where orders can go, whether the cluster is healthy, what it can build, who may auto-merge what, and whether the caller may order there (`open`, [Placement](#placement)) |
| `GET` | `/ui/` | **My orders**, live through SSE |
| `GET` | `/ui/?scope=all` | **All orders** (admins) or **All I may see** (own + the teams', ADR 0001), with orderer and group; `group=<group>` (or `-` for none) keeps one group, `sort=group` groups the rows. Group = the order's `owner`, else the orderer's groups at order time |
| `GET` | `/ui/orders/{id}` | **Order detail**: timeline, files, PR/commit, order ID, Cancel, Approve/Reject (only for callers who may), Tear down (a human merges), Dismiss (`Failed`/`Cancelled`). Each action shows a refusal (4xx/5xx) with its reason in the form. The lists leave `Dismissed` orders out |
| `GET` | `/ui/manifest.json` | sthings-portal manifest (no login): title `Orders`, one fragment |
| `GET` | `/ui/fragment/orders` | Portal overview fragment: the caller's orders open/ready/failed and the newest five, linked to their detail |
| `GET` | `/health`, `/ready`, `/version` | |

**Visibility** ([ADR 0001](docs/adr/0001-order-visibility.md)): with auth on, a
caller sees the orders it placed and those whose owner is itself or one of its
groups (from the ZITADEL project roles, as for Backstage); admins
(`AUTH_ADMIN_ROLES`) see all. Without auth everything is visible. The owner is
the `owner` parameter; without one, `status.owner`: the live sync copies the
XR's `stuttgart-things.com/owner` annotation (and `adopted-by` into
`status.adoptedBy`) as machinery (v1.20.0 or later) reports it, only from an XR
whose `order-id` label names this order. Removing the annotation empties
`status.owner`. A change that changes who sees the order is a note in the
timeline.

Everything answers at the root and under `BASE_PATH` (behind sthings-portal).
The UI has no ordering form on purpose: orders come in through the API.

On sthings-portal's overview the Orders card shows the fragment (portal
README, "Fragments"): the portal reads the manifest with its health check and
loads the fragment through its proxy every 10 s, so it is the logged-in
user's orders. Unlike the pages, the fragment carries `BASE_PATH` in every URL,
since it runs on the portal's overview without `<base href>`.

```bash
curl -X POST "$URL/api/v1/orders" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "template": "native-vm-labda-vsphere",
  "managementCluster": "machinery",
  "parameters": {"name": "demo", "use_case": "baseos", "size": "small", "owner": "group:default/platform-team"}
}'
```

### Template catalog

`GET /api/v1/templates` passes claim-machinery-api's template catalog through,
so a client needs no second URL:

- **The caller's token, and only it.** The service reads the list
  (`GET /api/v1/claim-templates`) and the detail with the caller's bearer
  token, so claim-machinery-api's role filter (`orderRoles`) and role profiles
  apply: each template comes as the caller's profile narrows it (its effective
  schema, `profile`, `mayOrder`). Without a bearer token the service answers
  401 itself and does not ask claim-machinery-api, also with auth off; it
  never uses its own token (`CLAIM_API_*`) for the catalog, which would show
  its own view. Nothing is cached, so nothing is shared between tokens.
- **Templates are left as they are**, apart from two added keys:
  `managementClusters`: `[{"name", "lab", "ready", "readyMessage", "placementPriority"}]`, the
  clusters the caller can order it on, by name; and `placement`:
  `{"managementCluster", "reason"}`, where the service would place an order
  of it that names no cluster ([Placement](#placement); `managementCluster`
  left out when there is no candidate now). A template without one is left
  out of the list, and its detail is 404; so is one the caller may not order
  (claim-machinery-api's detail serves it with `mayOrder: false`, its list
  does not). List and detail hold the same templates.
- **Which clusters:** every ManagementCluster that
  - is not `cordoned`;
  - is open to the caller (`orderRoles`, [Placement](#placement));
  - accepts the `management_cluster` value the service sends for it
    (`spec.render.clusterName`, else its name): where the caller's profile
    fixes or hides the parameter (`fixed: true`) only its default, where it
    gives an `enum` only those values; a template's own hidden default does
    not limit, the service sends the value;
  - takes the template's kind: the XR the template declares in `spec.xr`
    (`{apiVersion, kind}`) must be in the cluster's `allowedKinds`, if it has
    any, and among its capabilities (unknown or stale capabilities let it
    through, as at the intake). A template that declares no `spec.xr` is not
    offered on a cluster with `allowedKinds` (the intake refuses an XR it
    cannot check, too).
- **`ready: false`** marks a cluster whose last health check says it is not
  ready (`readyMessage` says why): an order there is refused with 409 until
  it is again. The cluster stays in the list; clients should show the flag
  (and may retry later) rather than hide the cluster.
- **One claim-machinery-api:** the catalog is read from `CLAIM_API_URL`.
  A cluster that renders with its own (`spec.render.claimApiUrl`) is judged
  by the service's templates and schema all the same.
- claim-machinery-api's 4xx (401, 403, 404, …) come back as they are, 503
  as 503, other errors and no answer as 502. A template that does not decode
  (e.g. `spec.xr` without `kind`) is left out of the list and logged; its
  detail is 502. `POST /api/v1/orders` is unchanged: a
  profile's refusal (400 with `fields`) reaches the client as
  claim-machinery-api wrote it.

```bash
curl -H "Authorization: Bearer $TOKEN" "$URL/api/v1/templates"
curl -H "Authorization: Bearer $TOKEN" "$URL/api/v1/templates/native-vm"
```

### Placement

An order that names no `managementCluster` (REST and gRPC, admins and
everyone else) is placed by the service ([ADR 0005](docs/adr/0005-placement.md)):

- **Candidates** are the clusters that are not `cordoned`, ready (not
  refused by the health check), take the template's declared kind
  (`allowedKinds`, capabilities), accept the caller's profile for
  `management_cluster`, and are **open** to the caller.
- **Open:** admins may order everywhere; everyone else on a cluster without
  `spec.orderRoles` (the default) or with one of its roles.
- **Choice:** the highest `spec.placementPriority` (default 0), then the
  name. No candidate: 409, e.g. `no management cluster accepts
  NativeVsphereVM for your roles`.
- **A named cluster:** admins any; everyone else only an open one (403
  otherwise), not necessarily the service's choice.
- The Order records `spec.placement.placedBy: service` and its first
  timeline entry says `accepted: placed by the service on <cluster>`.

```yaml
# ManagementCluster specs
spec:            # production: open to everyone, preferred
  placementPriority: 10
---
spec:            # staging: only for callers with the role order-staging
  orderRoles: [order-staging]
```

```bash
curl -X POST "$URL/api/v1/orders" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"template": "native-vm", "parameters": {"name": "demo"}}'
```

The template catalog's `placement` (`{"managementCluster": "production",
"reason": "placementPriority 10, the highest of 2 ready management clusters
that take NativeVsphereVM for you"}`) tells a client where an order would
go, so it can show that instead of a cluster picker.

## gRPC API

`order.v1.OrderService` ([`api/proto/order/v1/order.proto`](api/proto/order/v1/order.proto))
on its own port, `GRPC_PORT` (default `9090`), on every replica. It calls the
same service layer as REST: validation and rendering with the caller's token,
visibility (ADR 0001), auto-merge rules (ADR 0002), teardown (ADR 0003),
approval (ADR 0007).

| RPC | REST |
|---|---|
| `CreateOrder` | `POST /api/v1/orders` |
| `GetOrder` | `GET /api/v1/orders/{id}` (with the rendered files) |
| `ListOrders` | `GET /api/v1/orders` (`filter.mine`, `.team`, `.phase`, `.cluster`, `.all`, `.approvable`) |
| `WatchOrders` (server stream) | `GET /api/v1/orders/watch` (same options as query parameters, one implementation: `api.Server.Watch`); `send_initial` sends the current orders and `SYNCED` first, `resource_version` resumes (orders changed after it); `order_id` + `until_phases` follows one order and ends there (Cancelled/Failed/Dismissed/deleted always end it); the initial orders leave `Dismissed` out like the list |
| `CancelOrder`, `TeardownOrder`, `DismissOrder` | `POST /api/v1/orders/{id}/cancel`, `/teardown`, `/dismiss` |
| `ApproveOrder`, `RejectOrder` | `POST /api/v1/orders/{id}/approve`, `/reject` |
| `ListManagementClusters` | `GET /api/v1/management-clusters` |
| `ListTemplates`, `GetTemplate` | `GET /api/v1/templates`, `/api/v1/templates/{name}`: the template as a `google.protobuf.Struct`, the clusters typed (`management_clusters`), `placement` (`management_cluster`, `reason`) |

Auth as REST: the ZITADEL token in the `authorization` metadata
(`Bearer <token>`), `requested_by` from the token. No token or a bad one:
`Unauthenticated`; no order role: `PermissionDenied`; an order the caller may
not see: `NotFound`. Errors: 400 → `InvalidArgument` (claim-machinery-api's
fields as `google.rpc.BadRequest` field violations), 403 → `PermissionDenied`,
404 → `NotFound`, 409 → `FailedPrecondition` (a refused dismiss lists what is
left as field violations), or `Aborted` when the order moved since
`resource_version`, 502/503 → `Unavailable`, 501 → `Unimplemented`. Health (`grpc.health.v1`) and reflection need
no token.

A separate port instead of h2c on the HTTP port: no HTTP middleware or SSE
buffering in the way, and the gateway gets a plain gRPC backend
(`GRPCRoute`, `grpcRouteEnabled`/`grpcRouteHostname` in the KCL module).

```bash
grpcurl -H "authorization: Bearer $TOKEN" -d '{
  "template": "native-vm-labda-vsphere", "management_cluster": "machinery",
  "parameters": {"name": "demo", "size": "small"}
}' $GRPC_HOST:443 order.v1.OrderService/CreateOrder

grpcurl -H "authorization: Bearer $TOKEN" -d '{"order_id": "ord-…", "until_phases": ["PROpen"]}' \
  $GRPC_HOST:443 order.v1.OrderService/WatchOrders
```

## Custom resources

Group `order.machinery.stuttgart-things.com/v1alpha1`, CRDs in
[`config/crd`](config/crd), examples in [`config/samples`](config/samples).

- **Order** (namespaced, name = order ID `ord-<12 hex>`): `template`,
  `parameters`, `placement.managementCluster`, `placement.placedBy` (`service` when the service chose the cluster), `requestedBy`,
  `requestedByGroups` (the orderer's groups at intake, for grouping in the UI), `reason`,
  `cancel`, `rendered` (set by the API at intake), `autoMerge.{rule, expiresAt}` (set at
  intake when the order asked for auto-merge and a rule allowed it;
  `expiresAt` when the rule has a `maxLifetime`) and
  `lifetime.{requested, source, rule, expiresAt, limit, extensions[]}` (set at intake, [Lifetime](#lifetime); only `expiresAt` moves, later, up to `limit`; with a capacity pool the service starts it anew, `startedAt`, [Capacity](#capacity)) and
  `teardown.{attempt, requestedBy, requestedAt, reason, autoMerge.rule, decision}` (set
  by the teardown endpoint; `decision` by approve/reject in `TeardownPROpen`) and `decision.{decision, by, at, rule, comment,
  commitSHA}` (set by approve/reject, [Approval](#approval)).
  Template, placement, rendered and autoMerge are immutable; a decision too,
  except that an approval may be followed by a rejection. History entries
  may carry an `event` (`AwaitingApproval`, `Approved`, `Rejected`,
  `TeardownAwaitingApproval`, `TeardownApproved`, `TeardownRejected`,
  `ExpiryWarning`, `Extended`, `ExpiryWithdrawn`, `ExpiryReminder`,
  `WaitingForCapacity`, `CapacityAvailable`).
  `status.capacity.{pool, demand, waitingSince, deadline, position, reason, admittedAt}` is its place in a pool ([Capacity](#capacity)).
  `status.expiresAt` is when the order runs out (lifetime or `maxLifetime`).
- **ManagementCluster** (cluster-scoped): `gitops.{repository, baseBranch,
  ordersPath}` (an order's XR file is `<ordersPath>/<name>-<kind>.yaml`,
  kind = the template's `spec.xr` kind in lower case, e.g.
  `foo-nativevspherevm.yaml` and `foo-miniobucket.yaml` side by side;
  `<name>.yaml` for a template without `spec.xr`. Orders from before keep
  their `<name>.yaml`, and a new order is still refused when that old file
  holds the same XR: same API group, kind and name; #38. Known gap: the
  guard covers only that direction. A tool that still writes `<name>.yaml`
  does not see a merged `<name>-<kind>.yaml`, so the same XR can end up in
  two files; such a tool must check for `<name>-<kind>.yaml` itself),
  `render.{clusterName, environmentConfig, claimApiUrl}`
  (`claimApiUrl`: this cluster's own claim-machinery-api for rendering and
  templates; empty = `CLAIM_API_URL`, e.g. for a staging cluster),
  `machinery.{endpoint, insecure, tokenSecretRef}`,
  `flux.{name, namespace, kind, revisionField}`,
  `autoMerge.{method, rules[].{name, users, groups, templates, parameters, parameterPrefixes, actions, maxLifetime}}`
  (`actions`: `order`, `teardown`, `change`; empty = `[order]`; `maxLifetime` needs `teardown`),
  `approval.{method, rules[].{name, users, groups, templates, actions}}` (`actions`: `order`, `teardown`, `change`; empty = `[order]`; [Approval](#approval)),
  `lifetime.{default, max, warnBefore, rules[].{name, users, groups, templates, parameters, default, max}}` ([Lifetime](#lifetime)),
  `capacity.pools[].{name, match, total, demand, whenFull, maxWait}` ([Capacity](#capacity)),
  `cordoned`, `allowedKinds` (below), `orderRoles` and `placementPriority` ([Placement](#placement)), `adoptKinds` (kinds `POST /api/v1/adopt` may take; empty = adopt off), `adoptPaths` (directories of the hand-written XRs: adopt takes files from there, recovery reads them too), `adoptExclude` (XR names adopt refuses), ADR 0004. Status: the health conditions below,
  `checkedAt`, `observedGeneration`, `capabilities` (below).

### Cluster health

Every minute the service checks each ManagementCluster through its
machinery (read-only, no kubeconfig) and writes conditions to its status:

| Condition | False when |
|---|---|
| `MachineryReachable` | machinery does not answer (or its token Secret is missing) |
| `FluxReady` | the Kustomization in `spec.flux` is missing or `Ready=False` (`Ready=Unknown` while it reconciles is not a failure) |
| `CrossplaneHealthy` | a `Configuration`, `Provider` or `Function` has `Healthy=False` (the Lock collisions in crossplane-configurations take them all down at once) |
| `Ready` | any of the above is False |

`Ready=False` refuses new orders (409) like `cordoned`, and orders that have
no pull request yet wait. Orders past their PR go on. `Unknown` never
blocks: no `spec.machinery`, `spec.flux` unset, the package kinds not in
machinery's watch set, or a check older than 5 minutes (`checkedAt`; the
service is not checking). The service never cordons a cluster itself.

`kubectl get mc` shows `Ready`; `kubectl get mc <name> -o yaml` the reasons.

### Allowed kinds

`spec.allowedKinds` limits which XR kinds a cluster takes orders for, as
`Kind` (any group) or `Kind.group`:

```yaml
spec:
  allowedKinds: [MinioBucket]   # or MinioBucket.storage.stuttgart-things.com
```

Empty or unset: every kind, as before. An order whose rendered XR is not
listed is refused before its pull request: `POST /api/v1/orders` and gRPC
`CreateOrder` answer 400 (`<cluster> takes no <Kind>.<group> orders
(allowedKinds: …)`, also in `fields.managementCluster`) and create no Order;
an Order created with kubectl ends `Failed`. Unlike the capabilities below it
is configuration, so it applies always, also while machinery is unreachable.

It is about **kinds, not templates**: which kinds a cluster builds is
infrastructure and belongs to the cluster; who may order which template is
the template's `orderRoles` in claim-machinery-api (later the
PlacementPolicy). Shown in `kubectl get mc` (column `Allowed`),
`GET /api/v1/management-clusters` (`allowedKinds`) and gRPC
`ListManagementClusters` (`allowed_kinds`). The scheduler (#25) is to use it
as a filter when it picks a cluster, next to `cordoned`, `Ready` and
`capabilities`.

### Target clusters

Some templates hand something to other clusters: `clusters` of
`minio-bucket` (kcl `xr-minio-bucket` 0.9.0+, stuttgart-things#5615) gives
every named cluster its own MinIO user and its keys in Vault at
`minio-buckets/clusters/<cluster>/<bucket>`, which that cluster's External
Secrets read. Naming a cluster there is a right of its own (#106):
`spec.targetClusters` says who may name which clusters.

```yaml
spec:
  targetClusters:
    parameters: [clusters]          # default; a comma-separated string or a list
    rules:
      - name: apps-team
        groups: [group:default/apps]   # from the token's roles, as in approval rules
        clusters: [apps-*]             # names or shell patterns, * = any
      - name: martin
        users: [user:default/martin]
        clusters: [oidc-test1]
        templates: [minio-bucket]      # empty = any template
```

Every cluster an order names (rendered parameters, profile and template
defaults included) must be allowed by a rule for the orderer, else
`POST /api/v1/orders`, gRPC `CreateOrder` and the UI answer 403
(`clusters=<refused>: <orderer> may not name cluster <name> on management
cluster <mc>`, also in `fields.clusters`) and create no Order. Admins
(`AUTH_ADMIN_ROLES`) may name any cluster. **Unset or without rules: only
admins may name a cluster**; an order that names none is not affected.
Listed in `GET /api/v1/management-clusters` (`targetClusters`). An Order
created with kubectl is not checked (its author already writes to the
service's namespace).

### Capabilities

With the same check the service reads what the cluster can build
(`status.capabilities`, #32): `kinds[]` from its XRDs (`kind`, `group`,
`versions`, and the `configuration`/`configurationVersion` that installed it,
through the XRD's owning ConfigurationRevision) and the names of its
`environmentConfigs`. An order whose rendered XR (apiVersion + kind) the
cluster does not offer is refused at intake with 400, and an order created
with kubectl ends `Failed` before its pull request. No data never refuses:
machinery does not watch `CompositeResourceDefinition`, reports none, or
`observedAt` is older than 15 minutes.

An XR selects its EnvironmentConfig by a **label value**, not by its name:
`spec.environmentConfig` against the label `<configuration>.<group>/environment`
(e.g. `proxmox-vm.resources.stuttgart-things.com/environment: labul`). A
missing one does not fail, the XR builds with the defaults. With machinery
rendering labels (machinery#117, info field `Labels` on `EnvironmentConfig`)
the service keeps the values of every `…/environment` label in
`capabilities.environments` and refuses an XR whose `spec.environmentConfig`
none of them has (400). The label key comes from the XR's Configuration;
the package manager's long name (`stuttgart-things-crossplane-configurations-proxmox-vm`)
matches its short prefix (`proxmox-vm`); of two matching keys the longer
prefix wins (`rancher-cluster` before `cluster`). An XR that sets an
`environmentConfig` while no EnvironmentConfig carries the label key of its
Configuration at all is refused too (400, or `Failed` before the pull
request): it would build with the defaults (stuttgart-things#4935). No check
when the XR sets no `environmentConfig`, or without labels from machinery.
When the XR's Configuration is unknown (an XRD installed by hand, or
machinery does not watch `Configuration`), the order is not refused: the
pull request says **Not checked by the service** and the timeline gets the
same note, so the reviewer checks the environment.
`CrossplaneHealthy` needs machinery to watch the three package kinds
(`pkg.crossplane.io`, the shared watch config in stuttgart-things/flux
`cicd/machinery`); without them it stays Unknown.

The live side comes from machinery's gRPC `GetResourceDetail` (kind + name of
the rendered XR). The Applied check reads the Flux Kustomization through
machinery too, so machinery has to watch it with an info field labelled
`Revision` for `status.lastAppliedRevision` (the shared watch config in
stuttgart-things/flux `cicd/machinery` does; another label goes in
`spec.flux.revisionField`). Without `spec.flux` an
order goes from Merged to Building once machinery sees its XR.

## Configuration

| Variable | Purpose | Default |
|---|---|---|
| `CLAIM_API_URL` | claim-machinery-api base URL | required |
| `CLAIM_API_TOKEN` or `CLAIM_API_OIDC_CLIENT_ID`/`_CLIENT_SECRET`/`_TOKEN_URL`/`_SCOPE` | the service's own identity, used for Orders created with kubectl | - |
| `GITHUB_APP_ID`/`_INSTALLATION_ID`/`_PRIVATE_KEY_FILE` | bot identity for branches and PRs (preferred) | - |
| `GITHUB_TOKEN` | alternative to the App | - |
| `GITHUB_API_URL` | GitHub API | `https://api.github.com` |
| `AUTH_OIDC_ISSUER`, `AUTH_OIDC_AUDIENCE`, `AUTH_OIDC_CA_FILE`, `AUTH_ORDER_ROLES`, `AUTH_ROLES_CLAIM`, `AUTH_ADMIN_ROLES`, `AUTH_ROLE_GROUPS`, `AUTH_TRUST_FORWARDED_USER` | ZITADEL auth, as in claim-machinery-api | off |
| `ORDER_NAMESPACE` | where Orders live | the pod's namespace |
| `PORT`, `BASE_PATH` | API/UI | `8080`, - |
| `GRPC_PORT` | gRPC API | `9090` |
| `METRICS_ADDR`, `PROBE_ADDR` | controller-runtime | `:8081`, `:8082` |
| `LEADER_ELECT` | leader election for the controller (the API runs on every replica) | off |
| `PR_POLL_INTERVAL`, `LIVE_POLL_INTERVAL` | how often PR/Flux and machinery are checked | `1m`, `30s` |
| `READY_POLL_INTERVAL` | how often machinery is checked for a Ready order; in the first 10 minutes after Ready it is `LIVE_POLL_INTERVAL` (if shorter), for what is known only then, e.g. a VM's IP | `5m` |
| `LOG_FORMAT`, `DEBUG` | `json`; debug logging | text, off |
| `HOMERUN_URL`, `HOMERUN_AUTH_TOKEN` | global homerun2 omni-pitcher for order messages (a ManagementCluster's `spec.notifications.homerun` wins) | off |
| `PUBLIC_URL` | the service's external URL with its base path, for the order link in messages | - |

The GitHub App needs `contents: write` and `pull_requests: write` on the
GitOps repository; for auto-merge also `checks: read` and `statuses: read`.

## Notifications

The service pitches one homerun2 message per phase change that needs the
recipient (#72): `PROpen` (please review and merge PR #n; with auto-merge,
that the service merges it), `Ready` (cluster, address), `Failed` (the
reason), `TeardownPROpen` and `Deleted`, and the approval events
([Approval](#approval)): awaiting approval, approved, rejected (with the
reason), tagged `approval`. Other phases and notes within a phase send
nothing. The recipient (`assigneename`) is the order's owner
(`user:…` or `group:…`), else the orderer. Each message goes out once,
after the status update that records the phase; sending is best effort (a
failed pitch is logged, not retried). An Order rebuilt by recovery does not
announce `PROpen` or `Ready` again.

Each lab has its own homerun2, so a ManagementCluster names its own
omni-pitcher, otherwise `HOMERUN_URL` is used:

```yaml
spec:
  notifications:
    homerun:
      url: https://homerun2-omni-pitcher.labul.example
      tokenSecretRef: {name: homerun-labul}   # key "token", service namespace
    # disabled: true                          # no homerun2 pitches (the inbox still gets them)
```

Delivery to people (mail through homerun2-notification-catcher and Mailpit,
an inbox in the UI) builds on these messages (#73).

## Inbox

Every message also lands in the service's inbox (#73), whether or not a
homerun2 is configured: a `Message` object (`kubectl get msg`) named
`<order>-<timeline index>`, owned by the Order (deleting the Order deletes
its messages; a Dismissed order keeps them).

| View | Shows | Who |
|---|---|---|
| `mine` (default) | messages for the caller, or about orders the caller placed | everyone |
| `group` | messages for one of the caller's groups (ZITADEL project roles in the token, at read time) | everyone |
| `all` | every message | admins (`AUTH_ADMIN_ROLES`) |

Read marks are per user (`status.readBy`): reading a group message does not
mark it read for the rest of the group. Without auth every view shows
everything.

- UI: `ui/inbox?view=mine|group|all` (refreshes every 30s), "Inbox (n)" in
  the order list's tabs.
- REST: `GET /api/v1/messages?view=…&unread=true`,
  `POST /api/v1/messages/{id}/read`.
- gRPC: `ListMessages`, `MarkMessageRead`.

## Usage text

While an order is Ready it carries `status.usage`: how to use what it
built, one Markdown text for every client (UI "How to use", REST
`GET /api/v1/orders/{id}/usage`, JSON or with `Accept: text/markdown` the
text alone, gRPC `Order.usage`, the Ready message). It is put together from

1. the **template part**: the ClaimTemplate's `spec.usage`
   (claim-machinery-api#198), read when the order is rendered and kept in
   `rendered.usage`, so a later change of the template does not change
   an existing order's text (orders rendered before have none; recovered
   and adopted orders neither),
2. the **cluster part**: the ManagementCluster's `spec.usage`,
3. the **runtime part**, which every order has: XR, cluster, Ready since,
   address and machinery's info fields.

Both are Go `text/template`s over the same keys; a missing key is empty:

```yaml
spec:
  usage: |
    Get an OIDC kubeconfig for {{ .cluster.name }} with
    `kubectl oidc-login`, then: `kubectl -n {{ .params.name }} get all`.
```

| Key | What |
|---|---|
| `.order` | `id`, `template`, `requestedBy`, `owner`, `ownerKind`, `ownerName` (the owner ref split, e.g. `user` and `mcfly` from `user:default/mcfly`; text/template has no string functions), `readySince` |
| `.params` | the rendered parameters |
| `.xr` | `apiVersion`, `kind`, `name`, `namespace` |
| `.live` | `found`, `ready`, `statusMessage`, `address`, `info.<field>` |
| `.cluster` | `name`, `lab`, `values.<key>` (the cluster's `spec.usageValues`) |

Usage texts name where to get a secret (Secret name, how to fetch it),
never the secret. The text is rendered again when its input changes
(`renderedAt` moves only then) and dropped once the XR is gone. A broken
template or cluster part is left out; the rest stays and
`status.usage.error` says which.

### User-facing and platform-facing (#81)

Template and cluster each have two texts: `spec.usage` is **user-facing**,
for whoever consumes what the order built (where it is, how to reach it, a
working example), and `spec.platformUsage` is **platform-facing** (XR,
Composition, ProviderConfig, Headlamp, kubelogin, debugging). Admins and
the roles in `USAGE_PLATFORM_ROLES` (comma list, KCL
`config.usagePlatformRoles`) get both; everyone else gets the user parts
only: REST (order, list, watch, `/usage`), gRPC and the UI drop the
platform parts and the rendered `platformUsage` for them. That is
presentation, not access control: the Order resource holds every part, so
neither text ever holds a secret.

A cluster's `spec.usageValues` (key → value, e.g. `minioConsole`,
`minioEndpoint`) are `.cluster.values` in both texts, so a ClaimTemplate
can link what the cluster provides without naming a lab:

```yaml
# ManagementCluster
spec:
  usageValues:
    minioConsole: https://artifacts-console.example.com
# ClaimTemplate
spec:
  usage: |
    [Open the bucket]({{ .cluster.values.minioConsole }}/browser/{{ .params.name }})
```

`status.usage.text` is the user parts joined; `status.usage.parts` (gRPC
`Usage.parts`) has every part apart, each with `kind` (`template`,
`cluster`, `runtime`), `audience` (`user`, `platform`; empty = user), a
plain-text `title` and its Markdown `text`. The UI's order
page renders them as Markdown (goldmark, raw HTML shown as text, links in
a new tab): the template part first, the cluster part folded when there is
a template part and open when there is none, the runtime part left out
because the order card shows it, the platform parts folded at the end
("Platform details"). The inbox and the homerun2 message keep the joined
user text, runtime part included.

## Auto-merge

An order normally waits for a human to merge its pull request. It is merged
by the service only when the order asks for it (`"autoMerge": true`,
`claims order --auto-merge`) and a rule of its ManagementCluster allows it:

```yaml
spec:
  autoMerge:
    method: merge                 # merge (default), squash, rebase
    rules:
      - name: persona-test-vms
        groups: [group:default/ai-personas]   # or users: [user:default/<name>]
        templates: [native-vm-labul-proxmox]  # empty = any
        parameters: {size: [small]}           # rendered values, defaults included
        parameterPrefixes: {name: [persona-]} # optional: rendered value starts with one
```

No matching rule: the order is refused with 403. A matching order merges once
the checks on the PR's head commit passed (`success`, `neutral`, `skipped`;
no checks at all after a minute counts as passed). Per check name only the
newest run counts, across workflow runs; a check whose newest run was
`cancelled` is waited for, not failed (#59). A failed check, a rule
that was removed or narrowed, or a PR GitHub will not merge leaves it to a
human; condition `AutoMerge` says why. While the PR is open, `status.message`
shows the same state (`pull request <url>; auto-merge: waiting for checks: …`),
so clients that only read the message (claims) see it too.

A rule with `maxLifetime: 1h` (and `actions: [order, teardown]`) limits how
long its orders live: the intake sets `spec.autoMerge.expiresAt`, and when it
is reached the service cancels the order (before the merge) or tears it down
itself (after it, reason `expired: …`, auto-merged under the rule). So test VMs
whose runner died do not stay on shared hardware. Decision and limits:
[ADR 0002](docs/adr/0002-auto-merge.md).

## Lifetime

Orders can live for a set time (#30, [ADR 0008](docs/adr/0008-order-lifetime.md)).
The ManagementCluster says how long by default and at most:

```yaml
spec:
  lifetime:
    default: 168h          # orders that ask for none; unset = no expiry
    max: 720h              # from the intake, extensions included
    warnBefore: 24h        # default 24h; 0s = no warning
    rules:                 # first match wins; users/groups empty = everybody
      - name: dev-vms
        groups: [group:default/dev]
        templates: [xr-native-vm-labul]
        default: 72h
      - name: llm-key-sandbox
        templates: [llm-key]
        parameters: {type: sandbox}   # exactly these values; empty = any
        default: 720h
```

`parameters` compares the rendered values, so defaults of the template and
the profile count. As the first match wins, such a rule stands before the
general one of the same template.

An order asks for its own with `"lifetime": "7d"` (`claims order --lifetime 7d`),
else it gets the default. `warnBefore` before the expiry it is warned (inbox,
homerun/Teams). Whoever may see it extends it (`POST /api/v1/orders/{id}/extend`,
the UI, `claims orders extend`), up to the max. When it runs out the service
cancels it before the merge, or opens the delete-claim pull request after it,
which **always waits for a human** (or an approver, [Approval](#approval)),
also when the order's auto-merge rule allows teardowns. Only an auto-merge
rule's `maxLifetime` (above) still tears down without one. Every 24h, at most three times,
a reminder says that the teardown is still open. Extending the order then
closes that pull request again. Extending within `warnBefore` sends no second
"expires soon": the "extended" message names the new expiry.

The lifetime counts from the intake, not from Ready: approval and build
use up part of it. That does not matter for days (the usual 7d), but a
lifetime of minutes can run out while the order is still being built;
ask for enough, or extend. Orders in a [capacity pool](#capacity) are the
exception: theirs starts anew after the wait and at the first Ready.

## Capacity

What orders build shares hardware. A pool says how much they may take
together; an order that does not fit now is accepted and waits
([ADR 0010](docs/adr/0010-wait-for-capacity.md)). Without a pool nothing
changes.

```yaml
spec:
  capacity:
    pools:                       # the first one that matches an order applies
      - name: kata-labul
        match:
          templates: [micro-vm]
          parameters: {cluster: kata-labul}   # optional, exact values
        total: {memory: 26Gi, disk: 140Gi}    # for the orders; keep a reserve
        demand:
          parameter: size                     # what says how big an order is
          values:
            S: {memory: 4Gi, disk: 20Gi}
            M: {memory: 8Gi, disk: 40Gi}
        whenFull: wait                        # default; reject = refuse it
        maxWait: 24h                          # default; then it is cancelled
```

- **It counts, it does not measure.** The service adds up the demand of its
  own orders. An order counts from the moment it gets its place until it is
  `Deleted`, `Cancelled` or `Dismissed`; one that `Failed` after its merge
  still counts. Orders from before the pool, recovered and adopted ones count
  too. Whatever else runs there must be left out of `total`.
- **First come, first served.** A small order does not pass a larger one that
  waits. `status.capacity` and the UI show the position and what is missing;
  no time is promised. Going on needs nobody: the service looks again every
  `PR_POLL_INTERVAL`.
- **Nothing is in git while it waits**, so cancelling leaves nothing behind.
- **Refused at once** (409, no Order): an order larger than the pool, a size
  without an entry in `demand.values`, and with `whenFull: reject` one that
  does not fit now. If an order that already counts has no entry, the pool is
  not ready and refuses all its orders until the configuration is right.
- **A change** ([ADR 0009](docs/adr/0009-change-an-order.md)) that takes more must fit now and
  must not pass a waiting order, else 409; it does not queue.
- **Lifetime**: it does not run while the order waits. It starts anew when the
  order gets its place and once more when it is Ready for the first time;
  `max` moves along. An auto-merge rule's `maxLifetime` still counts from the
  intake.
- **Messages**: one when it starts to wait, one when it goes on, and the usual
  one when it is cancelled.

`GET /api/v1/management-clusters` (`capacity`) and gRPC
`ListManagementClusters` list the pools with `total`, `used`, `free` and
`waiting`. An Order that waited when its status was lost (a restore from a
backup) ends `Failed`, as any order without a trace in git: order it again.

## Approval

On a cluster with approval rules, someone other than the orderer can approve
or reject an open order through the API (Backstage, claims, the UI) instead
of merging or closing its pull request in GitHub:

```yaml
spec:
  approval:
    method: squash                          # optional; default autoMerge.method, else merge
    rules:
      - name: platform
        groups: [group:default/platform]    # or users: [user:default/<name>]
        templates: []                       # empty = any
```

`POST /api/v1/orders/{id}/approve` records the approver from the token in
`spec.decision`. The service comments on the pull request, notes it in the
history, and merges it the way auto-merge does: once the checks on the head
commit pass, pinned to the head SHA, with the cluster's method. It merges only
while the head is still the commit that was approved (otherwise condition
`Approval` = `HeadMoved` and a human decides). `POST …/reject` with a `reason`
closes the pull request with a comment and cancels the order. The orderer, and
an owner who is the caller, do not approve their own order (403), unless a
rule that lets them approve it has `selfApproval: true`; the pull request
comment and the history then call it a self-approval. The orderer
may reject it. An approver must also be able to see the order (ADR 0001).
Without `spec.approval` both endpoints answer 403 and nothing else changes. The
merge is the GitHub App's, as for auto-merge. Decision, alternatives and limits:
[ADR 0007](docs/adr/0007-approval.md).

**Teardowns** (#101): a rule with `actions: [teardown]` (or `[order, teardown]`)
lets its approvers decide teardowns too. While an order is in `TeardownPROpen`,
the same endpoints act on the delete-claim pull request: approve records
`spec.teardown.decision` and the service merges it once its checks pass (then
the fleet repo deletes the XR, condition `TeardownApproval`); reject closes it
and the order goes back to the phase the teardown started from (usually
`Ready`), the reason in the history. Nobody approves the teardown of an order
they placed or own, or one they asked for; whoever asked for it may reject
(withdraw) it. Rules without `actions` keep covering orders only.

**Changes** (#67, [ADR 0009](docs/adr/0009-change-an-order.md)): a rule with
`actions: [change]` does the same for the `change-claim/<xr>` pull request
while an order is in `ChangePROpen`: approve records `spec.change.decision`
and the service merges it once its checks pass (condition `ChangeApproval`,
then `Changing` and `Ready`); reject closes it and the order stays as it was.
Nobody approves a change of an order they placed or own, or one they asked
for; whoever asked for it may reject (withdraw) it. A cluster that has rules
only for teardowns or changes does not hold orders for approval: their pull
requests wait for a human merge as without rules. An auto-merge rule with
`actions: [change]` lets the orderer's change merge itself (`autoMerge: true`
on `POST .../change`, condition `ChangeAutoMerge`); the rule has to cover the
parameters after the change. Messages: `ChangeAwaitingApproval`,
`ChangeApproved`, `ChangeRejected`, `ChangeWithdrawn` and `Changed`, tagged
`change` (the approval ones also `approval`).

## Deployment

KCL module in [`deployment`](deployment): namespace, the two CRDs, service
account, ClusterRole/-Binding, ConfigMap, Deployment, Service, optional
Ingress or HTTPRoute, optional GRPCRoute for the gRPC API, and
ManagementCluster objects. CRDs and RBAC come from
`deployment/generated` (copied from `config/` by `task generate`; CI fails
when they drift).

```bash
task render     # Dagger KCL module with tests/kcl-deploy-profile.yaml
```

Secrets stay outside the module: `githubAppSecretName` (key
`private-key.pem`, mounted as a file) and `existingSecretName` (environment,
e.g. `CLAIM_API_OIDC_CLIENT_SECRET`), each made by External Secrets or by
hand. The machinery tokens are the Secrets the ManagementClusters name.

A release (semantic-release on `main`) publishes the binaries
(GoReleaser), `ghcr.io/stuttgart-things/machinery-order-service:<version>`
(ko, distroless static) and the kustomize base
`ghcr.io/stuttgart-things/machinery-order-service-kustomize:<version>` pinned
to that image.

## Development

```bash
task generate          # deepcopy, CRDs, RBAC, deployment/generated, gRPC code (needs protoc)
task test              # unit tests + envtest (controller and serve end to end)
task build-local       # ./bin/machinery-order-service
task run               # against the current kubeconfig
task lint              # golangci-lint (Dagger)
task build-test        # build + all tests incl. envtest (Dagger)
task build-scan-image  # ko image to ttl.sh + Trivy (Dagger)
```

Tests use fakes for everything outside: `internal/delivery/githubfake`
(GitHub), `internal/render/rendertest` (claim-machinery-api),
`internal/machinery/machinerytest` and an in-process gRPC server (machinery).

## Not here yet

- removing old records automatically (say, `Dismissed` or `Deleted` orders
  older than N days: delete or archive the CR); today a dismissed order stays
  until someone deletes it
- adopting ClusterStacks: only once `hack/claim-deletion.py` in the fleet
  repo can tear them down ([ADR 0004](docs/adr/0004-recover-adopt.md))
- the scheduler (InfraTarget, PlacementPolicy, capacity):
  stuttgart-things/stuttgart-things#4298, stuttgart-things/stuttgart-things#4299
- UI stages 2–4 (stuttgart-things/stuttgart-things#4300); a direct ZITADEL
  browser login (today: the portal's forwarded user or a bearer token)

Done since this list was first written: teardown after the merge as a
delete-claim pull request ([ADR 0003](docs/adr/0003-teardown.md), v0.5.0), the
gRPC API ([gRPC API](#grpc-api), v0.8.0) and the template catalog ([Template catalog](#template-catalog), #51).
