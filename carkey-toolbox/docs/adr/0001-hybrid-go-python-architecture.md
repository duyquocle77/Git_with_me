# ADR-0001: Hybrid Go core with Python and Go workers

- Status: **Proposed**
- Date: 2026-12-02
- Deciders: car access tooling team

## Context

The prototype (M0) is a Wails v2 app where Go is a thin shell and a single Python worker holds all
logic: tools, lab drivers, the CI/CD pipeline engine and the CAN log decoder. It proved the value
(team tools, lab control, release pipeline, decoders) but showed limits:

- One Python process: a hanging vendor SDK or a crash takes down every tab.
- Orchestration lives in Python threads; CPU-heavy decoding (≈480k frames ≈ 10 s) competes with
  device status polling for the GIL.
- No central notion of jobs, exclusive device ownership or result history.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| A. Keep "thin Go, thick Python" | No rewrite; fastest short term | Weak isolation, GIL contention, no orchestration/locking across tabs |
| B. Python-only desktop app (Qt/PySide) | One language | Harder distribution, weak concurrency, UI less modern |
| **C. Go core engine + Python workers + Go workers** | Isolation per hardware session, real concurrency, central scheduling and leases, fast decoders, single binary shell | Two languages, IPC contract to maintain, migration effort |

## Decision

Adopt **option C**: Go owns orchestration (jobs, scheduling, leases, events, storage, worker
lifecycle); Python workers execute hardware and script tasks through existing Python APIs; Go
workers (in-process goroutines) handle CPU-bound and protocol work. Layers as described in
[architecture.md](../architecture.md).

## Consequences

- Positive: crash isolation, predictable concurrency, exclusive device access, faster decoding,
  one place for history and logs.
- Negative: an explicit, versioned IPC contract (ADR-0003); both Go and Python skills needed;
  decoders exist twice during migration (mitigated by golden-file parity tests).
- Migration is incremental from the prototype (see [roadmap](../roadmap.md)), not a rewrite from zero.

## Review notes

_(add comments here)_
