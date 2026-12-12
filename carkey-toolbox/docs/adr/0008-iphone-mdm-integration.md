# ADR-0008: iPhone Bluetooth control via Apple MDM (NanoMDM)

- Status: **Proposed** (implemented on the prototype branch)
- Date: 2026-12-09

## Context

Engineering automation needs to switch an iPhone's Bluetooth ON/OFF without touching the phone.
Apple exposes this only through MDM (`Settings` command, Bluetooth item) on supervised devices.
The team chose NanoMDM as the MDM server. The application must report real execution results,
support concurrent automation and stay independent of the MDM provider.

## Decisions

1. **Go module `internal/iphone`, independent of Wails.** Layers: domain (state machine, errors),
   app (use cases), mdm (provider/event interfaces), adapters (nanomdm, relay, store). Wails
   bindings and the Python host-call bridge are thin adapters.
2. **Payloads follow Apple's schema, not examples from elsewhere.** `Settings` is an *array* of
   dictionaries (`Item = Bluetooth`, `Enabled`), verified against
   `apple/device-management@release` (`settings.yaml`, `example1.plist`). Tests assert the exact XML.
3. **Status from events, not from enqueue.** NanoMDM has no command-status API; results arrive as
   `mdm.Connect` webhooks. The service tracks a lifecycle that separates transport (queued, APNs)
   from execution (device contacted, acknowledged/rejected), with deadlines, late results and
   early-result buffering (results that arrive before the enqueue response).
4. **Relay for event delivery by default.** A small `mdm-event-relay` next to NanoMDM receives
   HMAC-signed webhooks; the desktop app long-polls it over HTTPS. No inbound port on engineering
   PCs. A direct webhook listener is available for LAN/VPN setups.
5. **Per-device serialization + idempotency.** One Bluetooth command in flight per device; same
   requested state joins it, opposite state is a `conflict`. Devices are independent.
6. **Automation through the existing engines.** Go API (`BluetoothController`) for future Go
   automation; a Python→Go host call (`iphone.bluetooth.set`) exposes it to the current CI/CD
   pipelines (`iphone_bluetooth` step) and Python tools.
7. **Secrets in the OS credential store (go-keyring) or environment variables**, never in files.
8. **JSON-file persistence** behind repository interfaces until SQLite lands (M1).

## Consequences

- Reliable, explainable results ("acknowledged by device" vs "queued").
- One more small service (relay) to operate next to NanoMDM.
- A timed-out command can still execute later (no cancel API); recorded and surfaced as *late result*.

## Review notes

_(add comments here)_
