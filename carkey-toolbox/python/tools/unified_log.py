"""Apple Unified Log viewer/filter for iPhone sysdiagnose / `log collect` archives (.logarchive)
and single tracev3 files, using mandiant/macos-UnifiedLogs. Optionally merges the iPhone MDM
command timeline from the iPhone tab so Bluetooth ON/OFF can be correlated with device logs.
"""

from __future__ import annotations

import csv
import json
import os
import shutil
import tempfile
import time
from collections import Counter
from datetime import datetime, timezone

from toolkit import tool, Param
from unifiedlog import backend, filters

PRESETS = filters.load_presets()
LEVEL_CHOICES = ["all", "Info", "Default", "Error", "Fault"]


def _basename(p: str) -> str:
    return p.replace("\\", "/").rsplit("/", 1)[-1] if p else ""


@tool(
    name="unified_log",
    title="iPhone / macOS Unified Log viewer",
    description="Parse a .logarchive (sysdiagnose / `log collect`) or a tracev3 file with mandiant/macos-UnifiedLogs, "
                "filter by preset, subsystem, process, level, message and time, and merge the iPhone MDM command timeline.",
    category="iPhone / macOS logs",
    params=[
        Param("mode", "choice", label="Input", default="logarchive", options=["logarchive", "tracev3"]),
        Param("archive", "dir", label=".logarchive folder", default="", show_if={"mode": ["logarchive"]},
              help="From sysdiagnose (system_logs.logarchive) or `sudo log collect`"),
        Param("tracev3", "file", label="tracev3 file", default="", show_if={"mode": ["tracev3"]}),
        Param("preset", "choice", label="Preset", default="Bluetooth / BLE", options=list(PRESETS)),
        Param("subsystem", "string", label="+ Subsystems (prefix)", default="", help="comma separated, e.g. com.apple.bluetooth"),
        Param("process", "string", label="+ Processes", default="", help="comma separated names, e.g. bluetoothd,nearbyd"),
        Param("category", "string", label="+ Categories", default=""),
        Param("message", "string", label="Message regex", default="", help="case-insensitive"),
        Param("min_level", "choice", label="Minimum level", default="all", options=LEVEL_CHOICES),
        Param("signposts", "bool", label="Include signposts", default=False),
        Param("start", "string", label="From (ISO time)", default="", help="e.g. 2026-12-12T09:30:00Z"),
        Param("end", "string", label="To (ISO time)", default=""),
        Param("mark_iphone", "bool", label="Merge iPhone MDM commands", default=True,
              help="Adds Bluetooth ON/OFF command steps from the iPhone tab to the timeline"),
        Param("parser", "choice", label="Parser", default="auto", options=["auto", "bindings", "iterator"]),
        Param("max_matches", "int", label="Max matching entries", default=100000),
        Param("output_dir", "string", label="Output folder", default="", help="Empty = next to the archive"),
        Param("preview_lines", "int", label="Lines shown here", default=300),
    ],
)
def run(ctx, mode, archive, tracev3, preset, subsystem, process, category, message, min_level, signposts,
        start, end, mark_iphone, parser, max_matches, output_dir, preview_lines):
    backend_choice = parser
    src = archive if mode == "logarchive" else tracev3
    if not src or not os.path.exists(src):
        raise FileNotFoundError(f"{'logarchive folder' if mode == 'logarchive' else 'tracev3 file'} not found: {src!r}")
    if mode == "logarchive" and not os.path.isdir(src):
        raise ValueError("select the .logarchive folder itself")
    av = backend.available()
    ctx.log(f"Parsers available: bindings={'yes' if av['bindings'] else 'no'}, unifiedlog_iterator={av['iterator'] or 'no'}", "sys")
    flt = filters.Filter.build(PRESETS.get(preset), subsystem, process, category, message,
                               "" if min_level == "all" else min_level, start, end, include_signposts=signposts)
    ctx.log(f"Preset: {preset} | subsystems={flt.subsystems or '-'} processes={flt.processes or '-'} "
            f"categories={flt.categories or '-'} regex={flt.message.pattern if flt.message else '-'}", "sys")

    base = os.path.splitext(os.path.basename(os.path.normpath(src)))[0]
    out_dir = output_dir.strip() or os.path.dirname(os.path.abspath(os.path.normpath(src)))
    os.makedirs(out_dir, exist_ok=True)
    work = tempfile.mkdtemp(prefix="unifiedlog-")  # unifiedlog_iterator writes ./issues.jsonl
    est = backend.estimate_entries(src, mode)
    rows: list[tuple] = []
    parsed = 0
    truncated = False
    levels, subs, procs = Counter(), Counter(), Counter()
    t0 = time.time()
    for e in backend.iter_entries(src, mode, backend_choice, work_dir=work):
        parsed += 1
        if parsed % 5000 == 0:
            ctx.check_cancel()
            ctx.progress(min(parsed / est, 0.97), f"{parsed:,} parsed · {len(rows):,} matched")
        if not flt.match(e):
            continue
        if len(rows) >= max_matches:
            truncated = True
            continue
        proc = _basename(e["process"])
        rows.append((e["timestamp"], e["log_type"], proc, e.get("pid"), e["subsystem"], e["category"], e["message"]))
        levels[e["log_type"]] += 1
        subs[e["subsystem"] or "-"] += 1
        procs[proc] += 1
    elapsed = time.time() - t0
    issues_file, issues = _collect_issues(work, out_dir, base)
    if issues:
        ctx.log(f"Parser reported {issues:,} warning(s) (missing strings/data are common): {issues_file}", "warn")
    ctx.log(f"Parsed {parsed:,} entries in {elapsed:.1f}s ({parsed / max(elapsed, 1e-6):,.0f}/s); {len(rows):,} matched"
            + (f" (truncated at {max_matches:,})" if truncated else ""), "warn" if truncated else "sys")

    markers = 0
    if mark_iphone and rows:
        markers = _merge_iphone(ctx, rows, flt)

    epoch = datetime.min.replace(tzinfo=timezone.utc)
    rows.sort(key=lambda r: r[0] or epoch)
    tag = "_".join("".join(c if c.isalnum() else " " for c in preset).lower().split())[:30] or "all"
    jsonl = os.path.join(out_dir, f"{base}_{tag}.jsonl")
    csvp = os.path.join(out_dir, f"{base}_{tag}.csv")
    keys = ("timestamp", "log_type", "process", "pid", "subsystem", "category", "message")
    with open(jsonl, "w", encoding="utf-8") as fj, open(csvp, "w", encoding="utf-8", newline="") as fc:
        w = csv.writer(fc)
        w.writerow(keys)
        for r in rows:
            ts = r[0].isoformat() if r[0] else ""
            rec = dict(zip(keys, (ts, *r[1:])))
            fj.write(json.dumps(rec, ensure_ascii=False) + "\n")
            w.writerow((ts, *r[1:]))

    for r in rows[:preview_lines]:
        lvl = "warn" if r[2] == "[carkey-toolbox]" else "error" if r[1] in ("Error", "Fault") else "info"
        ts = r[0].strftime("%H:%M:%S.%f")[:-3] if r[0] else "?"
        msg = " ⏎ ".join(x.strip() for x in r[6].splitlines() if x.strip())  # keep one line per entry
        ctx.log(f"{ts} {r[1][:7]:<7} {r[2][:18]:<18} {r[4][:28]:<28} {msg[:200]}", lvl)
    if len(rows) > preview_lines:
        ctx.log(f"… {len(rows) - preview_lines:,} more lines in {csvp}", "sys")
    ctx.progress(1.0)
    first = next((r[0] for r in rows if r[0]), None)
    last = next((r[0] for r in reversed(rows) if r[0]), None)
    return {
        "output_files": [csvp, jsonl] + ([issues_file] if issues else []),
        "parser_warnings": issues,
        "parsed": parsed, "matched": len(rows) - markers, "truncated": truncated, "iphone_markers": markers,
        "time_range": [first.isoformat() if first else None, last.isoformat() if last else None],
        "levels": dict(levels.most_common()), "top_subsystems": dict(subs.most_common(15)),
        "top_processes": dict(procs.most_common(15)),
        "parser": "bindings" if av["bindings"] and backend_choice != "iterator" else "unifiedlog_iterator",
        "seconds": round(elapsed, 1),
    }


