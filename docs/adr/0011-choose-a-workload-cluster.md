# 0011: The service chooses the workload cluster when there is room

- Status: proposed
- Date: 2026-12-31
- Relates to: #25 (scheduler), stuttgart-things/stuttgart-things#5114 (its scope), ADR 0005 (placement), ADR 0010 (wait for capacity)

## Context

An order has two targets. The **management cluster** builds it: the service chooses it (ADR 0005). The **workload cluster** is where the result runs: a micro-VM on `kata-labul`, a namespace on some cluster. Nobody chooses that one. It is a parameter of the template with one allowed value.

With a second Kata cluster this no longer works. Someone would have to know which one has room. ADR 0010 counts capacity per workload cluster already, but an order waits for the one cluster it was rendered for, even when another has space.

The order fixes its target early: the intake renders with the orderer's token and stores the result in `spec.rendered`, which is immutable. The controller has no token of the orderer, so it cannot simply render again for another cluster.

## Decision

### Target groups

Configured on the ManagementCluster, in git:

```yaml
spec:
  targetGroups:
    - name: micro-vm
      templates: [micro-vm]
      parameter: cluster          # the parameter that names the workload cluster
      targets:
        - value: kata-labul
          priority: 10
        - value: kata-labul2
          priority: 0
          cordoned: false         # true: no new orders, running ones stay
```

The pools of ADR 0010 stay as they are, one per workload cluster, matched by the same parameter. A template without a group behaves as today.

Either every target of a group has a pool or none has. A target without a pool would always look free, so a mixed group is reported as not ready and takes no orders. Without pools the choice is priority, then name, and nothing waits.

Listing a target is a promise that the cluster is prepared for the template (for micro-VMs: `micro-vm-host`). The service does not check it.

### Choose late, render early

The choice is made **when the order gets its place**, not at the intake. A waiting order takes whichever cluster has room first.

1. **Intake:** the service renders the order once per candidate, with the orderer's token, and stores all results in `spec.candidates[]` (target, rendered). They are immutable like `spec.rendered`. A candidate that the orderer's profile refuses drops out. None left: the order is refused with the reasons.
2. **Admission:** the controller picks one candidate and stores it in `status.target`, in the same write that gives the order its place. From then on that candidate is the order's rendered content.
3. **Delivery** and everything after it work as today.

No token is kept, and nothing is built that the orderer could not have ordered directly. An approver sees the order after the choice, so the target is always known when someone approves.

### Which one

Among the targets that are not cordoned and have room:

1. highest `priority`,
2. then the **fullest one that still fits**,
3. then the name.

Filling one cluster before starting the next keeps room for larger orders. It also leaves an added cluster or node empty again sooner (ADR 0010, giving it back).

The order says why: "placed on kata-labul2: kata-labul has 2Gi memory free, needs 8Gi."

### One queue rule for several pools

ADR 0010 says first come, first served, per pool. With several candidates this becomes:

> An order gets a place in a pool only if no earlier waiting order would also accept that pool.

With one pool this is the rule of today. An order for one fixed cluster does not hold up orders that can go elsewhere.

- Refused as "can never fit" only if it fits into none of its pools.
- `whenFull: reject` applies only if every candidate pool says so.
- It waits for the longest `maxWait` among its pools.

### A named target

Whoever sends the parameter gets that cluster and waits for it alone. The profile in claim-machinery-api still says which values a role may send. Clients must leave the parameter out when nobody chose it, and not send the template's default.

### Once placed, never moved

A placed order keeps its target. A change (ADR 0009) cannot alter it. Moving is a separate topic (stuttgart-things/stuttgart-things#4872).

The file name stays `<name>-<kind>.yaml` per management cluster, so a name is unique across all targets of a group. Two teams cannot both have `dev-shop` on different clusters. That is a limit, but it keeps a name unambiguous.

If the status is lost, the target is read from the file in git (ADR 0004). An order that was still waiting ends `Failed`, as today.

## Namespaces come second

They use the same mechanism, but need three things first:

1. **An existing namespace must not be taken over.** Today the `k8s/namespace` Composition owns the Namespace with every management policy. If one with that name exists that no order created, it is taken over, and **the teardown deletes it with everything in it**. The only guards are the reserved names in `xr-namespace`, the `dev-` prefix for non-admins, and the reviewer. On a management cluster that is tolerable, on clusters with other teams' workloads it is not. The Composition has to refuse a namespace it did not create and say so in the order. A second *order* of the same name is refused already, because its file exists.
2. **Who may use which cluster.** Candidates are limited by the rules in `spec.targetClusters` (#106), which today only check clusters an orderer names.
3. **A size.** A pool needs a demand per order. That comes with quotas by size (stuttgart-things/kcl#480). Until then namespaces are placed by priority.

## Order of work

1. Second Kata cluster, prepared with `micro-vm-host`, with its own pool. Orders can name it: this tests the cluster without any new code.
2. Target groups, candidates, late choice and the queue rule, for micro-VMs.
3. Show target and reason in the UI, Backstage and claims.
4. Namespaces, once the three points above are done.

Capacity in the choice of the *management* cluster waits until a lab has a second productive one. It can then use the same rule.

## Consequences

- An order with candidates is larger, by one render per target. A group holds at most 8 targets.
- The intake calls claim-machinery-api once per target.
- Everything that reads `spec.rendered` has to go through one function that knows the choice, as `EffectiveRendered` does for changes.
- The service does not know whether a workload cluster is healthy. Until it does, a broken one is taken out by `cordoned: true`.
- #25 shrinks: no `InfraTarget` and no `PlacementPolicy` for this. Both stay open for the choice of a Proxmox node or storage.

## Alternatives

- **Choose at the intake.** Much less code. But a waiting order would stay with its cluster while another one gets free, which is the case this is for.
- **Render again at admission with the service's own token.** No candidates to store, but the orderer's profile and identity would no longer apply.
- **One pool over both clusters.** 26Gi and 26Gi are not 52Gi: an order has to fit on one of them.

## To decide

1. Fill one cluster first (proposed), or spread evenly? Spreading means fewer micro-VMs are lost when a cluster fails.
2. May every orderer name a target, or only the platform team? Proposed: only the platform team, others leave it to the service.
3. Is a name that is unique across all targets acceptable for namespaces?

## Not covered

- **Backup of ordered namespaces** with Kasten: stuttgart-things/stuttgart-things#5891. A restore into a new namespace would later be the way to move one from cluster to cluster.
- **Virtual clusters:** stuttgart-things/crossplane-configurations#620. A vcluster would be one more orderable product that can be placed by the same rule.
- Moving running orders, targets across labs, measured capacity.
