# Car Key Toolbox — Target Architecture

> Status: **Proposed** · Audience: smart car access (phone key) team · Related: [ADR index](adr/README.md), [Roadmap](roadmap.md)

## 1. Purpose and scope

A local desktop application that gives the team one place to:

- run engineering **tools and scripts** (CRC, CAN/ASC decoding, APDU/TLV parsing, simulators, legacy Python scripts);
- **control lab hardware** (power supplies, Saleae, Ellisys, XDS110, Android phones over ADB, UART/SPI/CAN/BLE devices);
- run **build / release pipelines** (CCS headless build of APP + FBL for CC2745R10, artifact collection, OEM signing);
- later, run **automated multi-device test workflows** and keep their results.

Target scale: **20–100 task types**, up to **~20 concurrent jobs**, a handful of physical devices per lab PC,
logs up to several hundred MB.

Non-goals (for now): remote/multi-PC execution, multi-user server, cloud storage.

## 2. Architectural drivers

| Driver | Consequence |
|---|---|
| Most existing tools and vendor APIs are **Python** (Saleae, scripts, pyserial, cantools) | Python stays the execution runtime for hardware and scripts |
| Hardware SDKs can **hang or crash** | Hardware sessions run in isolated processes; the core must survive and recover |
| Physical devices are **exclusive** (one job on XDS110-1 at a time) | Central resource management with leases |
| Logs/streams can be **high-rate** (CAN, logcat, UART) | Batching and backpressure; files are the source of truth, UI is a view |
| CPU-heavy decoding in Python is slow and fights the **GIL** | CPU-bound work moves to Go (or native libs / process pool) |
| Must be **shareable** with colleagues on corporate Windows PCs | Single installer, embedded Python, no admin rights, AV/firewall friendly, code-signed |
| Some actions are **physically unsafe** if interrupted (power, flashing) | Explicit hardware safety policy (ADR-0007) |

## 3. Logical architecture (6 layers)

```mermaid
flowchart TB
    L1["<b>L1 Presentation</b><br/>React + TypeScript + Tailwind/shadcn<br/>Dashboard · Devices · Automation · Logs · Reports · Settings"]
    L2["<b>L2 Desktop application</b><br/>Wails 3 + Go<br/>Window lifecycle · UI API (typed bindings) · App config · Permissions"]
    L3["<b>L3 Core engine</b> (Go)<br/>Job manager · Scheduler · Orchestrator · Event bus · Resource manager · Worker supervisor · Storage"]
    L4A["<b>L4A Python workers</b> (processes)<br/>Saleae · ADB · lab instruments · scripts · ML"]
    L4B["<b>L4B Go workers</b> (in-process goroutines)<br/>Log/ASC decoding · binary protocols · UART · CCS/DSLite runners · monitoring"]
    L5["<b>L5 Hardware abstraction</b><br/>Adapters · device discovery · connection management · safe state"]
    L6["<b>L6 Physical resources</b><br/>Saleae · XDS110 · Pixel · PSU · Ellisys · UART · SPI · CAN · BLE"]
    L1 <-->|"typed Wails bindings + events"| L2
    L2 <--> L3
    L3 <-->|"Protobuf over stdio (ADR-0003)"| L4A
    L3 <-->|"Go interfaces / channels"| L4B
    L4A --> L5
    L4B --> L5
    L5 --> L6
```

### Layer responsibilities

| Layer | Owns | Must not |
|---|---|---|
| L1 Presentation | Rendering, user input, client-side view state | Contain business logic or talk to workers directly |
| L2 Desktop app | Window/tray, binding Go services to TS, dialogs, OS integration (open file/folder), app config | Orchestrate jobs |
| L3 Core engine | Jobs, queues, concurrency limits, leases, event routing, persistence, worker lifecycle | Call vendor SDKs directly |
| L4A Python workers | Executing hardware/script tasks via Python APIs | Decide scheduling or hold resources without a lease |
| L4B Go workers | CPU-bound and protocol work, subprocess runners | Block the event bus |
| L5 Hardware abstraction | Uniform device interface, discovery, reconnect, safe state | Know about jobs or UI |

## 4. Core engine (L3) components

