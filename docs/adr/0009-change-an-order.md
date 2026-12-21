# 0009: A change is a transition of the order, delivered as a change-claim pull request

- Status: proposed
- Date: 2026-12-19
- Tracking: #67

## Context

The service covers create, cancel, teardown, dismiss, recover and adopt. Changing what an order built (resize a VM, change a bucket's quota) has no path here. `spec.template`, the placement and `spec.rendered` are immutable. Changes go straight to git: `claims change` and Backstage's request-claim-change start the fleet repo's `dispatch-change-claim.yaml`, which runs `hack/claim-change.py set-size` and opens `change-claim/<name>`; `pr-claim-change.yaml` (`verify-pr`) gates that PR. Consequences:

- A change has no order status, timeline, notification or visibility rule. Whoever has repo access decides who may change what.
- Role profile limits (allowed sizes) are not applied to a change.
- After a change, `spec.rendered` no longer describes what is in git. Teardown, usage texts (`.params`) and auto-merge rules read stale values.

The fleet repo already has the git side of a change, as it had for teardown (ADR 0003):

- `claim-change.py verify-pr`: a `change-claim/*` PR changes one claim file, inside it only the paths `allowed_paths()` lists per kind (today the size fields and `spec.ansible.runID` of `NativeProxmoxVM` and `NativeVsphereVM`), and adds nothing but its one-shot run. A disk never shrinks.
- The one-shot run: `resize-<xr>.yaml`, a ScheduledRun rendered from `hack/claim-change-run.yaml`, reboots the guest and grows its filesystems in a window (`now`, `evening`, `at`; `none` = no run). `expire-run-once.yaml` deletes it after the window. `claim-deletion.py` removes the runs of a claim together with it.
- There is no object half: Flux applies the changed file, Crossplane reconciles the XR in place.

## Decision

### A change is a transition of the original order

As for teardown, a change is recorded on the order, not in an Order of its own. One ID covers the whole life of what was built, and the history shows every PR.

`POST /api/v1/orders/{id}/change` records the request in `spec.change`:

- `attempt`, `requestedBy`, `requestedAt`, `reason`
- `parameters`: only the parameters to change
- `reboot` (VM kinds with a run): `now | evening | at | none`, `rebootAt`
- `autoMerge.rule`, `decision` (as for teardown)

`status.change` holds `attempt`, `fromPhase`, `outcome` (`Changed`, `Withdrawn`, `Failed`) and the change's `delivery`.

### Revisions instead of editing `spec.rendered`

`spec.rendered` stays what was ordered. Each change appends an immutable entry to `spec.revisions[]`: its rendered files (the XR and, for a VM resize, the run), `parameters`, `effectiveParameters`, `requestedBy`, `renderedAt`, and, once merged, `mergeSHA`.

`EffectiveRendered()` returns the newest **merged** revision, else `spec.rendered` (else `status.rendered` for recovered orders). Teardown, usage (`.params`), the owner (ADR 0001) and the rules' parameter checks read it, so they see what is in git. A revision whose PR was closed unmerged stays in the list, marked withdrawn, and is never effective.

### What may change

- **The template declares it.** A ClaimTemplate parameter gets `changeable: true` (claim-machinery-api validates it at load and lists it in the catalog). Parameters without it cannot be changed: 400 with `fields.<param>`.
- Never changeable, whatever the template says: the template, the management cluster, the placement, `source_path`, `order_id`, `environment_config` and the XR's name. That is a new order.
- **Owner changes are not a change.** The owner is a visibility grant (ADR 0001) and gets its own action later.
- The fleet repo stays the second gate: `verify-pr` refuses a diff outside `allowed_paths()` whoever wrote the branch, and keeps its module rules (a disk never shrinks). A kind needs an entry there before its changes can merge; the service does not widen that list.

### Rendering and the diff check

1. The service merges the current effective parameters with the requested ones and renders through claim-machinery-api with **the caller's token**. Role profile limits apply: a value outside the caller's profile is 400, as at intake.
2. It re-applies the intake's edits (order-id label, template annotation, `source_path`).
3. It compares the new XR with the effective revision. A difference outside the paths of the changed parameters refuses the change with **409** (`template changed since the order`): a re-render with a newer template version would otherwise smuggle unrelated changes in. The caller re-orders, or an admin changes the file in git and adopts it (ADR 0004). The service does not pin old template versions in claim-machinery-api.
4. **Drift guard:** if the order's file on the base branch differs from the effective revision (changed in git by hand), the change is refused with 409 and names the file, instead of overwriting it.

### The VM resize run

For VM kinds with a run in `claim-change.py`, the service writes `resize-<xr>.yaml` itself, as part of the revision, from the same template (`hack/claim-change-run.yaml`, ported, kept in sync like `internal/layout`) and the same windows. `reboot: none` writes no run. A teardown removes the run with the order's files when it is still there; `expire-run-once.yaml` may have removed it already.

The service does not dispatch `dispatch-change-claim.yaml`: that would need `actions: write`, and the service would no longer write its own PR (ADR 0003 made the same choice for `delete-claim-xr`).

### Pull request

- Branch `change-claim/<XR name>`, title and label as `claims change` opens them, so `pr-claim-change.yaml` gates it unchanged.
- One commit with the changed files and the `Order-Id:` trailer, so `Open` stays idempotent.
- The body names the order, the orderer, the caller, the reason, the changed parameters (old → new) and the reboot window.

### Phases

```
Ready ──change──▶ ChangePROpen ──merge──▶ Changing ──applied, XR ready──▶ Ready
  ▲                    │
  └─ PR closed unmerged┘  (withdrawn: back to the phase before)
```

- Allowed from `Ready` only. Refused (409) while an order PR, a teardown or another change is in flight, and in final phases.
- **ChangePROpen**: the PR is open. Closed unmerged = withdrawn.
- **Changing**: merged. The service waits until Flux applied the merge and machinery reports the XR ready again, then moves to `Ready`. A run in its window is not waited for; the usage text says when the reboot happens.
- A change that cannot be delivered (foreign open PR on the branch) records condition `Change` (reason `Failed`) and leaves the order where it was.
- Expiry (ADR 0002 `maxLifetime`) and a teardown request during `ChangePROpen` are refused until the change is decided.

### Who may change, auto-merge and approval

- **Who:** whoever may see and cancel the order (ADR 0001): orderer, owner (user or member of the owner group), admins. 404 for anyone else.
- **Auto-merge (ADR 0002):** rules get `change` under `actions`; default stays `[order]`. Conditions as for teardown: the request asks, a rule with `change` matches the caller, template and the **new** rendered parameters, and the caller is the orderer. Else 403.
- **Approval (ADR 0007):** while the order is in `ChangePROpen`, `approve` and `reject` act on the change PR; rules need `actions: [change]`; `?approvable=true` includes those orders. Self-approval as for teardown (not the orderer, an owner who is the caller, or whoever asked for the change, unless `selfApproval: true`). Reject = close, back to the phase before.
- **Notifications and inbox:** events `ChangeAwaitingApproval`, `ChangeApproved`, `ChangeRejected` (severity `info`) and `Changed` (`success`), tagged like the teardown's.

### API, gRPC and clients

- `POST /api/v1/orders/{id}/change` `{"parameters": {...}, "reason", "reboot", "rebootAt", "autoMerge", "resourceVersion"}` → 202 with the order. 400 unknown, unchangeable or profile-refused values; 403 auto-merge not allowed; 404 not visible; 409 phase, drift, template changed, or `resourceVersion` stale.
- gRPC `ChangeOrder`. The catalog marks changeable parameters.
- UI: a **Change** button on the order page with a form of the changeable parameters, filled with the effective values.
- claims: `claims orders change <id> -p size=large --reboot evening`. `claims change` points to it for an XR with an `order-id` label.
- Backstage: change form on the order page; `/approvals` shows change PRs.

## Consequences

- Changes get a status, a timeline, notifications and the same rules as orders and teardowns, and profile limits apply.
- Teardown removes what is in git after a change, including the resize run.
- Template authors decide what is changeable; nothing is until they say so.
- The fleet repo's `allowed_paths()` must learn every kind that should be changeable (e.g. `MinioBucket`) before its changes can merge.
- Changes outside the service (`dispatch-change-claim.yaml` on an ordered XR) trip the drift guard on the next change; they are refused, not overwritten.
- Not covered: owner changes, lifetime extension (#30 decides its own action), changing several orders at once, changes in `Building`.

## Order of work

1. This ADR.
2. claim-machinery-api: `changeable` on parameters. kcl: mark the first parameters (`xr-native-vm` size, `xr-minio-bucket` quota), new module versions.
3. machinery-order-service: CRD, endpoint, controller, rules, notifications, UI.
4. stuttgart-things: `allowed_paths()` for further kinds, rules with `change` in LabUL.
5. claims and sthings-backstage clients.
6. Acceptance in LabUL: resize an ordered VM, approve, teardown afterwards removes the right files.

## Addendum: first implementation (2026-12-19)

Refinements found while implementing step 3, without changing the decision:

- **Three-way merge instead of a plain diff check.** The service renders twice with the caller's token, with the parameters as they are and with the changed ones, and applies only the difference between the two renders to the file in git (`internal/change`). A value the difference touches must be in git what the first render says, else 409. So a template that changed elsewhere since the order does not refuse the change, and does not slip into it either.
- **Identity parameters are left to the login in both renders** and kept from git. claim-machinery-api binds `requested_by` (and an empty `owner`) to the login, so a teammate's render would otherwise carry the teammate. Both renders carry the same login, the difference never touches them, and `rendered.parameters` of the revision keeps the order's `owner` and `requested_by` (visibility, ADR 0001).
- **Each change attempt is its own delivery:** the commit carries `Order-Attempt: change-<n>` next to `Order-Id`, so `Open` does not take an earlier attempt's merged pull request on the same `change-claim/<xr>` branch for this one.
- The drift guard runs twice: at the request (`GET` of the files on the base branch, 409) and at the delivery (`Replace` with the SHA-256 of the file the order last wrote).
- First slice (this PR): CRD (`spec.change`, `spec.revisions`, `status.change`, `status.revision`, phases `ChangePROpen`/`Changing`), `POST /api/v1/orders/{id}/change`, controller phases, timeline in the UI. Still to come: rules with `actions: [change]` (auto-merge, approval), notifications, gRPC `ChangeOrder`, the UI form, the VM resize run, clients.

## Addendum: rules and notifications (2026-12-20)

- `spec.change.autoMerge` (rule name, no `expiresAt`: a change does not move the order's lifetime) and `spec.change.decision` (immutable within an attempt, like the teardown's; only an approval may be followed by a rejection). A new attempt is a new `spec.change`, so it starts without the old decision.
- The auto-merge rule is matched against the parameters of the new revision (`automerge.Params` of the second render), so a rule limited to `size: [small, medium]` does not auto-merge a resize to `large`.
- One more event besides those above: `ChangeWithdrawn` (severity `info`) when the change pull request is closed without a merge or lost; the order is back where the change started and nothing changed. The `Changing` phase is not announced; `Changed` carries the usage text like `Ready`.
- The "waits for approval" inbox message of a change is done once that attempt left `ChangePROpen` or has a decision (#113).
- Found on the way: a cluster whose approval rules are all for teardowns or changes no longer marks a new order's pull request as awaiting approval (the order endpoints answered 403 for it anyway). The order's own approval wait now asks `approval.EnabledFor(mc, order)`.

## Addendum: the VM resize run (2026-12-21)

- `reboot` (`now`, `evening` default as in `dispatch-change-claim.yaml`, `at` with `rebootAt`, `none`) on `POST .../change`; the API fixes the window when the change is asked for (`spec.change.run`: `reboot`, `notBefore`, `expires`, `internal/resizerun.Plan`, the same rules as `claim-change.py window`), so a retried delivery writes the same file.
- **The run template is read from the fleet repo, not ported.** At the delivery the controller reads `hack/claim-change-run.yaml` and `BASEOS_COLLECTION` from `hack/claim-change.py` on the base branch and fills them like `render_run` (golden test against its output in `internal/resizerun/testdata`). `verify-pr` re-renders the run and refuses any other byte, and the baseos pin moves with every ansible release, so a copy in the service would break resize changes at each bump. Only the naming (`resize-<xr>`, at most 40 characters), the window rules and the per-kind table are ported.
- A run is written only when the VM's `cpu`, memory or `disk` change. It is written whether or not an earlier run is still there (`delivery.File.Upsert`). Without a run (`reboot: none`, no template in the repository, an XR name over 40 characters, no management-cluster annotation) the change goes ahead, `status.change.runNote` and the pull request body say why.
- A teardown deletes `resize-<xr>.yaml` with the claim when it is there (also one that `claims change` wrote), as `claim-deletion.py` does with the runs that apply to a claim.
- **A disk never shrinks** (2026-12-21, after the first LabUL runs): for VM kinds the three-way merge keeps `spec.vm.disk` where the new size's disk is not larger than the one in git (the git value counts, not the render of the current size: an earlier downsize may have kept a larger disk), and grows it from git's value otherwise (`change.keepDisk`), as `claim-change.py set-size` does. The pull request body says so (`**Disk:** stays …`).
