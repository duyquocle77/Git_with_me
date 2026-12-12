# iPhone Controller (Apple MDM) — Setup, Usage and Troubleshooting

The iPhone Controller turns an enrolled, **supervised** iPhone's Bluetooth setting ON/OFF through
Apple's MDM `Settings` command, sent via a NanoMDM server, and reports the device's real
execution result. It is available in the **📱 iPhone** tab, from CI/CD pipelines, from Python
tools and from Go code.

- [1. Concepts: submission vs. APNs vs. acknowledgement](#1-concepts-submission-vs-apns-vs-acknowledgement)
- [2. Architecture](#2-architecture)
- [3. Prerequisites](#3-prerequisites)
- [4. NanoMDM deployment](#4-nanomdm-deployment)
- [5. APNs push certificate](#5-apns-push-certificate)
- [6. Supervision and enrollment of the iPhone](#6-supervision-and-enrollment-of-the-iphone)
- [7. Event delivery: relay (recommended) or webhook](#7-event-delivery-relay-recommended-or-webhook)
- [8. Application configuration](#8-application-configuration)
- [9. Using Bluetooth ON/OFF](#9-using-bluetooth-onoff)
- [10. Automation](#10-automation)
- [11. Troubleshooting](#11-troubleshooting)
- [12. Security model](#12-security-model)
- [13. Testing and the simulator](#13-testing-and-the-simulator)
- [14. Known limitations](#14-known-limitations)

---

## 1. Concepts: submission vs. APNs vs. acknowledgement

Sending an MDM command is **asynchronous**. Each stage proves something different:

| Stage (state) | What happened | What it does **not** prove |
|---|---|---|
| `SUBMITTING` → `QUEUED` | NanoMDM accepted and stored the command for the enrollment | that the iPhone knows about it |
| `PUSH_REQUESTED` | Apple's APNs accepted a push notification for the device | that the device received it (APNs is best effort) |
| `WAITING_FOR_DEVICE` | waiting for the device to connect | — |
| `DEVICE_CONTACTED` | the iPhone checked in (sent `Idle`) and fetched its queued commands | that it executed ours |
| `NOT_NOW` | the device answered `NotNow` (busy / locked); it will retry by itself | failure |
| `ACKNOWLEDGED` | **the iPhone reported it applied the setting** | that the radio is physically working, or that the user won't change it later |
| `FAILED` | submission error or the device reported `Error` / `CommandFormatError` (with `ErrorChain`) | — |
| `TIMED_OUT` | no result before the deadline; **the command is still queued on the server and may execute later** (a *late result* is recorded if it does) | that nothing happened |

The UI therefore shows **"Last requested"** and **"Acknowledged by iPhone"** separately, and never
reports a requested state as confirmed. Physical radio state must be validated with an independent
BLE scanner/advertiser (see §10 hardware validation).

## 2. Architecture

```mermaid
flowchart LR
    UI["📱 iPhone tab<br/>(frontend/iphone.js)"] -- Wails bindings --> B["iphone.go<br/>(thin bindings)"]
    PY["Python pipelines / tools<br/>step iphone_bluetooth · ctx.host()"] -- host call over stdio --> B
    B --> SVC["internal/iphone/app.Service<br/>state machine · per-device serialization · deadlines"]
    SVC --> CMD["mdmcmd<br/>Apple payloads (plist)"]
    SVC -- mdm.Provider --> NC["nanomdm.Client<br/>PUT /v1/enqueue/{id}"]
    NC -- HTTPS + Basic auth --> NANO[("NanoMDM")]
    NANO -- APNs --> PHONE["Supervised iPhone"]
    PHONE -- check-in + result --> NANO
    NANO -- "webhook (HMAC)" --> RELAY["mdm-event-relay"]
    RELAY -- "HTTPS long-poll (outbound from PC)" --> SRC["relay.Client<br/>mdm.EventSource"]
    SRC --> SVC
    SVC --> STORE[("devices.json / commands.json")]
    SVC -- events --> UI
```

| Package | Responsibility |
|---|---|
| `internal/iphone/domain` | Device, Command, lifecycle state machine, typed error kinds (no dependencies) |
| `internal/iphone/mdmcmd` | Apple command payloads + result parsing, validated against `apple/device-management@release` |
| `internal/iphone/plist` | Dependency-free XML plist encoder/decoder |
| `internal/iphone/mdm` | Provider and EventSource interfaces, provider-independent `Event` |
| `internal/iphone/mdm/nanomdm` | NanoMDM HTTP client, webhook parsing + HMAC, direct webhook listener |
| `internal/iphone/mdm/relay` | Relay server (runs next to NanoMDM) and long-poll client |
| `internal/iphone/app` | Use cases: register devices, Bluetooth ON/OFF, wait, status, history, metrics |
| `internal/iphone/store` | JSON-file repositories (atomic writes); replaceable by SQLite (roadmap M1) |
| `internal/iphone` | Module wiring: config, secrets (OS credential store), JSONL logs, lifecycle |
| `cmd/mdm-event-relay` | Relay binary for the MDM server |
| `cmd/mdm-sim` | NanoMDM + iPhone simulator for demos/tests (not an MDM server) |

**Why the provider has no `GetCommandStatus`:** neither Apple's protocol nor NanoMDM offers a
"query command result" API. Results arrive when the device checks in, and NanoMDM publishes them
as `mdm.Connect` webhooks. The application layer tracks status from those events.

## 3. Prerequisites

| Item | Notes |
|---|---|
| NanoMDM | reachable by the iPhones over HTTPS (public DNS name or reachable from the phones' network) |
| TLS | valid certificate on the MDM endpoint (reverse proxy such as Caddy/nginx/Traefik) |
| APNs MDM push certificate | from Apple (§5); requires a vendor-signed CSR |
| SCEP server + CA | issues the device identity certificate during enrollment (e.g. `micromdm/scep`, or your PKI) |
| Enrollment profile | `com.apple.mdm` payload with the right AccessRights (§6) |
| **Supervised** iPhone | Apple Configurator 2 or Automated Device Enrollment (ADE/ABM). **Not** User Enrollment |
| mdm-event-relay (recommended) | so the desktop PC needs no inbound port (§7) |

Nothing in this module bypasses supervision, enrollment or Apple's security requirements.

## 4. NanoMDM deployment

NanoMDM is a minimal MDM server; it does not include SCEP, enrollment profile hosting or a device
inventory. Follow its quickstart and operations guide: <https://github.com/micromdm/nanomdm/tree/main/docs>.

Minimal example (behind a TLS reverse proxy that forwards `/mdm`, `/checkin`, `/v1/`, `/version` to
NanoMDM and `/relay/` to the relay):

```sh
# NanoMDM (verified with nanomdm@349bac5, 2026-11-20)
nanomdm \
  -ca /etc/nanomdm/ca.pem \                       # CA that issued device identity certs (SCEP)
  -api "$NANOMDM_API_KEY" \                       # enables /v1 API; HTTP Basic user "nanomdm"
  -storage file -storage-dsn /var/lib/nanomdm/db \
  -webhook-url http://127.0.0.1:9600/webhook \    # to mdm-event-relay on the same host
  -webhook-hmac-key "$RELAY_WEBHOOK_HMAC_KEY" \
  -listen 127.0.0.1:9000

# upload the APNs push certificate (see §5)
curl -u "nanomdm:$NANOMDM_API_KEY" -T push.pem https://mdm.example.com/v1/pushcert
```

API used by the toolbox (no other endpoints):

| Call | Purpose |
|---|---|
| `PUT /v1/enqueue/{enrollment_id}` (raw plist body) | submit Settings / DeviceInformation commands |
| `GET /version` | reachability |
| `GET /v1/pushcert?topic=…` | authentication check and APNs certificate expiry |

## 5. APNs push certificate

- MDM push certificates are issued at <https://identity.apple.com/pushcert> using a CSR **signed by
  an MDM vendor certificate** (Apple Developer Enterprise / MDM CSR signing). See NanoMDM's
  quickstart for the `mdmctl`/`mdm-signing` style tooling options.
- The certificate's topic (UID, `com.apple.mgmt.External.<uuid>`) must match the enrollment
  profile's `Topic`. Put the topic in the toolbox settings to monitor expiry (warning < 30 days).
- Renew with the **same Apple Account** before expiry, otherwise all devices must re-enroll.

## 6. Supervision and enrollment of the iPhone

Bluetooth via MDM is only possible when **all** of these hold (Apple `settings.yaml`, Bluetooth item):

- iOS **11.3+**, **supervised** device;
- **device-channel** MDM enrollment (not User Enrollment; on Shared iPad: device channel only);
- enrollment profile **AccessRights** include **2048** ("Allow manipulation of settings") and
  **32** ("Allow query of network information"). For the *Refresh info* button also **16**
  (device information). Using **8191** (all rights) is common for lab devices.

Steps:

1. **Supervise** the iPhone: Apple Configurator 2 → *Prepare* → *Supervise devices* (erases the device),
   or assign it via Apple Business Manager for ADE.
2. Create an **enrollment profile** (`com.apple.mdm` payload) pointing to your NanoMDM `ServerURL`
   (`/mdm`), `CheckInURL` (`/checkin`), `Topic` (APNs topic), the SCEP identity payload and
   `AccessRights` as above. Sign it if your policy requires.
3. **Install** the profile on the device (Configurator, or ADE automatically).
4. Find the **enrollment ID**: for device-channel enrollments NanoMDM uses the device **UDID**. It
   also appears in the toolbox as a *New enrollment seen* banner once the device sends
   Authenticate/TokenUpdate (events must be configured), with a **Register** button.
5. In the toolbox: **Register iPhone** → name + enrollment ID → **Refresh info** to confirm
   `Supervised` and the iOS version.

## 7. Event delivery: relay (recommended) or webhook

Command results reach the toolbox only through NanoMDM webhooks. Choose one mode in Settings:

| Mode | When | Network |
|---|---|---|
| **relay** (default) | PC behind NAT / corporate firewall | PC → `https://mdm.example.com/relay` outbound HTTPS long-poll |
| webhook | NanoMDM can reach the PC (same LAN / VPN) | NanoMDM → `http(s)://<pc>:9443/webhook/nanomdm` (open the port) |
| none | submission only | results never arrive → commands time out |

Relay deployment (same host as NanoMDM):

```sh
RELAY_WEBHOOK_HMAC_KEY=... RELAY_TOKEN=$(openssl rand -hex 32) \
  mdm-event-relay -listen 127.0.0.1:9600 -capacity 10000
# reverse proxy: https://mdm.example.com/relay/* -> http://127.0.0.1:9600/* (strip /relay)
```

The relay verifies NanoMDM's `X-Hmac-Signature`, keeps the last N events in memory and serves
`GET /v1/events?after=<seq>&wait=25` to clients with the bearer token. If events were dropped
(buffer overflow or relay restart) the toolbox shows a *gap* warning; commands in flight then
time out rather than being reported as successful.

## 8. Application configuration

Open **📱 iPhone → ⚙ Settings**. Non-secret settings are stored in
`%APPDATA%\carkey-toolbox\iphone\config.json` (Windows; `~/.config/...` on Linux), history in
`devices.json` / `commands.json`, logs in `logs\iphone.jsonl`.

| Setting | Example | Notes |
|---|---|---|
| Enable | on | |
| NanoMDM endpoint | `https://mdm.example.com` | HTTPS required (plain HTTP only for `localhost`) |
| API username | `nanomdm` | |
| APNs topic | `com.apple.mgmt.External.…` | optional, enables expiry check |
| Extra CA bundle | `C:\certs\corp-ca.pem` | private PKI; certificates are always verified |
| Event delivery | `relay` | see §7 |
| Command timeout | `120s` | deadline for the device result |
| Retry limit | `2` | only for connection failures **before** reaching NanoMDM |

Secrets (never in files, logs or the UI):

| Secret | Environment variable (overrides) | Stored in |
|---|---|---|
| NanoMDM API key | `NANOMDM_API_KEY` | Windows Credential Manager / macOS Keychain / Secret Service |
| Relay token | `MDM_RELAY_TOKEN` | same |
| Webhook HMAC key | `NANOMDM_WEBHOOK_HMAC_KEY` | same |

Then click **🔌 Test connection**: reachability, API authentication, NanoMDM version and APNs
certificate expiry are checked without touching any device.

## 9. Using Bluetooth ON/OFF

1. Select the iPhone card; check *Supervised* (use **Refresh info** if unknown).
2. Click **Bluetooth OFF** or **Bluetooth ON** → confirm.
3. Watch the stepper: *Submitted → Queued → APNs push → iPhone contacted → Acknowledged*.
   The countdown shows when the command will time out.
4. The card shows **Acknowledged by iPhone** only after the device's result. Errors show the
   classification, a hint and Apple's `ErrorChain`.

While a Bluetooth command is in flight, both buttons are disabled for that iPhone. Requests from
automation for the **same** state join the in-flight command; the **opposite** state is rejected
with a `conflict` error (no silent re-ordering). Other iPhones are independent.

The **Command history** table filters by device, operation, status and time range.

## 10. Automation

**Go** (in-process, e.g. a future Go automation engine):

```go
bt := module.Service.Bluetooth() // app.BluetoothController
if err := bt.Disable(ctx, deviceID); err != nil { // waits for the device result
    switch domain.KindOf(err) {
    case domain.KindOffline, domain.KindTimeout: /* retry later / mark bench */
    case domain.KindRejected, domain.KindUnsupported: /* configuration problem */
    }
    return err
}
// or: module.Service.EnableBluetooth(ctx, deviceID) / DisableBluetooth(ctx, deviceID)
```

`ctx` deadlines are honoured; without one, the configured command timeout applies.

**CI/CD pipeline step** (`python/cicd/cicd_config.json`):

```json
{"id": "bt_off", "name": "iPhone Bluetooth OFF", "type": "iphone_bluetooth",
 "device": "${IPHONE}", "state": "off", "timeout_s": "${ACK_TIMEOUT_S}"}
```

The example pipeline **iPhone Bluetooth OFF/ON BLE test** implements: OFF → wait for
acknowledgement → BLE advertising test → ON → wait → BLE connection test → save results. Replace
the two placeholder test commands with your BLE tests.

**Python tools**: `ctx.host("iphone.bluetooth.set", {"device": "Lab iPhone", "enabled": False, "wait": True, "timeout_s": 120})`
returns `{"ok": bool, "command": {...}, "error": "...", "error_kind": "..."}`.

**Hardware validation procedure** (run on a real bench before trusting a test setup):

1. Bluetooth initially ON on the iPhone (Settings app).
2. Send Bluetooth OFF → expect `ACKNOWLEDGED`.
3. Verify in the iPhone Settings app that Bluetooth is off.
4. With an independent device (nRF sniffer / second phone / the BLE bench), confirm the iPhone's
   advertising / connections stop.
5. Send Bluetooth ON → `ACKNOWLEDGED` → verify again in Settings and over the air.
6. Repeat ≥ 20 cycles; record latency (metrics panel) and any `NotNow` / timeouts.

## 11. Troubleshooting

| Symptom / error kind | Likely cause | Action |
|---|---|---|
| `auth` | wrong API key or username | re-enter the key (Settings) / check NanoMDM `-api` |
| `unreachable` | DNS, proxy, VPN, TLS certificate | test the URL in a browser; add the corporate CA as *Extra CA bundle* |
| `api` "API not found" | NanoMDM started without `-api` | restart NanoMDM with `-api` |
| `enrollment` | enrollment ID unknown to NanoMDM / device checked out | verify the UDID; re-enroll |
| `apns` / push failed | expired/mismatched push cert, stale push token | check certificate & topic; open the iPhone to trigger a check-in |
| `offline` (timed out, never contacted) | phone off, no network, APNs blocked (ports 5223/443 to `*.push.apple.com`) | wake the phone, check network |
| `NOT_NOW` then `timeout` | device locked/busy (e.g. passcode, Setup Assistant) | unlock the phone; increase timeout |
| `rejected` with `MCMDMErrorDomain` | not supervised, user-channel enrollment, missing AccessRights | supervise, device-channel enroll, AccessRights 2048 + 32 |
| `unsupported` (refused locally) | device reported `IsSupervised = false` | supervise and re-enroll |
| `conflict` | a Bluetooth command for this iPhone is still in flight | wait for the result / timeout |
| Commands always time out, events show *not connected* | relay URL/token wrong, or webhook port blocked | check Events line in the connection card |
| *late result* warning | device executed a command after it timed out | the "Acknowledged" state was updated; re-run the sequence if timing mattered |

Logs: `logs\iphone.jsonl` — one JSON object per line with `command_uuid`, `device`, masked
`enrollment`, `operation`, `trace_id`, `error_kind`.

## 12. Security model

- No secrets in config files, logs, events or the UI; env variables or the OS credential store only.
- HTTPS with certificate verification for NanoMDM and the relay (no "skip verify" option).
- Webhooks require HMAC-SHA256 (`X-Hmac-Signature`); unsigned webhooks are refused unless the
  lab-only `allow_unsigned` option is set explicitly.
- Relay events require a bearer token (constant-time compare); the PC opens no inbound port.
- Enrollment IDs are masked in the UI and logs.
- Every Bluetooth change requires explicit confirmation in the UI; automation calls are traced
  with `trace_id`.
- Enqueue is retried only when the connection failed before reaching NanoMDM; the same
  CommandUUID is reused so a duplicate cannot be executed twice.

## 13. Testing and the simulator

```sh
go test -race ./internal/...          # unit, integration (HTTP mocks), end-to-end with the simulator
go run ./cmd/mdm-sim                  # NanoMDM + 4 virtual iPhones for UI demos
```

Simulated iPhones: supervised (`00008140-000A1B2C3D4E5F60`), NotNow once (`00008130-…`),
unsupervised (`00008120-…`), offline (`00008110-…`). Configure the toolbox with endpoint
`http://127.0.0.1:9700`, events `webhook` on `127.0.0.1:9443`, API key `sim-key`, HMAC key `sim-hmac`.

## 14. Known limitations

- Not yet validated against a real NanoMDM + supervised iPhone (simulator and mocks only).
- NanoMDM has no API to cancel a queued command; a timed-out command may still execute later
  (recorded as *late result*).
- History is stored in JSON files (fine for thousands of commands); SQLite is planned (roadmap M1).
- Metrics are since application start.
- The relay keeps events in memory only; a relay restart loses undelivered events (reported as a gap).
- The `Settings` command is a one-time change; persistent enforcement would need a restriction
  profile, which is out of scope.
