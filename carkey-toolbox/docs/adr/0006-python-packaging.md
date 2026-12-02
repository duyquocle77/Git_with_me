# ADR-0006: Packaging and distribution

- Status: **Proposed**
- Date: 2026-12-02

## Context

Colleagues must install the toolbox on corporate Windows PCs without installing Python, without
admin rights where possible, and without antivirus blocking it. Packaging risk is highest at the
end of a project, so it is addressed in **M1**, not M5.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| Require system Python + `pip install -r` (prototype) | trivial | version drift, needs IT/admin, not one-click |
| PyInstaller per worker | single exe per worker | frequent AV false positives, slow start (self-extracting), one bundle per worker |
| **Embedded CPython (python-build-standalone) + pre-installed wheels** | real interpreter, fast start, one runtime for all workers, no admin | larger install (~60–120 MB), we maintain the build step |

## Decision

- Ship **python-build-standalone 3.12** inside the app folder, with wheels installed per worker group
  into separate `site-packages` (`hw`, `tools`, `analysis`) so heavy packages (NumPy/Pandas) load only
  where needed.
- Vendor SDKs that require their own installer (Saleae Logic 2, CCS, UniFlash, Ellisys software,
  Android platform-tools) are **prerequisites**, detected and reported by the app (paths in Settings).
- Per-user installer (no admin) + portable zip; **code-sign** the installer and executables.
- Auto-update channel in M5 (internal share or release page).
- Customer definitions (`defs_local/`) and per-machine settings live in the user profile, never inside
  the install folder (upgrades must not overwrite them).

## Consequences

- One reproducible build in CI produces the installer for every release.
- An M1 exit criterion: installed and running on ≥2 colleague PCs with corporate AV enabled.

## Open questions

1. Code-signing certificate: available from IT? Which process?
2. Distribution channel: network share, internal artifact server or GitHub releases?

## Review notes

_(add comments here)_
