"""Backends producing normalized Unified Log entries (dicts with the library's field names).

1. Python bindings `macos_unifiedlogs` (preferred: in-process, streaming, ~90k entries/s)
2. `unifiedlog_iterator` binary (JSONL on stdout), found via $CARKEY_UNIFIEDLOG_ITERATOR,
   python/bin/, or PATH
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterator

HERE = Path(__file__).resolve().parent


class BackendUnavailable(RuntimeError):
    pass


def find_iterator_binary() -> str | None:
    env = os.environ.get("CARKEY_UNIFIEDLOG_ITERATOR")
    if env and os.path.isfile(env):
        return env
    exe = "unifiedlog_iterator.exe" if os.name == "nt" else "unifiedlog_iterator"
    local = HERE.parent / "bin" / exe
    if local.is_file():
        return str(local)
    return shutil.which(exe)


def available() -> dict[str, Any]:
    """Which backends can be used on this machine."""
    out: dict[str, Any] = {"bindings": False, "iterator": find_iterator_binary()}
    try:
        import macos_unifiedlogs  # noqa: F401
        out["bindings"] = True
    except ImportError:
        pass
    return out


def _ts(v: Any) -> datetime | None:
    if isinstance(v, datetime):
        return v if v.tzinfo else v.replace(tzinfo=timezone.utc)
    if isinstance(v, str) and v:
        s = v.replace("Z", "+00:00")
        if "." in s:  # Python accepts at most 6 fractional digits; the binary emits 9
            head, rest = s.split(".", 1)
            frac = "".join(c for c in rest if c.isdigit())
            tz = rest[len(frac):]
            s = f"{head}.{frac[:6]}{tz}"
        t = datetime.fromisoformat(s)
        return t if t.tzinfo else t.replace(tzinfo=timezone.utc)
    return None


def _normalize(e: dict[str, Any]) -> dict[str, Any]:
    e["timestamp"] = _ts(e.get("timestamp"))
    for k in ("subsystem", "category", "process", "message", "log_type", "event_type"):
        if e.get(k) is None:
            e[k] = ""
    return e


def iter_entries(path: str, mode: str = "logarchive", backend: str = "auto",
                 logarchive: str | None = None, work_dir: str | None = None) -> Iterator[dict[str, Any]]:
    """Yield entries from a .logarchive directory (mode=logarchive) or one tracev3 file (mode=tracev3).
    Stop iterating (break) to stop parsing.

    work_dir: working directory for the unifiedlog_iterator binary, which always writes its parse
    warnings to ./issues.jsonl (keep it out of the application folder)."""
    av = available()
    if backend in ("auto", "bindings") and av["bindings"]:
        import macos_unifiedlogs as mul
        it = mul.parse_logarchive(path) if mode == "logarchive" else mul.parse_tracev3(path, logarchive=logarchive)
        for e in it:
            yield _normalize(e)
        return
    if backend == "bindings":
        raise BackendUnavailable("macos_unifiedlogs bindings are not installed (scripts/install-unifiedlogs)")
    binary = av["iterator"]
    if not binary:
        raise BackendUnavailable(
            "No Unified Log parser found: install the macos_unifiedlogs Python bindings "
            "(scripts/install-unifiedlogs) or put unifiedlog_iterator in python/bin or PATH")
    args = [binary, "--mode", "log-archive" if mode == "logarchive" else "single-file",
            "--input", os.path.abspath(path), "--format", "jsonl"]
    proc = subprocess.Popen(args, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True,
                            encoding="utf-8", errors="replace", bufsize=1 << 16, cwd=work_dir)
    try:
        assert proc.stdout is not None
        for line in proc.stdout:
            line = line.strip()
            if line.startswith("{"):
                yield _normalize(json.loads(line))
    finally:
        if proc.poll() is None:
            proc.kill()
        proc.wait()


def estimate_entries(path: str, mode: str) -> int:
    """Rough entry count from tracev3 sizes (~190 bytes/entry measured on real archives)."""
    p = Path(path)
    files = [p] if mode == "tracev3" else list(p.rglob("*.tracev3"))
    total = sum(f.stat().st_size for f in files if f.is_file())
    return max(1, total // 190)
