# Architecture Decision Records

Each ADR captures one decision: context, options, decision, consequences. Status values:
**Proposed** (open for review) → **Accepted** / **Rejected** → **Superseded by ADR-xxxx**.

To review: comment on the pull request, or edit the "Review notes" section of the ADR.

| # | Title | Status | Needs decision before |
|---|---|---|---|
| [0001](0001-hybrid-go-python-architecture.md) | Hybrid Go core + Python/Go workers | Proposed | M1 |
| [0002](0002-worker-runtime-and-isolation.md) | Worker runtime and process isolation | Proposed | M2 |
| [0003](0003-ipc-protocol.md) | IPC between core and Python workers | Proposed | M2 |
| [0004](0004-concurrency-leases-backpressure.md) | Bounded concurrency, resource leases, backpressure | Proposed | M3 |
| [0005](0005-technology-stack.md) | Technology stack | Proposed | M1 |
| [0006](0006-python-packaging.md) | Packaging and distribution | Proposed | M1 |
| [0007](0007-hardware-safety-policy.md) | Hardware safety policy | Proposed | M3 |
| [0008](0008-iphone-mdm-integration.md) | iPhone Bluetooth control via Apple MDM (NanoMDM) | Proposed (implemented) | — |

Template for new ADRs: copy any file and keep the headings.
