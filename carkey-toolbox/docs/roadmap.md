# Roadmap

> Status: **Proposed** · See [architecture.md](architecture.md) and [ADRs](adr/README.md)

Principles:

- **Incremental migration** from the working prototype (M0), not a rewrite from zero.
- **Every milestone ships something the team uses** (installable build + at least one real workflow).
- **Risky items early:** packaging, AV/firewall, hardware safety.
- **Measurable exit criteria** for each milestone.

```mermaid
flowchart LR
    M0["M0 Prototype<br/>(done)"] --> M1["M1 Desktop foundation<br/>+ packaging + CI"]
    M1 --> M2["M2 Worker infrastructure"]
    M2 --> M3["M3 Hardware integration<br/>+ safety"]
    M3 --> M4["M4 Automation engine"]
    M4 --> M5["M5 Performance<br/>& reliability"]
```

---

## M0 — Prototype (done)

Wails v2 + vanilla JS + one Python worker (JSON-RPC over stdio).

- Tools tab: CRC calculator, CAN `.asc` decoder (DBC, CAN-TP, custom services, APDU/BER-TLV, SPI mirror), APDU/TLV parser, BLE RSSI simulator, script templates.
- Lab Control: power supply (SCPI, mock), Saleae Logic 2, Ellisys (command backend), Android ADB.
- CI/CD: CC2745R10 pipeline (fresh workspace, CCS headless import/build, collect, sign), path settings, visual timeline.
- Tests: Go ↔ Python bridge tests, decoder unit tests, sample logs.

Kept as **reference behaviour and golden tests** for later milestones.

---

## M1 — Desktop foundation

**Scope**

- Wails 3 + React + TypeScript + Tailwind/shadcn app shell (Dashboard, Tools, Devices, Pipelines, Logs, Settings).
- Go core skeleton: config service, structured JSONL logging (`slog`), SQLite schema (jobs, steps, artifacts), event bus v0.
- Port the existing Python worker connection as-is (JSON-RPC) so current tools keep working in the new UI.
- **Packaging:** embedded Python 3.12, per-user installer, code-signing spike (ADR-0006).
- **CI:** GitHub Actions Windows build, Go + Python tests, installer artifact.

**Exit criteria**

- Installer runs on ≥ 2 colleague Windows PCs with corporate AV, no admin rights.
- CRC, CAN decoder and APDU parser usable from the new UI; outputs identical to M0 (golden files).
- Every action produces JSONL log lines with `job_id`.
- CI green on every PR.

---

## M2 — Worker infrastructure

**Scope**

- Worker supervisor: lazy start, handshake (`hello` + capabilities + protocol version), heartbeats, restart with backoff, idle shutdown (ADR-0002).
- IPC v1: Protobuf contract, stdio framing, multiplexed streams, `EventBatch` (ADR-0003; or gRPC if chosen).
- Worker roles: `shared`, `session`, `dedicated`; task metadata (`runtime`, `isolation`, `resources`).
- Start / Stop / Restart per worker in the UI; worker health page.
- Mock devices for every existing adapter.

**Exit criteria**

- Killed worker detected in ≤ 5 s and restarted automatically; other workers unaffected.
- ≥ 1000 log events/s from one worker without UI stutter (UI at 4–10 Hz, file complete).
- Cancel of a running task stops it in ≤ 2 s (≤ grace + kill).
- Worker with mismatched protocol version is rejected with a clear message.
- CPU-heavy decode no longer slows device status updates (decoder in Go or dedicated worker).

---

## M3 — Hardware integration

**Scope**

- Adapters (L5): Saleae, ADB (multi-phone), PSU, Ellisys, **CCS build runner (Go)**, **XDS110 flashing runner** (UniFlash/DSLite CLI — to confirm), UART (Go).
- Device discovery: `adb devices`, Saleae `get_devices`, XDS110 enumeration, serial ports; merge with configured aliases.
- Resource manager: named resources, leases with TTL, all-or-nothing acquisition (ADR-0004).
- **Hardware safety:** `safe_state()` per adapter, core fallback path, guard rails (ADR-0007).
- Port the CAN `.asc` decoder core to a Go worker; Python version stays as reference (parity tests).

**Exit criteria**

- Saleae capture, ADB actions, CCS build and XDS110 flash work on a real bench.
- Two jobs requesting the same device never run concurrently (test with mocks and real device).
- Killing a hardware worker during a job applies the device safe state and releases its lease.
- Go decoder output identical to Python on all sample logs; ≥ 5× faster on a 30 MB log.

---

## M4 — Automation engine

**Scope**

- Job scheduler (priorities, aging, bounded pools), workflow orchestration (multi-step, multi-device).
- Workflow definitions (YAML/JSON) — e.g. *build → flash → power cycle → start Saleae + logcat → run phone action → stop → decode → report*.
- Concurrent execution across devices; cancellation and recovery at step level.
- Result management: SQLite history, per-run artifact folder, report view/export.
- Port the CI/CD pipeline onto the orchestrator (Go runners for CCS / sign tool).

**Exit criteria**

- The example end-to-end workflow runs unattended on a bench and produces a report.
- Cancel or failure at any step releases all leases and applies safe state; no orphan processes.
- History shows every job with steps, durations, artifacts and logs.

---

## M5 — Performance and reliability

**Scope**

- Stress tests (20 concurrent jobs, 100 task types registered), memory profiling (Go pprof, Python tracemalloc).
- Event throughput tests, crash-recovery tests (kill workers/app mid-job).
- Tune ADR-0004 parameters from measurements.
- Installer polish, auto-update, user documentation and adapter/tool authoring guide.

**Exit criteria**

- 8-hour soak test: no memory growth > 10 %, no leaked processes or file handles.
- App restart after a crash recovers job history and marks interrupted jobs correctly.
- Documented performance numbers for decoder, event bus and job throughput.

---

## Decisions needed before M1 starts

| Decision | ADR | Owner |
|---|---|---|
| Stack confirmation (Wails 3 pinned, React/TS, SQLite driver) | 0005 | team |
| Packaging approach + code-signing certificate | 0006 | team + IT |
| IPC: Protobuf over stdio vs gRPC (needed by M2) | 0003 | team |
| Hardware safety defaults (PSU on crash, flash interruption) (needed by M3) | 0007 | lab owners |
| Flashing tool for CC2745R10 (UniFlash/DSLite?) (needed by M3) | — | firmware team |
