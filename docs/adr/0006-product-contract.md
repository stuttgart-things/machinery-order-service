# 0006: Every orderable product states its contract

- Status: proposed
- Date: 2026-12-10
- Tracking: #84

## Context

An order says what is built, not what the orderer can rely on afterwards.
The usage text (#72) answers "how do I use it"; nothing answers "for how
long, how protected, within which limits, with which rights".

The namespace shows how open this is. The template `xr-namespace-minimal`
takes a name and a free-text ProviderConfig as target, and its usage text
says honestly: "The namespace brings no RBAC of its own: what you may do in
it is your role on that cluster." There is no quota, no backup and no
lifetime, and the namespace silently shares the fate of a cluster that may
be torn down or rebuilt. Whoever orders it cannot tell any of this before
ordering, and the platform cannot tell what it promised.

The questions are the same for every product (namespace, bucket, VM,
database):

- **Where and how long does it live?** Is it bound to a cluster that may
  not live forever? Is there a default or maximum lifetime (#30)?
- **Is it backed up?** Configuration only, data too, or nothing?
- **How big may it get?** Quotas, sizes.
- **What may I do with it, and who is "I"?** Rights of the owner, user or
  group (the owner parameter, stuttgart-things/crossplane-configurations#593).
- **What does a teardown remove, what stays?**
- **What kind of offer is it?** Experimental, for development, for a team.

They do not all need an answer at once, but each needs an **honest,
visible** one, including "none".

## Decision (proposed)

### 1. A contract per template, closed vocabulary

A ClaimTemplate gets `spec.contract` (claim-machinery-api, written by the
template's author next to `spec.usage`). Every field has a fixed set of
values; `none` is a valid answer and better than a missing field.

```yaml
spec:
  contract:
    stage: dev                 # experimental | dev | team (below)
    lifetime:
      default: 30d             # empty = no limit
      max: 90d
      boundTo: cluster         # cluster: ends with its cluster | independent
    backup: none               # none | config | data
    sizes: [small, medium]     # quota tiers the parameters offer (below)
    access: namespace-edit     # what the owner gets; none = their role on the cluster decides
    teardown: removes-all      # removes-all | keeps-data | ...
    notes: |                   # Markdown, the rest a person must know
      No NetworkPolicy isolation from other namespaces of the cluster.
```

`claim-machinery-api` validates the vocabulary at load, as it does with
`spec.xr` and `spec.usage`, and refuses an unknown value. Templates without
`spec.contract` stay valid; clients show "no contract stated".

### 2. The cluster adds what only it knows

The template cannot know the target's life. A ManagementCluster (and,
where a product lands on another cluster, the target's entry in the
platform's cluster list) states its own part:

```yaml
spec:
  contract:
    lifecycle: long-lived      # ephemeral | long-lived
    retiresAt: ""              # set when the cluster is going away
    backup: [config]           # what this cluster can back up
```

The **effective contract** is the template's, limited by the cluster: a
template offering `backup: data` on a cluster that can only back up
`config` shows `config`, and says so. A template with `boundTo: cluster` on
an `ephemeral` cluster shows that it ends with the cluster.

### 3. Promised at order time, kept with the order

The catalog (`GET /api/v1/templates[/{name}]`, gRPC) adds the effective
contract per cluster the caller may use, so forms show it **before** the
order. The intake stores it in `spec.rendered.contract`, immutable like
`rendered.usage`: what was promised when ordering stays visible, even if
the template changes later.

### 4. Stages: a shared meaning

| Stage | Means |
|---|---|
| `experimental` | may disappear without notice, no backup, no support |
| `dev` | for development; ends with its cluster, small sizes, lifetime limited |
| `team` | for a team's ongoing work; owner group gets rights, backup as stated, no default end |

A template's `stage` sets defaults for the other fields; explicit fields
win. The table is the platform's offer and changes only by a new ADR.

### 5. Declare first, enforce per field later

Phase 1 only states and shows the contract; it changes nothing that is
built. Each field becomes enforced in its own step, in the product's
module or the service:

| Field | Enforced by |
|---|---|
| `lifetime` | the service (#30: expiry, warning, extend) |
| `sizes` | the module (`ResourceQuota`/`LimitRange` per tier, xr-namespace) |
| `access` | the module (`RoleBinding` for the owner, user or group, #593) |
| `backup` | platform backup (to be chosen), selected by labels the module sets |
| `boundTo` + `retiresAt` | the service: when a cluster gets `retiresAt`, its bound orders get an inbox/homerun2 message with the date; no automatic migration |

A field that is stated but not yet enforced says so in the order view
("stated, not enforced").

### 6. Where it is shown

The template catalog and the order form (Backstage, `claims`, the order
service UI) before ordering; the order page as a "Contract" card next to
"How to use"; the usage text may refer to it (`.contract`).

## Consequences

- Orderers know before ordering what they get, including what they do not
  get. A namespace that ends with its cluster says so.
- Template authors must answer the questions once per template. "none" is
  an acceptable answer; silence is not.
- The platform has a list of promises to measure itself against, and
  changing a promise becomes visible (a new template version, a new ADR
  for the stages).
- Phase 1 adds fields and display only; no running order changes.
- Contract fields overlap with the usage text (teardown behaviour today is
  prose in `spec.usage`). Once `teardown` is in the contract, the usage
  text should refer to it instead of repeating it.

## Open questions

- Is a contract per template enough, or do sizes and stages need to be
  per parameter value (one template, `stage: dev|team` as an enum)?
- Where does the target cluster's part live when it is not a
  ManagementCluster (namespace on `harvester` through a ProviderConfig)?
  The platform's cluster list, a capability, or the ProviderConfig?
- Which backup (Velero, provider snapshots) and who restores?
- Migration on cluster retirement: only notice, or a re-order onto another
  cluster offered by the service?
- Group rights depend on Backstage groups reaching the ZITADEL token
  (stuttgart-things/crossplane-configurations#593).
- **Cost.** Should the contract carry a `cost` field (a price per size
  tier, or "centrally funded")? FinOps practice says: show costs first
  (showback) for a few months, charge them (chargeback) only once the
  numbers are undisputed, and base both on owner labels set by the
  template. The `owner` parameter already provides that label; a first
  step could show the cost per owner in the usage text or Backstage.

## Prior art

Little has been published on contracts behind self-service ordering in
internal developer platforms; most reports stop at provisioning. Related
work this draft borrows from:

- **Kratix Promises** (Syntasso): a Promise is the API contract between the
  platform and its users, bundling validation, policy and day-2 lifecycle
  in one object, as template plus XR do here.
  <https://github.com/syntasso/kratix>
- **Open Service Broker API** (Cloud Foundry, Kubernetes Service Catalog):
  each service offers **plans** with metadata such as cost, a `free` flag
  and `maintenance_info`; the model for the stages and size tiers here.
  <https://github.com/openservicebrokerapi/servicebroker>
- **Open Data Contract Standard** (Linux Foundation, Bitol): data
  contracts with dedicated SLA and pricing sections; a vocabulary to borrow
  for `spec.contract`.
  <https://bitol-io.github.io/open-data-contract-standard/latest/standard>
- **CNCF Platforms white paper and Platform Engineering Maturity Model**:
  platform as a product, offering tiers, funding models (cost centre,
  product budget, profit centre).
  <https://tag-app-delivery.cncf.io/whitepapers/platform-eng-maturity-model/>
- **Internal SLOs**: Scout24 on SLIs/SLOs for an internal compute platform
  (they found no outside guidance for it),
  <https://medium.com/scout24-engineering/adopting-slis-and-slos-for-internal-cloud-platform-46f613515b13>;
  Google SRE workbook case studies, <https://sre.google/workbook/slo-engineering-case-studies/>.
- **FinOps showback before chargeback**, owner labels as the basis:
  <https://finopsschool.com/blog/chargeback/>
- ITIL service catalogue and service level management, and Team
  Topologies' "X-as-a-Service" interaction mode, as the older framing of
  "orderable, with a stated service level".
