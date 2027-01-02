# Architecture Decision Records

One decision per file, numbered. A changed decision is a new ADR; the old one gets `Status: superseded by NNNN`.

| ADR | Title | Status |
|---|---|---|
| [0001](0001-order-visibility.md) | Callers see their own and their teams' orders, admins all | accepted |
| [0002](0002-auto-merge.md) | Auto-merge only when the order asks for it and a rule allows it | accepted |
| [0003](0003-teardown.md) | Teardown is a transition of the order, delivered as a delete-claim pull request | accepted |
| [0004](0004-recover-adopt.md) | Recover lost Orders from git and adopt hand-written XRs, on request | accepted |
| [0005](0005-placement.md) | The service places orders that name no management cluster | accepted |
| [0006](0006-product-contract.md) | Every orderable product states its contract | proposed |
| [0007](0007-approval.md) | Approve or reject an order through the API | proposed |
| [0008](0008-order-lifetime.md) | Orders can have a lifetime, are warned, extended and torn down when it runs out | proposed |
| [0009](0009-change-an-order.md) | A change is a transition of the order, delivered as a change-claim pull request | proposed |
| [0010](0010-wait-for-capacity.md) | An order that does not fit waits for capacity, and may trigger more of it | accepted |
| [0011](0011-choose-a-workload-cluster.md) | The service chooses the workload cluster when there is room | proposed |
| [0012](0012-when-a-cluster-is-lost.md) | Every product says what happens when a cluster is lost | proposed |