def _collect_issues(work: str, out_dir: str, base: str) -> tuple[str, int]:
    """Move unifiedlog_iterator's issues.jsonl next to the outputs; return (path, warning count)."""
    src = os.path.join(work, "issues.jsonl")
    dst = os.path.join(out_dir, f"{base}_parser_issues.jsonl")
    n = 0
    try:
        if os.path.exists(src):
            with open(src, encoding="utf-8", errors="replace") as fh:
                n = sum(1 for line in fh if line.strip())
            if n:
                shutil.move(src, dst)
    finally:
        shutil.rmtree(work, ignore_errors=True)
    return dst, n


def _merge_iphone(ctx, rows: list[tuple], flt: filters.Filter) -> int:
    """Insert iPhone MDM command transitions (from the desktop app) into the timeline."""
    stamps = [r[0] for r in rows if r[0]]
    lo, hi = flt.start or min(stamps), flt.end or max(stamps)
    try:
        cmds = ctx.host("iphone.history", {"from": lo.isoformat(), "to": hi.isoformat(), "pad_minutes": 30}, timeout=20)
    except Exception as exc:  # not running in the desktop app, or module not configured
        ctx.log(f"iPhone command timeline not merged: {exc}", "sys")
        return 0
    n = 0
    for c in cmds or []:
        op = "Bluetooth " + ("ON" if c.get("bluetooth") else "OFF") if c.get("kind") == "bluetooth.set" else c.get("kind", "")
        for h in c.get("history", []):
            at = filters.parse_time(h.get("at"))
            if at and lo <= at <= hi:
                rows.append((at, "MDM", "[carkey-toolbox]", None, "carkey.iphone.mdm", c.get("device_name", ""),
                             f"{op} → {h.get('state')} (command {c.get('id')}) {h.get('note', '')}".strip()))
                n += 1
    ctx.log(f"Merged {n} iPhone MDM command steps into the timeline", "sys")
    return n
