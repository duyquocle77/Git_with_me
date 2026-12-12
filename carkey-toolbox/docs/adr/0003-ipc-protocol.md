# ADR-0003: IPC between the core and Python workers

- Status: **Proposed** (team decision needed: option B vs C)
- Date: 2026-12-02

## Context

The prototype uses JSON-RPC 2.0, one JSON message per line over the worker's stdin/stdout. It works,
needs no ports and dies with the app, but has no schema: field names drift between Go and Python and
there is no generated code. The proposed stack lists **gRPC + Protobuf**.

Constraints on corporate Windows PCs: endpoint protection and firewall policies, no admin rights,
packaged Python (every extra native wheel adds size and AV surface).

## Options considered

| Option | Schema / codegen | Transport | Pros | Cons |
|---|---|---|---|---|
| A. JSON-RPC over stdio (today) | none | pipes | simplest, proven in prototype | no schema, weak typing, JSON overhead for high-rate data |
| **B. Protobuf messages over stdio** | `.proto` → Go + Python | pipes, length-prefixed frames | typed contract and codegen; no ports; worker lifetime bound to parent; small dependency (`protobuf` only) | own small framing/multiplexing layer (request id, stream id) |
| C. gRPC + Protobuf | `.proto` → Go + Python | TCP on 127.0.0.1 (or named pipe) | standard RPC, streaming, deadlines, tooling | listening ports, `grpcio` wheel (large, native) per worker, port/token management, harder AV/firewall story on locked-down PCs |

## Decision (proposed)

**Option B now, keep C open.** Define the contract in Protobuf from M2 and send it over stdio:

```
frame := uvarint(length) || bytes(Envelope)
message Envelope {
  uint64 id = 1;            // request id (0 = notification)
  uint32 stream = 2;        // multiplexed stream (logs, events)
  oneof body { Hello hello = 10; Heartbeat hb = 11; Request req = 12; Response resp = 13;
               Event event = 14; EventBatch batch = 15; Cancel cancel = 16; Error error = 17; }
}
```

- stdout carries only frames; worker logs go through `Event`/`EventBatch` (same protection as the
  prototype: original fd reserved for protocol, `print` redirected).
- High-rate data uses `EventBatch` (see ADR-0004).
- Because the `.proto` is the source of truth, moving to gRPC later (option C) changes only the
  transport layer — e.g. when workers must run on another machine.

## Consequences

- Typed, versioned contract shared by Go and Python, generated code in CI.
- No network exposure; nothing for firewalls to inspect.
- We own ~200–300 lines of framing/multiplexing code with tests.

## Open questions

1. Does the team require gRPC now (e.g. remote lab PCs planned in 2027)? If yes → option C, bind
   127.0.0.1 with a random port and a per-session token, and run an AV/firewall spike at the start of M2.

## Review notes

_(add comments here)_
