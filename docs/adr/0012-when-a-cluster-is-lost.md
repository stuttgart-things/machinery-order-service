# 0012: Every product says what happens when a cluster is lost

- Status: proposed
- Date: 2026-12-31
- Relates to: ADR 0004 (recover orders), ADR 0006 (product contract), ADR 0011 (workload clusters), stuttgart-things/stuttgart-things#4872 (move orders between management clusters)

## Context

In a lab, losing a whole cluster is realistic. Two kinds can be lost, alone or together:

- the **workload cluster**, where the result runs,
- the **management cluster**, which built the result and looks after it. What it built usually keeps running.

There is no single answer. A micro-VM is thrown away anyway, a database is not. So each product decides.

The table was read from the Compositions and this service, not tried on a cluster. The Harvester VM has not been looked at.

## What happens today

| Product | Workload cluster lost | Management cluster lost and rebuilt from git |
|---|---|---|
| Micro-VM | gone; nothing was meant to be kept | keeps running, is taken over by name |
| Namespace | gone with its content, no backup | today it is on the management cluster itself, so it is gone too |
| Postgres database | gone; the shared Postgres on `apps-dev` has a daily backup in S3, kept 7 days | keeps running, is taken over by name; the password may change |
| Proxmox VM | not affected, it runs on Proxmox | **keeps running, but a second one is built.** The link to the real VM (its ID) exists only on the lost cluster, and Proxmox allows two VMs of the same name |
| MinIO bucket | not affected, it is in the MinIO on `platform-sthings` | data stays; the order hangs on "bucket already exists", because only buckets with object lock are claimed again |
| LLM key | not affected, it is in LiteLLM | a new key is created and written to Vault; the old one keeps working and belongs to nobody |

The orders themselves: in LabUL this service runs on another cluster (`infra-sthings`), so they stay. In the Harvester lab it runs on the management cluster, so they are lost with it and have to be recovered from git (ADR 0004).

While a rebuilt management cluster is still empty, Ready orders turn to `Deleted`, because their XR is not there. They return once it is applied. In between they do not count in their capacity pool, so a new order could take a place that is still in use.

## Decision

### Each product states it

`spec.contract` (ADR 0006) gets one field per case, shown before ordering:

```yaml
spec:
  contract:
    onLoss:
      workloadCluster: reorder     # reorder | restore | unaffected
      managementCluster: adopt     # adopt | recreate
```

- `reorder`: it is gone, the owner orders again.
- `restore`: it comes back from a backup, on the same or another cluster.
- `unaffected`: it does not run on a workload cluster.
- `adopt`: a rebuilt management cluster takes over what is there.
- `recreate`: it is built anew and the old one is removed.

### Proposal per product

| Product | Workload cluster | Management cluster | Missing for that |
|---|---|---|---|
| Micro-VM | reorder | adopt | ending orders without the cluster (ADR 0011) |
| Namespace | restore if ordered with backup, else reorder | adopt | backup (stuttgart-things/stuttgart-things#5891), stored outside the cluster |
| Postgres database | restore | adopt | a tested restore of the shared Postgres; one backup covers all its databases |
| Proxmox VM | unaffected | adopt | the VM ID outside the cluster |
| MinIO bucket | unaffected | adopt | the claim on an existing bucket of the same order |
| LLM key | unaffected | recreate | removing the old key |

### Rebuilding a management cluster

Until every product can be adopted:

1. **Do not let Flux apply the orders on a rebuilt management cluster.** First bring back the links to the real objects, then apply. Otherwise every Proxmox VM is built a second time.
2. Those links have to be saved outside the cluster. The `cluster-backup` Configuration does this. No lab has it configured in git today, and its restore has never been run to the end.
3. New orders wait or are refused while the management cluster is not healthy, as today.
4. In LabUL an order can be placed on another management cluster only by moving it (#4872). It is not done automatically: if the old cluster comes back, two would manage the same VM.

### Both lost

First the management cluster, then the workload clusters: it is what rebuilds them.

## Order of work

1. `cluster-backup` for `machinery-labul`, and one rehearsed restore on `machinery-dev` with a throwaway VM. This closes the worst gap and needs no change to a product.
2. The contract fields, as a statement only.
3. Product by product, the missing pieces above: bucket and VM first, namespaces together with their backup.

## To decide

1. Is the proposal per product right, in particular that a lost micro-VM is simply ordered again?
2. For Proxmox VMs: is a saved ID enough, or should the VM ID follow from the order, so that no backup is needed?
3. How old may a restored database or namespace be? Today it would be up to a day.

## Not covered

Losing Proxmox, the MinIO, Vault or LiteLLM itself. They are neither workload nor management clusters, but buckets, backups and keys depend on them.
