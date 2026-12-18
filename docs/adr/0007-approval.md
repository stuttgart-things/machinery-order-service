# 0007: Approve or reject an order through the API

- Status: proposed
- Date: 2026-12-13

## Context

An order waits in `PROpen` until a human merges its pull request in GitHub ("MERGE = BAU", ADR 0002). Approvers need GitHub write access to the fleet repo, and every client (Backstage, claims) has to send people to GitHub to decide. The milestone stuttgart-things/stuttgart-things#5362 moves the decision into the service: Backstage and claims only show orders and pass the approver's token; the service decides who may approve, records it, and merges or closes the pull request.

Auto-merge (ADR 0002) already merges pull requests for orders that asked for it and match a rule. It stays as it is. Approval through the API is for orders that a person has to look at.

## Decision

### Endpoints

- `POST /api/v1/orders/{id}/approve` `{"comment", "resourceVersion"}` → 202. The service merges the pull request once its checks pass.
- `POST /api/v1/orders/{id}/reject` `{"reason", "resourceVersion"}` → 202. `reason` is required. The service closes the pull request with a comment, deletes its branch (as Cancel does), and the order ends `Cancelled`.
- `GET /api/v1/orders?approvable=true` lists the orders in `PROpen` that the caller may approve now.
- gRPC: `ApproveOrder`, `RejectOrder`, `OrderFilter.approvable`. The UI order page shows Approve and Reject only to callers who may use them.

Both endpoints only work in `PROpen` (409 otherwise), and only once: a second approval is 409, and so is anything after a rejection. An approved order whose pull request is still open may still be rejected. `resourceVersion` works as for cancel and teardown.

### Who may approve

Rules on the ManagementCluster, like `spec.autoMerge.rules`. They live in git and no API changes them:

```yaml
spec:
  approval:
    method: squash            # optional; default spec.autoMerge.method, else merge
    rules:
      - name: platform
        groups: [group:default/platform]   # the approver's groups, from the token's roles
        users: []                          # user:default/<name>
        templates: []                      # empty = all
```