```mermaid
flowchart LR
    UI[UI / API] --> JM[Job manager]
    JM --> SCH[Scheduler]
    SCH -->|acquire leases| RM[Resource manager]
    SCH -->|dispatch| ORCH[Orchestrator<br/>workflow steps]
    ORCH --> SUP[Worker supervisor]
    ORCH --> GOW[Go workers]
    SUP --> PW[(Python workers)]
    PW -- events --> BUS[Event bus]
    GOW -- events --> BUS
    BUS --> UI
    BUS --> LOG[(JSONL logs / capture files)]
    JM --> DB[(SQLite)]
```

| Component | Responsibility |
|---|---|
| **Job manager** | Accept job requests, assign `job_id` / `trace_id`, persist state transitions (`queued → waiting_resources → running → succeeded/failed/cancelled`), cancellation, timeouts |
| **Scheduler** | Bounded pools per workload class, priorities, fairness, all-or-nothing lease acquisition (ADR-0004) |
| **Orchestrator** | Execute multi-step workflows (e.g. build → flash → power-cycle → capture → decode), propagate cancel, clean up on failure |
| **Resource manager** | Device inventory (from discovery + config), leases with TTL, ownership, safe-state hooks (ADR-0007) |
| **Worker supervisor** | Start/stop/restart worker processes, handshake, heartbeats, crash detection, idle shutdown (ADR-0002) |
| **Event bus** | Typed events, batching, per-stream backpressure policy, fan-out to UI (4–10 Hz) and to files |
| **Storage** | SQLite for jobs/results/metadata; files for large logs and captures (ADR-0005) |

## 5. Job lifecycle

```mermaid
stateDiagram-v2
    [*] --> queued
    queued --> waiting_resources: scheduled
    waiting_resources --> running: all leases granted
    waiting_resources --> cancelled: cancel
    running --> succeeded
    running --> failed: error / timeout / worker crash
    running --> cancelling: cancel
    cancelling --> cancelled: task stopped + safe state applied
    succeeded --> [*]
    failed --> [*]
    cancelled --> [*]
```

Every transition is persisted and emitted as an event carrying `job_id`, `trace_id`, `step`, `worker`, `resources`.

## 6. Data and configuration

| Data | Store | Notes |
|---|---|---|
| App settings, per-machine paths | JSON/TOML under user config dir | edited in Settings UI |
| Device inventory | config + discovery | discovered devices merged with configured aliases |
| Pipeline / workflow definitions | YAML/JSON in repo or shared folder | versioned with the project |
| Customer data (DBC, CAN-TP services, SPI formats, TLV tags) | `defs_local/` | **never committed** |
| Jobs, step results, artifacts index | SQLite (WAL) | single writer goroutine |
| Application logs | JSONL, rotated | `ts, level, msg, job_id, trace_id, worker, device` |
| Large captures (logcat, CAN, Saleae, build logs) | files in a run folder | referenced from SQLite |

## 7. Cross-cutting concerns

- **Observability:** structured JSONL logs end to end; worker logs are forwarded over IPC and written by the core; per-job folder with all artifacts.
- **Cancellation and timeouts:** every job/step has a deadline; cancel propagates core → worker → subprocess tree; forced kill after grace period.
- **Versioning:** IPC protocol version and worker capabilities negotiated at handshake; incompatible workers are rejected with a clear message.
- **Security:** no listening network ports by default; secrets (e.g. signing keys) never stored in config files or logs; customer definitions kept out of git; installer and binaries code-signed.
- **Testability:** every device adapter has a mock; core engine testable without hardware; golden-file tests for decoders (Python ↔ Go parity).

## 8. Mapping from the current prototype (M0)

| Prototype module | Becomes |
|---|---|
| `frontend/*.js` (3 tabs) | Reference UX for the React rewrite |
| `internal/pybridge` | One worker connection inside the Worker supervisor |
| `python/worker.py` | Python worker entry point with `--role` |
| `python/lab/*` drivers | L4A adapters (reused), locks → core leases |
| `python/cicd/pipeline.py` | Logic ported to Go runners (CCS/DSLite/sign tool) + Orchestrator |
| `python/candecode/*` | Kept as reference + golden tests; core ported to Go worker (L4B) |
| `python/tools/*` | Run on shared Python workers |

## 9. Decisions

See [adr/README.md](adr/README.md). Decisions in **Proposed** state need team review before M1 starts.
