# ADR-0002: Worker runtime and process isolation

- Status: **Proposed**
- Date: 2026-12-02

## Context

20–100 task types must run without one process per task (startup 50–150 ms and 15–100 MB per Python
process, plus IPC overhead), yet a hanging SDK must not affect unrelated work. CPython threads do not
run CPU-bound code in parallel (GIL); free-threaded 3.13+ builds are not yet safe to assume for our
native dependencies (pyvisa, cantools, vendor SDKs).

## Decision

### Isolation is chosen by failure domain and resource ownership

Each task type declares where it runs:

```yaml
task: saleae.capture
runtime: python            # python | go
isolation: session         # shared | session | dedicated
session_key: saleae:{device_id}
resources: [saleae:{device_id}]
cpu_bound: false
```

| Isolation | Process model | Used for |
|---|---|---|
| `shared` | small pool of general Python workers (1–2) | short scripts, CRC/APDU tools, automation scripts without held connections |
| `session` | **one long-lived process per hardware session**, sticky routing by `session_key` | Saleae manager, a PSU over VISA/serial, `adb` + logcat for one phone |
| `dedicated` | process from a bounded pool, recycled after N jobs | CPU-heavy or untrusted Python (ML, analysis, leaky legacy scripts) |
| Go in-process | goroutines in the core, bounded pools | ASC/CAN-TP/APDU decoding, UART/binary protocols, CCS/DSLite/sign-tool runners, monitoring |

Rules:

- Never start a process per event; never one process per small task.
- A session worker may run several I/O tasks concurrently **only** if the underlying API is safe for it;
  otherwise tasks are serialized per session.
- CPU-bound Python goes to `dedicated` workers or is ported to Go / native libraries.
- External CLIs (CCS `ccs-server-cli`, UniFlash/DSLite, OEM sign tool) are run **directly by Go**
  (no Python in between), with output streaming and process-tree kill.

### Worker types

| Worker type | Technology | Workload |
|---|---|---|
| Hardware workers | Python (`session`) | Saleae, ADB, VISA/serial instruments, Ellisys |
| Protocol workers | Go (in-process) | UART, binary protocols, log/ASC decoding |
| Analysis workers | Go, or Python (`dedicated`) | statistics, ML, data processing |
| Automation workers | Python (`shared`) | existing Python scripts |
| System workers | Go (in-process) | monitoring, scheduling, orchestration, CLI runners |

### Lifecycle (supervisor)

```mermaid
stateDiagram-v2
    [*] --> starting: first task needs it
    starting --> ready: hello + capabilities OK
    starting --> failed: handshake timeout / version mismatch
    ready --> busy: task assigned
    busy --> ready: task done
    ready --> stopping: idle timeout / app exit
    busy --> unhealthy: heartbeat missed
    unhealthy --> restarting: kill process tree, release leases, apply safe state
    restarting --> starting: backoff 1s, 2s, 4s… (max 5 restarts / 10 min)
    stopping --> [*]
```

- **Handshake:** `hello {protocol_version, worker_role, capabilities[], pid, python_version}`.
- **Heartbeat** every 2 s from a dedicated thread (independent of the task thread), missed ×3 → unhealthy.
  "Worker alive" (heartbeat) is distinct from "task stuck" (task deadline).
- **Lazy start, idle shutdown** (default 10 min); session workers holding a lease are not idled out.
- **Shutdown order** on exit: cancel jobs → apply safe state (ADR-0007) → stop workers → flush logs.

## Consequences

- Hangs/crashes are contained to one device session or one dedicated process.
- Bounded memory: shared (1–2) + sessions (one per active device) + dedicated pool (≤ cores-1).
- Requires task metadata (`runtime`, `isolation`, `resources`) for every task type.

## Open questions

1. Which Python APIs are safe for concurrent calls within one session (Saleae automation API, pyvisa)?
2. Default number of shared workers (1 or 2)?

## Review notes

_(add comments here)_
