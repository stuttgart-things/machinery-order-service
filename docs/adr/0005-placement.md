# 0005: The service places orders that name no management cluster

- Status: accepted
- Date: 2026-12-05

## Context

Every caller picked the management cluster of an order
(`managementCluster` in `POST /api/v1/orders`, gRPC `CreateOrder`). When
several clusters accept the same kind (`allowedKinds`), say a production
and a staging cluster, a regular user had to choose between them (#66). A
regular user should not need to know the platform's cluster layout, and
should not be able to place orders on a cluster meant for a few roles only.

At the same time machine users order on purpose on a staging cluster, and
admins pick any cluster. Both must keep working, and a release of this
service without new fleet configuration must change nothing for existing
callers.

## Decision

### Who may order on a cluster: `orderRoles`

`ManagementCluster.spec.orderRoles` lists roles (the caller's token roles,
as a template's `orderRoles` in claim-machinery-api). A cluster is **open**
to a caller when

- the caller is an admin (`AUTH_ADMIN_ROLES`; also: auth is off), or
- the cluster has no `orderRoles` (**the default: open to every caller**,
  as before), or
- the caller has one of them.

### Candidates

A cluster is a placement candidate for a caller and a template when it

- is not `cordoned`;
- is ready: not refused by its health check (a recent `Ready=False`), the
  same rule the intake applies to a named cluster (409);
- takes the template's kind: the declared `spec.xr` is in its
  `allowedKinds` (if it has any) and among its capabilities (unknown or
  stale capabilities let it through), as the template catalog judges it;
- takes the `management_cluster` value the service sends for it, where the
  caller's profile limits that parameter (catalog logic);
- is open to the caller (above).

### The choice

An order that names no management cluster is placed by the service, for
admins and everyone else alike: among the candidates the highest
`spec.placementPriority` (default 0) wins, then the name, ascending. The
choice is deterministic and needs no state. No candidate: 409 (gRPC
`FailedPrecondition`) with a reason that names the kind, e.g. `no
management cluster accepts NativeVsphereVM for your roles`, listing
candidates that are only not ready (`(not ready: cluster-a)`). No Order is
created.

### A named cluster

- Admins: as before, any cluster.
- Everyone else: allowed when the cluster is **open** to the caller (the
  same rule as above); else 403. It need not be the cluster the service
  would choose: a machine user that orders on a staging cluster by name
  keeps doing so, as long as it holds one of that cluster's `orderRoles`.

Cordoned, not ready, unknown cluster and kind checks stay as they were.

### What the order records

The Order CR keeps `spec.placement.managementCluster` required: placement
happens at the API intake, and the CR is created with the chosen cluster.
`spec.placement.placedBy: service` (immutable, like the rest of the
placement) marks an order the service placed; the first timeline entry
(`Ordered`) says `accepted: placed by the service on <cluster>`.

### What clients see

Clients get the answer for the calling identity, so a form can hide its
cluster picker:

- the template catalog (`GET /api/v1/templates[/{name}]`, gRPC
  `ListTemplates`/`GetTemplate`) lists in `managementClusters` only the
  clusters open to the caller, each with `placementPriority`, and adds
  `placement: {"managementCluster", "reason"}`: where an order of this
  template would go now. Without a candidate `managementCluster` is left
  out and `reason` says why;
- `GET /api/v1/management-clusters` (gRPC `ListManagementClusters`) shows
  `orderRoles`, `placementPriority` and `open` (the caller may order there).

## Consequences

- Without `orderRoles` on any cluster nothing changes for callers that name
  a cluster; callers that name none get the highest-priority open cluster
  instead of a 400.
- Restricting a cluster is one field on the ManagementCluster; who may order
  which template stays the template's `orderRoles` in claim-machinery-api.
- The placement is static: priority and name, no load or capacity. A
  cluster with free capacity is not preferred over a full one.

## Relation to the scheduler

This is the static first step of placement. The capacity-aware scheduler
(#25: InfraTarget, PlacementPolicy, capacity) will extend or supersede it:
it can use the same candidate filters (cordoned, Ready, allowedKinds,
capabilities, open to the caller) and replace the priority/name choice by a
score. A changed rule is then a new ADR that supersedes this one.
