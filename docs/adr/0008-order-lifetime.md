# 0008: Orders can have a lifetime, are warned, extended and torn down when it runs out

- Status: proposed
- Date: 2026-12-19

## Context

Since #27 (ADR 0002) an auto-merge rule can set `maxLifetime`: persona test VMs whose runner died are torn down by the service. That covers only orders that asked for auto-merge and match such a rule. The lifetime is fixed per rule, cannot be chosen or extended, and there is no warning.

A person who orders a dev VM "for a week" has no way to say so. The VM stays until someone remembers to tear it down (#30).

## Decision

### Policy per ManagementCluster

```yaml
spec:
  lifetime:
    default: 168h      # orders that ask for no lifetime; unset = they do not expire
    max: 720h          # longest lifetime from the intake, extensions included; unset = no limit
    warnBefore: 24h    # warning lead; unset = 24h, 0s = no warning
    rules:             # first match wins; a field it leaves unset comes from above
      - name: dev-vms
        groups: [group:default/dev]   # users/groups empty = every orderer
        templates: [xr-native-vm-labul]
        parameters: {size: small}     # exactly these rendered values; empty = any
        default: 72h
        max: 336h
```

`parameters` came later (stuttgart-things#6003): one template can build things that should live differently long, such as an LLM key for an app and one for a sandbox. It compares like a capacity pool's `match.parameters` (ADR 0010).

A lifetime rule grants nothing, so unlike auto-merge and approval rules one without users and groups matches every orderer. The CRD refuses a `default` above `max`. The policy lives in git like the cluster's other rules; `GET /api/v1/management-clusters` (and gRPC `ListManagementClusters`) lists it, so clients can show the default and the maximum.

### Intake

- `POST /api/v1/orders` takes `"lifetime": "7d"` (Go durations, plus `d` and `w`); gRPC `CreateOrderRequest.lifetime`, `claims order --lifetime`.
- Without it the policy's default applies. Longer than the max: 400 with `fields.lifetime`. Without a policy any lifetime is taken; without one and no default the order does not expire, as before.
- The intake records `spec.lifetime`: `requested`, `source` (`orderer`/`default`), `rule`, `expiresAt` = intake + lifetime and `limit` = intake + max. The order's pull request names the lifetime.
- `spec.lifetime` is fixed at intake (CEL): only `expiresAt` may move, and only later, up to `limit`; `extensions` record each move. A policy changed later does not move existing orders, as with `maxLifetime` (#27).

### Extend

- `POST /api/v1/orders/{id}/extend` `{"lifetime": "7d"}` or `{"until": "<RFC 3339>"}`, gRPC `ExtendOrder`, a button on the UI's order page, `claims orders extend`.
- The new expiry counts from now. An empty request extends by the lifetime given at intake and stops at `limit`; an explicit one past `limit` is 400. A new expiry not after the current one is 400.
- Whoever may see the order may extend it: the orderer, the owner (user or group) and admins (ADR 0001), the same people who may tear it down.
- Refused (409): an order without a lifetime, a final or torn-down order, and while a human's teardown runs (close its pull request first).
- Each extension is an entry in the history (event `Extended`) and is announced.

### Warning

`warnBefore` before `expiresAt` the controller adds an entry with event `ExpiryWarning` (once per expiry: an extension arms it again). Like every event it goes to the inbox and, through homerun, to Teams, to `notify.Recipient` (the owner, else the orderer). The UI shows "Expires … in 2d". Only orders whose `spec.lifetime` is what runs out are warned; persona orders under `maxLifetime` are not.

### When it runs out

The same path as #27, for `spec.lifetime.expiresAt` and `spec.autoMerge.expiresAt`, whichever is earlier (`Order.ExpiresAt`, kept in `status.expiresAt` for `kubectl get orders -o wide`):

- Before the merge the order is cancelled (`expired: …`).
- After the merge the service asks for the teardown itself (`requestedBy: service:machinery-order-service`, reason `expired: the order's lifetime ran out at …`).
- It never merges that teardown itself, whatever the order's auto-merge rule allows: the delete-claim pull request waits for a human, or for an approver where approval rules cover teardowns (ADR 0007; in LabUL the platform team). Nothing is deleted only because a lifetime ran out (pat, 2026-12-20). Only the `maxLifetime` of an auto-merge rule (below) keeps its auto-merged teardown.
- While that pull request is open, a reminder (event `ExpiryReminder`) is added every 24h, at most three times per teardown.
- Extending the order while its expiry teardown is open closes that pull request with a comment; the order goes back to the phase it was in (event `ExpiryWithdrawn`, not announced: the extension was). A pending expiry teardown that was not opened yet is dropped.
- A teardown that was withdrawn or failed no longer stops a later expiry when it was asked for before the current expiry (an extension came since, or the orderer changed their mind early). One asked for at or after it does: a human closed the expiry teardown on purpose and keeps the order, as in #27.

### maxLifetime stays

`maxLifetime` on an auto-merge rule stays as it is, an additional limit for persona test VMs. No migration on machinery-dev.

## Consequences

- A cluster without `spec.lifetime` behaves as before.
- Teams decide per cluster, template and group how long orders live by default; orderers can ask for less, or more up to the max, and extend.
- A lifetime never deletes anything on its own: every lifetime teardown needs a human's merge or an approval. Only an auto-merge rule's `maxLifetime` (persona test VMs) still tears down without one.
- Out of scope: lifetimes per template in claim-machinery-api (the ClaimTemplate), quotas, and shortening a lifetime (tear the order down instead).
