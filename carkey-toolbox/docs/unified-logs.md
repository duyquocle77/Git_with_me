# iPhone / macOS Unified Log viewer

The **iPhone / macOS Unified Log viewer** tool (Tools tab → *iPhone / macOS logs*) parses Apple
Unified Logs offline — on Windows, Linux or macOS — using
[mandiant/macos-UnifiedLogs](https://github.com/mandiant/macos-UnifiedLogs) (Apache-2.0). Typical
use: open the `system_logs.logarchive` from an **iPhone sysdiagnose** and look at what
`bluetoothd`, `nfcd`, `nearbyd` or Wallet did around a test, next to the Bluetooth ON/OFF commands
sent from the 📱 iPhone tab.

## Installing the parser

The library is not on PyPI, so it is built from source at a pinned commit
(`a6f0e410e5c0f48c4ad04d2c52adf816b2bff7ed`; the following upstream commit `3a219f5` breaks the
Python bindings build — re-check before moving the pin).

Requirements: git, Rust (`rustup`; on Windows the MSVC toolchain + Visual Studio Build Tools C++),
Python ≥ 3.11.

```sh
# Linux / macOS — installs into python/.venv if present, else python3 (override with PYTHON=...)
scripts/install-unifiedlogs.sh             # Python bindings (recommended)
scripts/install-unifiedlogs.sh --iterator  # + unifiedlog_iterator binary into python/bin/

# Windows
powershell -ExecutionPolicy Bypass -File scripts\install-unifiedlogs.ps1 [-Iterator]
```

The tool uses, in order: the `macos_unifiedlogs` Python bindings (in-process, streaming), then the
`unifiedlog_iterator` binary from `$CARKEY_UNIFIEDLOG_ITERATOR`, `python/bin/` or `PATH`. Both give
identical results (verified on mandiant's Big Sur test archive: 747,616 entries, ~9 s).

## Getting logs from an iPhone

| Source | How | Use in the tool |
|---|---|---|
| **sysdiagnose** | iPhone: press both volume buttons + side button ~1 s (or Settings → Privacy → Analytics → Analytics Data). Copy the `sysdiagnose_*.tar.gz` to the PC (AirDrop / Finder / Apple Devices app) and extract it | Input = `logarchive`, folder = `…/system_logs.logarchive` |
| **macOS** | `sudo log collect --output system.logarchive` (optionally `--last 1h`) | Input = `logarchive` |
| single file | a `*.tracev3` from `Persist/` / `Special/` / `Signpost/` | Input = `tracev3` (strings/timestamps may be unresolved without the archive) |

For Bluetooth details on iOS, install Apple's **Bluetooth logging profile** (developer.apple.com →
Bug Reporting → Profiles and Logs) before reproducing, then take the sysdiagnose.

## Filtering

- **Preset** — starting points in `python/unifiedlog/presets.json` (Bluetooth/BLE, NFC/SE, UWB/Nearby,
  Wallet, errors only, and *Discover*, a keyword search to find which subsystems/processes matter on
  your iOS version). Add your own presets in `python/unifiedlog/presets.local.json` (same format,
  git-ignored).
- **+ Subsystems / Processes / Categories** — extra selectors (an entry passes if it matches *any*
  selector). Subsystems match by prefix, processes by executable name.
- **Message regex**, **minimum level** (`Debug < Info < Default < Error < Fault`), **signposts**,
  **From / To** (ISO 8601, e.g. `2026-12-12T09:30:00Z`).
- **Merge iPhone MDM commands** — inserts the lifecycle of Bluetooth ON/OFF commands from the 📱 iPhone
  tab (queued, push, device contacted, acknowledged…) as `[carkey-toolbox]` rows, ±30 min around the
  matched time range. Requires the iPhone module; skipped otherwise.

Output: `<archive>_<preset>.csv` and `.jsonl` (time-ordered), plus a summary (levels, top
subsystems/processes, time range). The first *N* lines are shown in the tool.

## Notes and limitations

- Device timestamps are UTC; the MDM command times come from the PC clock — allow for clock offset
  when correlating.
- Large archives (millions of entries) are streamed; only matching entries are kept, up to
  *Max matching entries* (default 100,000) to bound memory.
- Expected upstream warnings (missing UUIDText/DSC, `<Missing message data>`) are documented in
  the upstream `RUNNING.md`.
- Live-system parsing (macOS only) is not exposed in the tool.

License: macos-UnifiedLogs is Apache-2.0 — see [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
