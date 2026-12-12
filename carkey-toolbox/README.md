# Car Key Toolbox

A local desktop application for the smart car access (phone key) team. It brings the team's
engineering tools, lab instruments, release pipeline and iPhone control together behind one UI:
Go + [Wails](https://wails.io) for the shell and orchestration, Python for tools and hardware APIs.

> **Status: prototype (M0).** Everything below builds and is covered by automated tests, but the
> hardware-facing parts have only been exercised with mocks and simulators so far — see
> [Validation status](#validation-status). Target architecture and plan:
> [docs/architecture.md](docs/architecture.md) · [docs/roadmap.md](docs/roadmap.md) · [ADRs](docs/adr/README.md).

## Contents

- [Features](#features)
- [Quick start](#quick-start)
- [Architecture](#architecture)
- [Repository layout](#repository-layout)
- [Tabs](#tabs) — [Tools](#-tools) · [Lab Control](#-lab-control) · [CI/CD](#-cicd) · [iPhone](#-iphone)
- [Writing a tool](#writing-a-tool)
- [Configuration and secrets](#configuration-and-secrets)
- [Testing](#testing)
- [Sharing with colleagues](#sharing-with-colleagues)
- [Validation status](#validation-status)
- [Documentation](#documentation)

## Features

| Tab | What it does |
|---|---|
| 🧰 **Tools** | Python tools with auto-generated forms, live log, progress, Stop and result files: CAN `.asc` decoder (DBC, CAN-TP services, APDU/BER-TLV, SPI mirror), iPhone/macOS Unified Log viewer, CRC calculator (AUTOSAR presets, Intel HEX/S-record), APDU/TLV parser, BLE RSSI simulator, templates for wrapping existing scripts |
| 🔌 **Lab Control** | One card per instrument with live status and action buttons: SCPI power supply, Saleae Logic 2, Ellisys sniffer, Android phones over ADB |
| 🏗 **CI/CD** | Local release pipeline for the TI CC2745R10 (fresh CCS workspace → headless import/build of APP + FBL → collect hex/map/out/logs → OEM create & sign → open release folder), with path settings, stage graph and history |
| 📱 **iPhone** | Bluetooth ON/OFF on supervised iPhones through Apple MDM (NanoMDM), with the real device result tracked from queued → APNs push → device contacted → acknowledged / rejected / timed out; usable from pipelines, Python tools and Go |

## Quick start

| Platform | Requirements |
|---|---|
| All | Go ≥ 1.24, Python ≥ 3.10 (≥ 3.11 for the Unified Log tool), `go install github.com/wailsapp/wails/v2/cmd/wails@v2.10.1` |
| Windows | WebView2 runtime (preinstalled on Windows 10/11) |
| macOS | Xcode command line tools |
| Ubuntu 24.04 | `sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev`, build with `-tags webkit2_41` |

```bash
cd carkey-toolbox
python -m venv python/.venv                               # used automatically when present
python/.venv/bin/pip install -r python/requirements.txt   # Windows: python\.venv\Scripts\pip

wails dev        # development mode
wails build      # build/bin/carkey-toolbox(.exe)
```

Optional components:

```bash
scripts/install-unifiedlogs.sh      # Unified Log parser (Windows: scripts\install-unifiedlogs.ps1)
go build ./cmd/mdm-event-relay      # MDM event relay, deployed next to NanoMDM
```

Try everything without hardware:

- **CI/CD** → pipeline *Demo pipeline (simulated, no CCS needed)*
- **Lab Control** → the example config uses a mock power supply
- **iPhone** → run `go run ./cmd/mdm-sim` and configure the tab as described in
  [docs/iphone-mdm/README.md §13](docs/iphone-mdm/README.md#13-testing-and-the-simulator)
- **Tools** → `python/candecode/samples/sample.asc` for the CAN decoder

## Architecture

```
┌──────────────────────────── carkey-toolbox(.exe) ─────────────────────────────┐
│  Frontend (HTML/CSS/JS in the WebView): Tools · Lab · CI/CD · iPhone           │
│        │ Wails bindings (window.go.main.App.*)        ▲ Wails events           │
│        ▼                                              │                        │
│  Go: app.go · lab.go · cicd.go · iphone.go (thin bindings)                     │
│        │                                │                                      │
│        ▼                                ▼                                      │
│  internal/pybridge                internal/iphone (Apple MDM module, pure Go)  │
│  worker process + JSON-RPC        domain · app · mdm/nanomdm · relay · store   │
└────────┬───────────────────────────────────▲──────────────┬────────────────────┘
         │ JSON-RPC 2.0 over stdin/stdout    │ host calls   │ HTTPS
         ▼   (one JSON message per line)     │ (Python→Go)  ▼
  python/worker.py ──────────────────────────┘        NanoMDM ⇄ APNs ⇄ iPhone
    ├── tools/*.py        Tools tab                       │ webhook (HMAC)
    ├── lab/*.py          instrument drivers              ▼
    ├── cicd/pipeline.py  pipeline engine            mdm-event-relay ── long-poll ──▶ app
    ├── candecode/        CAN / CAN-TP / APDU / TLV decoding
    └── unifiedlog/       Unified Log parsing (mandiant/macos-UnifiedLogs)
```

Design choices:

- **Python stays Python.** Existing scripts and Python vendor APIs only need a small wrapper.
- **stdin/stdout instead of HTTP** between Go and Python: no listening ports, no firewall prompts,
  and the worker exits with the app. The worker keeps the original stdout for the protocol, so
  `print()` or subprocess output cannot corrupt it; `print()` in a tool becomes a log line.
- **Host calls** let Python pipelines and tools call Go services (e.g. `iphone.bluetooth.set`), so
  the MDM logic exists only once, in Go.
- **Fault isolation.** A failing tool is reported in red; a crashed worker can be restarted from
  the UI; lab devices each have their own lock and run on a thread pool.
- **Declarative definitions.** CAN catalogues, CAN-TP services, SPI formats, TLV tags, pipelines,
  lab devices and log presets are JSON/DBC files, not code.

## Repository layout

```
carkey-toolbox/
├── main.go, app.go, lab.go, cicd.go, iphone.go   Wails app and bindings
├── internal/pybridge/        Go ⇄ Python worker (JSON-RPC, host calls)
├── internal/iphone/          iPhone controller module (Apple MDM, NanoMDM, relay, simulator)
├── cmd/mdm-event-relay/      relay binary for the MDM server
├── cmd/mdm-sim/              NanoMDM + iPhone simulator (demos, tests)
├── frontend/                 UI (vanilla JS, no build step)
├── python/
│   ├── worker.py, toolkit.py Python worker and tool SDK
│   ├── tools/                Tools tab
│   ├── lab/                  Lab Control drivers + lab_config.example.json
│   ├── cicd/                 pipeline engine + cicd_config.example.json + demo tools
│   ├── candecode/            CAN log decoder library, example definitions, sample log
│   └── unifiedlog/           Unified Log backends, filters, presets
├── scripts/                  install-unifiedlogs.sh / .ps1
└── docs/                     architecture, roadmap, ADRs, iPhone MDM guide, Unified Log guide
```

## Tabs

### 🧰 Tools

| Tool | Purpose | Details |
|---|---|---|
| **CAN log decoder (.asc)** | Decodes Vector `.asc` logs (classic CAN + CAN FD) in layers: CAN catalogue (DBC via `cantools`, or JSON), CAN-TP (ISO 15765-2) connections carrying custom services, APDUs with BER-TLV data, SPI mirror frames. Writes `<log>_decoded.txt` / `.csv` | [python/candecode/defs/README.md](python/candecode/defs/README.md) |
| **iPhone / macOS Unified Log viewer** | Parses iPhone sysdiagnose / macOS `.logarchive` files with [mandiant/macos-UnifiedLogs](https://github.com/mandiant/macos-UnifiedLogs), filters by preset (Bluetooth, NFC/SE, UWB, Wallet, …), subsystem, process, level, message and time, and merges the iPhone MDM command timeline | [docs/unified-logs.md](docs/unified-logs.md) |
| **CRC calculator** | CRC-8/16/32/64 with AUTOSAR and common presets (self-checked against catalogue check values) or custom parameters; hex / text / binary / Intel HEX / S-record input with address range and gap fill | — |
| **APDU / TLV parser** | ISO 7816-4 command/response and BER-TLV decoding with the same tag dictionaries as the CAN decoder | — |
| **BLE RSSI approach simulator** | Example: distance/zone estimation from simulated RSSI | — |
| **Hello / Run existing script** | Templates for new tools and for wrapping existing CLIs | — |

Customer data (DBC files, CAN-TP services, SPI formats, TLV tags) goes in
`python/candecode/defs_local/`, which is git-ignored.

### 🔌 Lab Control

Devices are configured per lab PC in `python/lab/lab_config.json` (copy `lab_config.example.json`).
The UI is generated from the drivers' `@action` metadata.

| Driver | Controls | Needs |
|---|---|---|
| `power_supply` | output ON/OFF, power cycle, V/I setpoint, live readback | SCPI over `tcp` / `serial` / `visa` (presets `scpi`, `rigol_dp800`, `keysight_e36300`) or `mock` |
| `saleae_logic` | connect, start / stop & save, timed capture, CSV export | Logic 2 with automation enabled, `logic2-automation` |
| `ellisys` | start / stop recording, save trace | configured commands, or `mock` |
| `android_adb` | screen, screenshot, BT / NFC / airplane, BT snoop log, logcat, apps, reboot, `adb shell` | Android platform-tools |

New instrument: one class in `python/lab/` (see `base.py`), registered in `manager.py`.

### 🏗 CI/CD

Runs pipelines defined in `python/cicd/cicd_config.json` (copy the example). On Windows every
command runs through `cmd.exe`. The default pipeline `cc2745_release` (CC2745R10, SimpleLink Low
Power F3 SDK 9.20.00.21, CCS 20.2) performs:

1. create a fresh CCS workspace;
2. headless import of the FBL and APP projects (`ccs-server-cli.bat … com.ti.ccs.apps.importProject`);
3. headless builds (`com.ti.ccs.apps.buildProject`);
4. optionally `tiarmhex` to produce `.hex` files;
5. collect `.hex/.map/.out` into `<RELEASE_ROOT>/<VERSION>_<CONFIG>_<TIMESTAMP>/{APP,FBL}` with logs;
6. run the OEM create & sign tool (`SIGNED/*.bin`) and open the release folder.

A step fails on a non-zero exit code, on output matching its `fail_patterns`, or when an
`expect_files` output was not recreated (catches builds that exit 0 despite errors). Paths are
edited in the **Paths** panel and saved per machine. Other examples: `demo` (simulated) and
`iphone_ble_cycle` (iPhone Bluetooth OFF → BLE test → ON → BLE test).

> The CCS workspace used by the pipeline must not be open in the CCS IDE at the same time.

### 📱 iPhone

Controls the Bluetooth setting of supervised iPhones through Apple's MDM `Settings` command (payload
per `apple/device-management`), sent via NanoMDM. Results come back through NanoMDM webhooks, usually
via `mdm-event-relay`, so the engineering PC needs no inbound port. The UI separates *last requested*
from *acknowledged by iPhone* and never shows a requested state as confirmed.

Requirements: NanoMDM with APNs and SCEP, a supervised iPhone with device-channel enrollment, and
AccessRights including 2048 + 32. Full guide:
[docs/iphone-mdm/README.md](docs/iphone-mdm/README.md).

Automation:

- **Go:** `Service.Bluetooth().Disable(ctx, id)`
- **Pipelines:** step `{"type": "iphone_bluetooth", "device": "…", "state": "off"}`
- **Python tools:** `ctx.host("iphone.bluetooth.set", {...})`

## Writing a tool

Create `python/tools/<name>.py` (copy `hello.py`), then click **⟳ Reload tools**. No rebuild is needed.

```python
from toolkit import tool, Param

@tool(name="uwb_ranging_log", title="UWB ranging log analyzer", category="UWB",
      description="Read a UWB log and compute distance statistics",
      params=[Param("log_file", "file", label="Log file", required=True),
              Param("max_m", "float", label="Threshold (m)", default=3.0)])
def run(ctx, log_file, max_m):
    for i, line in enumerate(open(log_file)):
        ctx.check_cancel()            # Stop button
        ctx.progress(i / total)       # 0..1
    ctx.log("done")                   # or print(...)
    return {"output_files": [...], "count": 42}   # output_files get "open" buttons
```

- **Parameter types:** `string`, `int`, `float`, `bool`, `choice` (`options=[…]`), `file`, `dir`
  (with pickers).
- **Conditional fields:** `show_if={"other": ["value"]}`.
- **`ctx` API:** `ctx.log()`, `ctx.progress()`, `ctx.check_cancel()`, `ctx.sleep()`, and
  `ctx.host(method, params)` to call Go services.
- **Wrapping an existing CLI:** see `tools/legacy_script.py`.
- **Tools outside the repo:** set `CARKEY_TOOLS_PATH` (`:`-separated; `;` on Windows).

## Configuration and secrets

| File | Purpose | In git |
|---|---|---|
| `python/lab/lab_config.json` | lab instruments | no (example committed) |
| `python/cicd/cicd_config.json` | pipeline definitions | no (example committed) |
| `python/cicd/cicd_settings.json` | per-machine paths from the CI/CD Paths panel | no |
| `python/candecode/defs_local/` | customer CAN/CAN-TP/SPI/TLV definitions | no |
| `python/unifiedlog/presets.local.json` | own Unified Log presets | no |
| `<user config dir>/carkey-toolbox/iphone/` | iPhone module config, devices, command history, `logs/iphone.jsonl` | — |

Secrets (NanoMDM API key, relay token, webhook HMAC key) are stored in the OS credential store
(Windows Credential Manager / macOS Keychain / Secret Service) or read from environment variables.
They are never kept in config files, logs or the UI.

| Variable | Meaning |
|---|---|
| `CARKEY_PYTHON` | Python interpreter (default: `python/.venv`, then `python3` / `python` / `py`) |
| `CARKEY_PYTHON_DIR` | folder containing `worker.py` (default: next to the executable, or `./python`) |
| `CARKEY_TOOLS_PATH` | extra tool folders |
| `CARKEY_LAB_CONFIG`, `CARKEY_CICD_CONFIG`, `CARKEY_CICD_SETTINGS` | alternative lab config / pipeline config / CI/CD path settings files |
| `CARKEY_DATA_DIR` | base folder for iPhone module data |
| `CARKEY_UNIFIEDLOG_ITERATOR` | `unifiedlog_iterator` binary (fallback Unified Log parser) |
| `NANOMDM_API_KEY`, `MDM_RELAY_TOKEN`, `NANOMDM_WEBHOOK_HMAC_KEY` | iPhone module secrets (override the credential store) |

## Testing

```bash
go test -race ./...                                   # Go: bridge, iPhone module (unit, HTTP integration, end-to-end with simulator)
cd python
python -m unittest candecode.test_decoder             # CAN / CAN-TP / APDU / TLV / DBC decoding
python -m unittest unifiedlog.test_unifiedlog         # Unified Log filters and backends
# real-archive test: install the parser and set CARKEY_UL_TESTDATA to mandiant's extracted test_data
```

The suite currently has 47 Go tests and 14 Python tests.

<details>
<summary>Go ⇄ Python protocol reference</summary>

JSON-RPC 2.0, one message per line over the worker's stdin/stdout.

- **Go → Python:**
  - tools: `ping`, `list_tools`, `reload_tools`, `run_tool {run_id, tool, params}`, `cancel {run_id}`;
  - lab: `lab_list`, `lab_reload`, `lab_status {ids}`, `lab_action {device, action, params}`;
  - CI/CD: `cicd_list`, `cicd_run {run_id, pipeline, params, skip, settings}`, `cicd_preview`,
    `cicd_save_settings`;
  - tests: `selftest_host`.
- **Python → Go notifications:** `run.log`, `run.progress`, `run.finished`, `worker.log`,
  `lab.log`, `cicd.info`, `cicd.step`. Go forwards them as Wails events and adds `run.started`,
  `worker.status`, plus `iphone.*` events from the iPhone module.
- **Python → Go host calls (requests):** `iphone.bluetooth.set`, `iphone.device.status`,
  `iphone.command.get`, `iphone.history`.

</details>

## Sharing with colleagues

Today: share `carkey-toolbox(.exe)` together with the `python/` folder. Colleagues install Python and
`pip install -r python/requirements.txt`. Embedding Python and building a signed installer are
planned for M1 ([ADR-0006](docs/adr/0006-python-packaging.md)).

## Validation status

| Area | Verified with | Not yet verified |
|---|---|---|
| CAN decoder | unit tests, sample log, ~32 MB synthetic log, example DBC | customer DBC / CAN-TP services / SPI format, real CANoe logs |
| Unified Log viewer | mandiant's macOS test archives (bindings and iterator give identical results) | iPhone sysdiagnose archives; Windows install script |
| CI/CD | demo pipeline with simulated build/sign tools | CCS 20.2 headless commands on Windows, OEM sign tool |
| Lab Control | mock power supply, fake `adb` | real PSU, Saleae, Ellisys, Pixel |
| iPhone | unit and HTTP integration tests, end-to-end with the NanoMDM / iPhone simulator | real NanoMDM and a supervised iPhone |

## Documentation

- [Target architecture](docs/architecture.md) · [Roadmap](docs/roadmap.md) · [ADRs](docs/adr/README.md)
- [iPhone Controller: setup, enrollment, troubleshooting](docs/iphone-mdm/README.md)
- [Unified Log viewer](docs/unified-logs.md)
- [CAN decoder definitions](python/candecode/defs/README.md)
- [Third-party notices](THIRD_PARTY_NOTICES.md)
