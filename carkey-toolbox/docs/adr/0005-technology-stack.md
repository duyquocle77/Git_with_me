# ADR-0005: Technology stack

- Status: **Proposed**
- Date: 2026-12-02

## Decision

| Concern | Choice | Notes |
|---|---|---|
| Desktop framework | **Wails 3** (pin 3.1.x) | Stable since v3.0.0 (26 Oct 2026); weekly releases → pin and upgrade deliberately. Prototype is on v2.10.1; migrate bindings to v3 *services* together with the React move |
| Backend / core | **Go** (1.24+) | goroutines + channels for bounded pools; `context` for cancellation |
| Frontend | **React + TypeScript** (Vite) | Wails 3 generates TS bindings for Go services |
| UI components | **Tailwind + shadcn/ui** | dashboard, tables, forms; current prototype effects can be ported |
| IPC | **Protobuf over stdio**; gRPC optional later | see ADR-0003 |
| Python runtime | **Python 3.12** (pinned, embedded) | standard GIL build; no free-threaded build |
| Data processing | Go for decoding/streams; NumPy/Pandas only in analysis workers | keep heavy wheels out of hardware workers |
| Database | **SQLite** via `modernc.org/sqlite` (pure Go, no cgo), WAL mode, single writer | jobs, results, artifact index; big data stays in files |
| Logging | **Structured JSONL** via Go `log/slog`, rotation | fields: ts, level, msg, job_id, trace_id, worker, device |
| CAN/DBC in Go | `go.einride.tech/can` (to evaluate) | for the Go decoder port; Python `cantools` stays as reference |
| Serial in Go | `go.bug.st/serial` (to evaluate) | UART protocol workers |
| Build | Go + Vite + Python packaging | ADR-0006 |
| CI | GitHub Actions, Windows runner | build, Go/Python tests, decoder golden tests, artifact |

## Consequences

- Node/npm needed for building (not for end users).
- Two dependency ecosystems (Go modules, pip) → lock files and CI checks for both.

## Review notes

_(add comments here)_
