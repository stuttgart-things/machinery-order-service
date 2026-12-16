# 0004: Recover lost Orders from git and adopt hand-written XRs, on request

- Status: accepted
- Date: 2026-11-28

## Context

An Order CR is the service's only memory of an order. It can go: a new
infra cluster, a restored backup without the CRs, a `kubectl delete`.
Deleting an Order never tears anything down (the finalizer only closes an
open pull request), so after that the VM still runs and its file is still on
the base branch, but nobody follows it: no live status, no teardown through
the service, the orderer cannot see it.

Git still holds what the Order knew (stuttgart-things/stuttgart-things#4823):

- the XR file in the cluster's `spec.gitops.ordersPath`, with the
  `stuttgart-things.com/order-id` label and annotation, `source-path`,
  `management-cluster`, `requested-by` and `owner`;
- the commit with the `Order-Id:` trailer that brought it in (a squash merge
  keeps the trailer), the files that commit added, and its pull request;
- the live XR on the management cluster, through machinery.

What git did not hold is the ClaimTemplate the order was rendered from:
`spec.template` is required and immutable.

## Decision

### Recovery runs on request, for admins

`POST /api/v1/recover` (`{"managementCluster": "...", "dryRun": true}`; no
cluster = all) rebuilds the missing Orders. It is not a background scan: an
Order someone deleted on purpose would come back on its own, and the scan
would create Orders in other people's names without anyone asking. Only
admins may call it (it creates Orders for every orderer); `dryRun` lists
what would be created and why files are skipped.

### What a recovered Order is

For each XR document in the orders directory that names its own file
(`source-path`) and carries an order-id without an Order of that name:

- name and label = the order-id; `spec.requestedBy` = the file's
  `requested-by`; placement = the cluster.
- `spec.rendered.files` = the files as they are on the base branch: the XR
  file first, then every file the trailer commit added that carries the same
  order-id (a target-path file outside the directory, e.g. a host
  ScrapeConfig). Without a trailer commit: the files in the directory with
  that order-id.
- `spec.recovered` = path, trailer commit, merged pull request, who, when.
- `spec.template` = the XR's `stuttgart-things.com/template` annotation,
  which intake writes on every XR from now on. Older files get
  `recovered:<Kind>`: an honest placeholder, not a guess.

Skipped (listed with the reason): an order-id that is no valid Order name,
the same order-id in two files, a file that names another management
cluster. Hand-written XRs (no order-id) are left alone: that is Adopt.

### Phase Recovered, then the normal follow

The controller sees `spec.recovered` on a fresh Order, fills the status a
merged order would have (XR ref, files, delivery with the trailer commit as
merge SHA and the pull request) and sets phase `Recovered`. From there the
live XR decides, as after `Applied`: `Building`, `Ready`; an XR machinery
does not see stays `Recovered` ("not yet"). The Flux check is skipped: the
file is on the base branch already. A recovered order can be torn down like
any merged one (`Recovered` is teardownable); the teardown removes all its
files.

### Open pull requests

The base branch is not all git holds. Recovery also reads the open pull
requests against it whose commits carry an `Order-Id:` trailer (the service
writes one into every commit, the order's and the teardown's):

- **an order not merged yet** (its XR file goes into the cluster's orders
  directory, the order-id is not on the base branch): the Order gets the
  files as on the branch head and starts in `PROpen`, following that pull
  request (merged → `Merged`, closed → `Cancelled`) -- no second PR.
- **an open teardown** (branch `delete-claim/...`) of an order whose file is
  on the base branch: the Order starts in `TeardownPROpen` with
  `spec.teardown` attempt 1 and that pull request in `status.teardown`;
  merged → `TearingDown`, closed unmerged → back to `Recovered`.

The finalizer closes an open pull request when its Order is deleted, so
this matters when CRs vanish without it running (a lost or restored
cluster). Not recovered: orders already torn down (their files are gone),
pull requests without a trailer (opened by hand or by the claims CLI).

### Adopt: a hand-written XR becomes an order

`POST /api/v1/adopt` (`{"managementCluster", "path", "template",
"parameters", "reason", "dryRun"}`), admins only, takes over the XR in
`path` on the base branch: the one document there that names its own file
(`source-path`).

**Adopt is off until a cluster opens it.** `spec.adoptKinds` of the
ManagementCluster lists the kinds it may adopt (written like
`allowedKinds`); empty = adopt is off there (403). `spec.adoptPaths` lists
the directories of its hand-written XRs; adopt takes files only from
there. Nothing about which XRs or kinds is in the code. A kind goes into
`adoptKinds` only once the fleet repo can tear it down: **ClusterStack stays
out until `hack/claim-deletion.py` can remove one** (today it refuses them,
`hack/teardown-clusterstack.sh` is the way); an adopted ClusterStack could
not be torn down through the service. Starting values: LabDA `machinery`
`[MinioBucket]`, LabUL `machinery-labul` `[NativeProxmoxVM, MinioBucket]`. The service opens a pull request (branch `adopt/<xr>`,
`chore(machinery): adopt <Kind> <name> as order <id>`) that replaces the file
with **only these additions**: the `order-id` label, the `order-id`
annotation, the `template` annotation, `stuttgart-things.com/adopted-by`
(the caller, from the token) and, when the file names no
`stuttgart-things.com/owner`, the owner (one-line edits, the rest of the
file byte for byte). The kustomization is not touched. After the merge the
order follows the XR (`Merged` → `Applied` → `Ready`) and can be torn down
through the service. `dryRun` answers with the order ID and the lines it
would add, and creates nothing.

- **owner** is required when the file names none: without one only admins
  (and the adopter) would see the order. A file's own owner is kept; a
  different one in the request is refused (409), adopt does not change
  lines. The owner goes into the Order's parameters, where visibility
  reads it. Recovery reads `owner` and `adopted-by` back from the file
  (for every recovered order the owner; `adopted-by` is the orderer when
  the file has no `requested-by`).
- **template** is optional. Given, the service test-renders it (name = the
  XR's name plus `parameters`) and refuses it when the rendered XR is of
  another kind or API group. Not given: `adopted:<Kind>`, so the origin
  stays visible (`recovered:<Kind>` is recovery's). When claim-machinery-api
  cannot answer the test render (5xx, no answer; after one retry), adopt
  answers 502/503 with the cause, not 400: the request is fine, try again
  (machinery-order-service#44; `POST /api/v1/orders` the same).
- **Refused**: a cluster with empty `adoptKinds` or a kind not in it (403);
  a file outside `adoptPaths`; XR names in the ManagementCluster's
  `spec.adoptExclude` (403) -- the exclusions live with the cluster, not in
  the code; a kind outside `spec.allowedKinds`; an XR with an `order-id` already (409:
  recover it); a file in the orders directory; a file another live Order
  adopts already (409); a file with no or several self-naming documents.
- The pull request carries the SHA-256 of the file as it was adopted: if
  the file changed on the base branch since, the order ends `Failed`
  instead of overwriting the change. It is checked only when the adopt
  pull request is opened. A later change of the file on the base branch
  does not touch the order; teardown and recovery take the file as it is
  then.

Recovery reads the `adoptPaths` besides the orders directory -- there only
documents with an `order-id`, i.e. adopted ones -- so an adopted order whose
CR is lost comes back with its ID (an open adopt pull request too, in
`PROpen`).

### The XR's scope

A hand-written file may carry a `metadata.namespace` its XR does not have:
Kubernetes ignores it for a cluster-scoped kind (a `MinioBucket` with
`namespace: default`). The service used to copy it into the Order's XR
reference and asked machinery for a namespaced object that does not exist,
so the order never left `Applied` (machinery-order-service#45).

- Adopt and recovery ask machinery for the live XR's scope and keep it:
  `spec.adopted.xrScope` / `spec.recovered.xrScope`, and
  `status.xrRef.scope` (`Cluster` or `Namespaced`). A `Cluster` XR is
  followed without a namespace. The file stays as it is. The dry runs show
  the `scope`.
- For Orders without a known scope (older ones, or machinery did not see
  the XR then), the lookup that finds nothing with the namespace tries once
  without it. machinery answers such a request by name alone, which only
  matches cluster-scoped objects (its informer cache keys namespaced ones
  as `namespace/name`); a hit that reports a namespace anyway is not taken.
  A namespaced XR of the same name in another namespace is never the
  order's. The corrected reference is kept in the status.

### Backup and restore (#100)

`POST /api/v1/recover` is the way back after lost Orders. A backup tool
(K10, Velero) restoring the namespace must at least not hurt. It brings an
Order back with spec, labels, annotations and finalizer, but without its
status (a subresource) and with a new UID; its Messages come back without
ownerReferences. Replaying such an Order announced every phase again and,
when its pull request had been closed, opened a new one.

- The controller keeps the UID of the Order it added the finalizer to in
  the annotation `order.machinery.stuttgart-things.com/uid`. An Order with
  the finalizer, no phase and another UID there lost its status (an Order
  whose first status update failed carries its own UID).
- Its status is rebuilt from git like a recovered Order's: its open pull
  request → `PROpen`; its `Order-Id:` commit on the base branch with the XR
  file still there → `Recovered`, then the live XR decides (an open
  teardown pull request is followed, a teardown without one is taken as
  withdrawn, because git cannot tell a rejected one from one not opened
  yet); the commit, but the file is gone → `Deleted`; neither → `Failed`
  (cancelled, rejected or failed before its merge; order again).
- The pass that rebuilds the status announces nothing, and an Order with
  `Recovered` in its timeline does not announce `Ready` again. The
  restored Messages are adopted (ownerReference by the `order-id` label);
  a new Message whose name a restored one holds gets the Order's UID
  prefix as a suffix.

## Consequences

- Recovery needs only GitHub reads (contents, commits, commit pulls) the
  service's App already has; machinery#116 (find XRs by label) is not
  needed, git is the index.
- `Order-Id:` trailers and the `order-id` annotation are now load-bearing:
  a hand edit that drops them makes an order unrecoverable.
- A recovered Order with `recovered:<Kind>` matches no auto-merge rule that
  names templates; a teardown of it is merged by a human.
