# ADR-0007: Hardware safety policy

- Status: **Proposed** (needs agreement with lab owners)
- Date: 2026-12-02

## Context

Automation can leave hardware in an unsafe or misleading state if a job is cancelled, a worker
crashes or the app exits: a power supply output stays ON, a flash operation stops half-way, a phone
stays in airplane mode, a capture keeps running and fills the disk.

## Decision

### Every adapter declares a safe state and how to reach it

| Device | Safe state | Reached by |
|---|---|---|
| Power supply | output OFF (or configured "hold" value) | adapter `safe_state()`; **fallback path from the core** if the worker is dead (second short-lived connection) |
| XDS110 / flashing | never interrupt mid-programming unless forced; mark target "unknown" after interruption | runner refuses soft-cancel during write phase; forced kill marks device for re-flash |
| Saleae | stop capture, keep partial file | `capture.stop()` / close |
| Android (ADB) | restore radios changed by the job (BT/NFC/airplane), stop logcat | job records changes; cleanup step restores |
| Ellisys | stop recording, save trace | adapter commands |

### When safe state is applied

1. Job cancelled → after the step stops (grace period), run the cleanup for its leased devices.
2. Worker crash / lease expiry → core applies the fallback safe state for that worker's leases.
3. App exit → cancel jobs, apply safe state to all leased devices, then stop workers.

### Guard rails

- Dangerous actions (power, flash, reboot, erase) require confirmation in manual mode and must be
  declared in workflow definitions.
- Per-device limits in config (e.g. PSU max voltage/current) are enforced by the adapter, not the UI.
- Every safety action is logged with `job_id` and shown in the UI.

## Consequences

- Adapters are not complete without `safe_state()` and a mock test for it.
- Some actions (flash write) are intentionally not instantly cancellable.

## Open questions

1. Power supply: on crash, switch OFF or hold last value? (per device setting?)
2. Which PSU models and current limits per bench?

## Review notes

_(add comments here)_
