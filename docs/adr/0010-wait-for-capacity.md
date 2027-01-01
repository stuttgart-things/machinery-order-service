# 0010: An order that does not fit waits for capacity, and may trigger more of it

- Status: accepted
- Date: 2026-12-30
- Relates to: #25 (scheduler), ADR 0005 (placement), ADR 0008 (lifetime)

## Context

The service knows no capacity. An order for something that no longer fits is accepted, merged and built, and then hangs: a micro-VM stays a `Pending` pod, a VM fails on Proxmox. The order says `Building`, and the reason sits on another cluster.

The first real case is the micro-VM (stuttgart-things/crossplane-configurations#616). `kata-labul` is one node. By its requests it takes about three micro-VMs of size M, the fourth waits in Kubernetes.

#25 plans to end such an order as `Failed` ("no silent waiting"). That is right about *silent*. But often the order could be met later:

- Most of these orders have a lifetime, so space comes back.
- Some capacity can be added: another node takes minutes to build.

The orderer would rather wait, as long as they can see what for.

## Decision

### Four answers

| Situation | Answer |
|---|---|
| It fits | build, as today |
| It fits once other orders are gone | accept, wait |
| It fits after an expansion | accept, wait, the expansion is a linked order |
| It can never fit (larger than any single node) | refuse at intake: 409 with the reason, no Order |

A template without a pool behaves as today.

### Capacity pools

A pool is configured on the ManagementCluster, in git, like the other rules. No API changes it.

```yaml
spec:
  capacity:
    pools:
      - name: kata-labul
        match:
          templates: [micro-vm]
          parameters: {cluster: kata-labul}
        total: {memory: 26Gi, disk: 140Gi}   # for orders; system pods and reserve already taken off
        demand:
          parameter: size
          values:
            S: {memory: 4Gi, disk: 20Gi}
            M: {memory: 8Gi, disk: 40Gi}
        whenFull: wait       # wait | reject
        maxWait: 24h
```

The numbers are an example. The service adds up the demand of its own orders and compares it with `total`. It measures nothing:

- An order counts from the moment it leaves the queue until it is `Deleted`, `Cancelled` or `Dismissed`. A `Failed` order counts as long as something of it is left.
- Recovered and adopted orders (ADR 0004) count too.
- Whatever else uses the capacity has to be taken off `total` by hand.
- A size without a `demand` entry is a configuration error: the pool is reported as not ready, and its orders are refused with that reason, not let through.

The count can be wrong. Products should therefore also reserve what they need where they run, as micro-vm does since v0.3.1. A wrong count then makes one order wait in Kubernetes instead of harming its neighbours.

### A phase of its own: `WaitingForCapacity`

```
Placed ──fits──▶ PROpen ──▶ …
   │                ▲
   └─ full ─▶ WaitingForCapacity ─┘
                    └─ maxWait over, or cancelled ─▶ Cancelled
```

- It comes **before the pull request**. Nothing is in git while an order waits, and cancelling it leaves nothing behind.
- **First come, first served, per pool.** A smaller order does not pass a larger one, or large orders would never get their turn. The price: an S may wait behind an M although it would fit.
- One decision at a time per pool, so two orders never take the same space.
- `status.capacity` holds pool, demand, reason, position and since when. API, gRPC, UI and Backstage show them: "Waiting for capacity on kata-labul: needs 8Gi memory, 2Gi free. Position 2."
- **No promised time.** An expired order is only torn down once someone approves it (ADR 0008), so any time shown would be a guess.
- Events `WaitingForCapacity` and `CapacityAvailable` go to the timeline, the inbox and notifications.
- After `maxWait` the order ends `Cancelled` with the reason.

An approver sees the order only when it leaves the queue. Nobody approves an order that cannot be built yet.

A change (ADR 0009) that raises the demand is refused with 409 if it does not fit. It does not queue.

### Waiting does not use up the lifetime

Today the lifetime counts from the intake (ADR 0008). An order of 48h that waited a day would have a day left. For orders in a pool:

- when the order leaves the queue, `expiresAt` = now + lifetime and `limit` = now + max, so a build that hangs still expires;
- when it is `Ready` for the first time, both are set once more, the same way.

The CRD fixes `limit` at intake today. The rule has to allow exactly these moves. An auto-merge rule's `maxLifetime` stays as it is and counts from the intake.

### An expansion is an order of its own

```yaml
        expand:
          template: kata-node            # does not exist yet
          parameters: {cluster: kata-labul}
          adds: {memory: 26Gi, disk: 140Gi}   # one node
          max: 2                         # at most two on top of `total`
          approval: required             # required | auto
```

- If the first order in the queue does not fit, the service creates **one** expansion order for the pool, requested by `service:machinery-order-service`. No second one while the first is running.
- It has its own pull request, approval, timeline and teardown. The waiting order names it: "needs ord-…".
- `adds` counts once the expansion is `Ready`.
- **Two nodes are not one big node.** 2Gi free on each of two nodes are 4Gi in the sum, but no S fits. So with `n` nodes (the first one and every Ready expansion) an order is admitted only if `free >= n x demand`, for each resource. If every node had less than the demand free, the sum would be below that, so some node has room. With one node this is the rule of step 1. The price on two nodes of 26Gi: five M instead of six; S stays at twelve. It holds as long as the sizes need memory and disk in the same ratio, as S and M do. With another ratio, one node could lack the memory and the other the disk.
- "Can never fit" compares the demand with the largest single node, not with the sum.
- **`approval: required` is the default and the first step.** The approval names the orders that wait for it. Rejected or failed: the orders keep waiting for space until `maxWait`, and the pool asks again only after a person retries.
- `max` is the hard limit. The physical host has to have room for it: that is checked by whoever sets it, later by the capacity data of #25.
- **Add nodes, do not enlarge them.** Enlarging a VM needs a restart, and running micro-VMs lose their files.

### Giving it back

An expansion that nobody needs is torn down, or the pool only ever grows. The service proposes it (a teardown that waits for approval) when the pool would have been large enough without it for a set time. The node has to be empty: the service does not know which order runs on which node, so the template of the node has to report it.

Kubernetes spreads pods over the nodes, so a node rarely gets empty by itself. It has to stop taking new micro-VMs first (cordon), and the pool has to stop counting it at that moment, not at its teardown.

## Order of work

1. **Waiting:** pools, phase, queue, lifetime, UI, Backstage and claims. Useful alone, for every template. Pilot: micro-VMs on `kata-labul`.
2. **Expansion with approval.** Needs an orderable Kata node first.
3. **Giving back**, then `approval: auto` up to `max`, once step 2 has proven itself.

## Consequences

- #25 changes: no fitting target ends in `Failed` only if no pool says `wait`. Its InfraTargets may later deliver `total` as a measured value; queue and phase stay.
- Every client that lists phases has to learn a new one (Backstage, claims, notifications).
- `total` is kept by hand until then. Resizing a node means changing it.
- A forgotten order blocks space until its teardown is approved. With a queue this hurts others, and the reminder of ADR 0008 should say so.

## Decided on 2026-12-30

1. An expansion starts with approval. Without one, up to `max`, only after step 2 has proven itself.
2. Strict order: an S does not pass a waiting M.
3. No priorities and no limit per person at the start.
4. `maxWait` is 24h by default.

## Not covered

Moving running orders, overcommit, capacity across labs, choosing between several targets (#25).