- Without `spec.approval.rules`, approve and reject answer **403** ("approval through the API is not enabled for this cluster"). Nothing else changes: a human merges or closes the pull request in GitHub.
- An approver must match a rule (users or groups, and the template), **and** must be allowed to see the order (ADR 0001); an order the caller cannot see answers 404, as everywhere else. Admins are not exempt from the rules: being able to see every order is not the same as being an approver.
- **No self-approval (403):** the orderer may not approve their own order, even when a rule names them. The same applies to the owner when the owner is the caller's own user ref (an order placed *for* them). A group owner does not block its members.
- **Unless the rule allows it:** a rule with `selfApproval: true` lets its approvers approve their own orders and teardowns too (stuttgart-things#4957 test round: a platform engineer's own test order otherwise waits for a colleague, or is merged in GitHub, which leaves no decision in the service). It is per rule and off by default; the pull request comment and the history name it a self-approval, and if the flag is removed before the merge, the controller stops (`RuleGone`) and a human merges.
- **Reject by the orderer is allowed** without a rule (on a cluster with approval enabled). It withdraws the order with a reason, so it is a cancel that the timeline shows as a rejection.
- Identity comes from the token (`user:default/<name>`). With auth off the body's `by` is taken, as `requestedBy` is for other endpoints.

### How it works

The API records the decision in `spec.decision` (`decision: Approved|Rejected`, `by`, `at`, `rule`, `comment`, `commitSHA`), as it does for `spec.cancel` and `spec.teardown`. The CRD keeps it immutable, except that an approval may be followed by a rejection. The controller acts on it. It is the only writer to git, and it is leader-elected, so two replicas never merge or close twice.

- **Approved:** once per approval the controller comments on the pull request ("Approved by … (rule …)" and the comment), adds a note to the history (phase `PROpen`, `event: Approved`, `approved by <who> (rule <r>): <comment>`), and then follows **the same code path as auto-merge** (`mergeWhenGreen`): it waits for the checks on the head commit, merges pinned to the head SHA, and uses the cluster's method. Condition `Approval` shows `Waiting`, `ChecksFailed`, `NotMergeable`, `RuleGone`, `HeadMoved` or `Merged`, and `status.message` reads `pull request <url>; approval: …`. After the merge the order goes on as usual (Merged, Applied, …, Ready).
  - The approval names the commit the approver saw (`spec.decision.commitSHA` = `status.delivery.commitSHA`). If the pull request's head is a different commit, the service does not merge (`HeadMoved`), and a human decides. Pinning the merge to the head SHA alone would merge a commit pushed after the approval once its checks pass.
  - The rule is checked again while the pull request is open. A rule that was removed or no longer covers the template stops the merge (`RuleGone`), as with auto-merge. Identity is not checked again.
- **Rejected:** the controller comments on the pull request ("Rejected by …: <reason>"), closes it, deletes the branch, and sets the order `Cancelled` with `event: Rejected` and `rejected by <who>: <reason>; pull request closed` in the history.
- A human can still merge or close the pull request in GitHub at any time; the order follows it as before.

### Notifications

The existing timeline-based notifications (homerun2 pitch, #72, and inbox, #73) carry the approval. No new pitch client is needed. `PhaseTransition.event` marks the entries:

- `AwaitingApproval`: the `PROpen` entry of an order on a cluster with approval rules, unless it asked for auto-merge. Severity `warning`, link to the order in the UI.
- `Approved`: the note above, severity `success`.
- `Rejected`: the `Cancelled` entry, severity `error`, with the reason. `Cancelled` sends nothing otherwise.

Tags are `order,<phase>,<cluster>,<kind>,approval,<event>`. The recipient is the owner, else the orderer, as for every message. Routing "awaiting approval" to the approvers is up to the catchers (Backstage bell, Teams), using the `approval` tag and the cluster. The service does not resolve the rules' groups into people.

### Branch protection: the GitHub App merges

The service merges with its GitHub App, as auto-merge does. The approver's identity is in the history, the PR comment and the merge's condition, not in a GitHub review.

- Chosen on purpose: approvers need no GitHub account or repo access, and one mechanism covers auto-merge and approval.
- Alternative (not chosen): the App submits an approving review on behalf of the approver before merging, so that a branch protection rule like "require 1 approval" passes. That would make the App's review count as a human's, which defeats the rule, and it would need `pull_requests: write` reviews from an App that also authored the PR (GitHub does not let an author approve its own PR). If the fleet repo ever requires reviews, the App must be allowed to bypass them, or this ADR is revisited.
- The App needs what it has for auto-merge (`contents: write`, `pull_requests: write`, `checks: read`, `statuses: read`). Comments go through the issues API, which `pull_requests: write` covers for pull requests.

## Consequences

- Approvers decide in Backstage or with claims, with their own token. The service enforces the rules for every client.
- No cluster has approval by default. Turning it on is a change to the ManagementCluster in the fleet repo. Clusters without it behave exactly as before.
- Approvers approve only orders they can see (decided 2026-12-13): through an owner group they belong to (ADR 0001), or as admins who are also named in a rule. A rule does not widen visibility; "approvers see what they may approve" was considered and rejected. A platform engineer who should approve a team's orders needs a group that sees them, which keeps ADR 0001 the one place that decides visibility.
- The orderer cannot approve their own order through the API, but someone with GitHub write access still can merge it in GitHub. Branch protection in the fleet repo is what governs that path.
- Out of scope: more than one approval per order, time windows, delegation. Approving teardowns was out of scope at first; it was added on 2026-12-15 (below).

## Addendum: approving teardowns (#101, 2026-12-15)

The ordering path without GitHub (stuttgart-things/stuttgart-things#5113) covered only half of the lifecycle: a teardown's `delete-claim/…` pull request still needed a merge in GitHub unless an auto-merge rule with `actions: [teardown]` matched (seen in the #5362 acceptance, stuttgart-things/stuttgart-things#5664).

- **Same endpoints, by phase.** While the order is in `TeardownPROpen`, `approve` and `reject` (REST and gRPC) act on the teardown pull request. No new endpoint: `?approvable=true` also returns the `TeardownPROpen` orders the caller may approve, and clients (Backstage `/approvals`, `claims orders pending`) tell them apart by phase.
- **Rules get `actions`**, as auto-merge rules have: `spec.approval.rules[].actions: [order, teardown]`, empty = `[order]`, so existing rules keep their meaning. A cluster whose rules all lack `teardown` answers 403 for teardown decisions.
- **Record:** `spec.teardown.decision` (same fields as `spec.decision`; `commitSHA` is the teardown's commit). Immutable within an attempt, except that an approval may be followed by a rejection; a new teardown attempt starts without one.
- **Approved:** comment, history note (`event: TeardownApproved`), then `mergeWhenGreen` as for orders, with condition `TeardownApproval` (`Waiting`, `ChecksFailed`, `NotMergeable`, `RuleGone`, `HeadMoved`, `Merged`). The rule must still allow `teardown` and cover the template.
- **Rejected:** comment, close the pull request, delete the branch; the teardown's outcome is `Withdrawn` and the order goes back to the phase it was in when the teardown started (usually `Ready`), with `event: TeardownRejected` and the reason. The XR is untouched.
- **Self-approval:** neither the orderer, nor an owner who is the caller, nor whoever asked for the teardown may approve it (403). Whoever asked for it may reject (withdraw) it without a rule. One rule for orders and teardowns is easier to explain than a looser one for teardowns; throwaway VMs are covered by auto-merge with `actions: [teardown]`.
- **Notifications:** `TeardownAwaitingApproval` (the `TeardownPROpen` entry on a cluster with a teardown rule, unless the teardown asked for auto-merge), `TeardownApproved`, `TeardownRejected` (severity `info`: a decision, nothing failed, the resource stays); tagged `approval` like the order's events.
- Still out of scope: approving `cancel` (no merge involved) and `dismiss`.
