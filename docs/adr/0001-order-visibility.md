# 0001: Callers see their own and their teams' orders, admins all

- Status: accepted
- Date: 2026-11-18

## Context

`GET /api/v1/orders` returned every order to every logged-in user; `?mine=true` narrowed it to the caller's. A developer login therefore saw other users' orders: names, parameters, requester, PR links (#12, found by the AI persona pilot, which saw three foreign orders before placing one).

Orders already carry who placed them (`spec.requestedBy`) and for whom (`owner` parameter: a user or a Backstage group). Group membership comes from the ZITADEL project roles, mapped the same way Backstage maps them (`internal/auth`). Cancelling already followed that rule: the orderer, the owner group or an admin.

## Decision

- With auth on, a caller sees an order when it placed it, when the order's `owner` is the caller or one of its groups, or when it is an admin (`AUTH_ADMIN_ROLES`). Without auth, everything is visible (local and test setups).
- This applies to list, watch, get, cancel and the UI's detail page alike. An order the caller may not see answers 404, not 403, so its existence does not leak.
- `?mine=true` stays and narrows further to the caller's own orders; the UI's "My orders" uses it.
- The management clusters are not secret: `GET /api/v1/management-clusters` lists name, lab, cordoned and where the orders land in git to every logged-in user, without how the service reaches machinery.

## Consequences

- A team sees its team's orders, which matches Backstage ownership (the catalog shows an order under Owned for that user or group).
- An order without `owner` is visible only to its orderer and admins.
- Clients that relied on seeing all orders (none known) need an admin role.

## Addendum: a team's orders (2026-12-30)

`?team=true` (gRPC `filter.team`) keeps the orders whose `owner` is one of the caller's groups, whoever placed them. `?mine=true` leaves those of colleagues out, and without a filter an admin gets everyone's. It narrows what the caller sees and never widens it. An order without a group as its owner is in no team's list, also when its orderer is in a group.

## Addendum: owner from the XR (#50, 2026-11-30)

An order taken over from a hand-written file (adopt, recover) can lack an `owner` parameter: `spec.rendered` is immutable, so an owner written into the file later never reached the order, and only its orderer and admins saw it.

- The live sync copies the XR's `stuttgart-things.com/owner` and `stuttgart-things.com/adopted-by` annotations, as machinery reports them, into `status.owner` and `status.adoptedBy`. Git stays the source (through Flux); the service does not read git for it.
- Only from an XR whose `stuttgart-things.com/order-id` label names this order. A foreign or missing label is ignored: an owner grants visibility, and a missing proof must not grant it (fail closed).
- The `owner` parameter in `spec.rendered` always wins; `status.owner` only fills the gap. Visibility (list, watch, get, cancel, teardown, dismiss, UI, gRPC) reads the parameter first, then `status.owner`.
- Removing the annotation empties `status.owner`: the group loses the view again, and a watching group gets the order as `DELETED`.
- `status.owner` always follows the XR. A note in the timeline only comes when the change changes who sees the order: none with an `owner` parameter (it wins), none when the old and the new value are each empty or the orderer (who sees the order anyway), e.g. orderer → empty.
- `status.owner` follows the XR only while the order follows the live XR (from the Flux apply through `Building`/`Ready`, and `Deleted` while machinery still sees it), at the live poll (`READY_POLL_INTERVAL` from 10 minutes after `Ready`). Before that, during and after a teardown and in final phases it keeps its last value.
- The XR template stamps an owner on every XR (the `owner` parameter, else the orderer), so an order without `owner` parameter gets `status.owner` = its orderer, without a note.
- An owner annotation in git is a grant of access (visibility). A change to it is reviewed in the pull request like any other change of permissions.
