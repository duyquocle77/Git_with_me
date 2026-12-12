# ADR-0004: Bounded concurrency, resource leases and backpressure

- Status: **Proposed**
- Date: 2026-12-02

## Context

20–100 task types, up to ~20 concurrent jobs. Unbounded goroutines or processes per task would
exhaust CPU/RAM; devices are exclusive; workers may produce data faster than the UI can render.
The number of goroutines must not be confused with the number of jobs allowed to execute.

## Decision

### 1. Bounded pools per workload class

| Pool | Limit | Rationale |
|---|---|---|
| Job queue (admitted jobs) | 20 queued+running (configurable), bounded queue | protects memory, gives clear "queue full" errors |
| Hardware-bound jobs | limited by **leases**, not by a count | 20 jobs on XDS110-1 still run one at a time |
| CPU-bound jobs (Go decoders, dedicated Python) | `NumCPU-1` | avoid oversubscription |
| I/O-bound jobs (CLI runners, waits) | 20–50 | cheap |
| Python worker processes | max 8 by default (10–15 configurable) | ~40–100 MB each with SDKs |

### 2. Resource leases (in the core, not in workers)

- Resources are named: `xds110:<serial>`, `saleae:<id>`, `pixel:<adb-serial>`, `psu:<alias>`, `can:<channel>`.
- A job declares all resources up front; the scheduler grants them **all-or-nothing**, acquiring in a
  global sorted order (deadlock-free).
- Leases have a **TTL** renewed by worker heartbeats; a dead worker's leases expire and its safe-state
  hook runs (ADR-0007).
- Modes: `exclusive` (default) and `shared-read` (e.g. several viewers of one live status).
- Priority + aging: interactive actions from the Devices page can preempt *queued* automation jobs
  (never running ones); waiting jobs age to avoid starvation.
- Every grant/release is logged with `job_id` and visible in the UI ("in use by job #123").

### 3. Backpressure per stream type

| Stream | Policy when consumer is slower | Why |
|---|---|---|
| Control messages, results | **never drop**; bounded channel blocks the producer | correctness |
| Logs (CAN, logcat, UART, build output) | **file gets everything**; UI view samples/drops with a "N lines skipped" marker | logs are evidence |
| Measurements (V/I, RSSI, status) | **conflate**: keep latest per key | UI only needs current value |

Batching: workers send `EventBatch` every **100–250 ms** or every 200 lines; the core pushes to the
UI at **4–10 Hz**.

### Initial configuration (benchmark starting points, not hard limits)

| Parameter | Initial value |
|---|---|
| Concurrent jobs (admitted) | 20 |
| Max Python worker processes | 8 (up to 15) |
| CPU pool | NumCPU-1 |
| UI event rate | 4–10 Hz |
| Log batch interval | 100–250 ms |
| Queue policy | bounded, per-stream policy above |
| Lease TTL / renewal | 10 s / every 2 s |
| Worker heartbeat | 2 s (unhealthy after 3 misses) |
| Cancellation | supported at job, step and subprocess level; grace 5 s then kill |

## Consequences

- Predictable resource use; clear UI states (queued / waiting for resources / running).
- Jobs must declare resources; undeclared device access is a bug (adapters check the lease).
- Values above are validated in M5 stress tests.

## Review notes

_(add comments here)_
