"""Decode a Vector .asc CAN log: customer CAN catalogue messages, CAN-TP services and SPI mirror
frames. Definitions live in python/candecode/defs_local/ (customer data, git-ignored) or fall back to
the examples in python/candecode/defs/. Output: <log>_decoded.txt and <log>_decoded.csv.
"""

from __future__ import annotations

import csv
import os
import time
from collections import Counter

from toolkit import tool, Param
from candecode import asc, decoder


def _parse_ids(text: str) -> set[int]:
    ids = set()
    for part in (text or "").replace(";", ",").split(","):
        part = part.strip().rstrip("xX")
        if part:
            ids.add(int(part, 16))
    return ids


@tool(
    name="asc_decoder",
    title="CAN log decoder (.asc)",
    description="Decode a Vector .asc log: CAN catalogue (DBC/JSON) signals, CAN-TP (ISO 15765-2) custom services "
                "incl. APDUs with BER-TLV data, and SPI mirror frames. Writes <log>_decoded.txt / .csv.",
    category="CAN",
    params=[
        Param("asc_file", "file", label="ASC log file", required=True),
        Param("defs_dir", "string", label="Definitions folder", default="",
              help="Empty = python/candecode/defs_local if it exists, else the bundled examples"),
        Param("can", "bool", label="Decode CAN catalogue", default=True),
        Param("cantp", "bool", label="Decode CAN-TP services", default=True),
        Param("spi", "bool", label="Decode SPI mirror", default=True),
        Param("include_unknown", "bool", label="Include unknown frames (raw)", default=False),
        Param("raw_tp_frames", "bool", label="Show raw TP frames + flow control", default=False),
        Param("tlv_tree", "bool", label="Show TLV as indented tree", default=True),
        Param("id_filter", "string", label="Only these CAN IDs", default="", help="Hex, comma separated, e.g. 7E0,7E8,6F0"),
        Param("t_start", "float", label="From time (s)", default=None),
        Param("t_end", "float", label="To time (s)", default=None),
        Param("output_dir", "string", label="Output folder", default="", help="Empty = next to the .asc file"),
        Param("preview_lines", "int", label="Lines shown here", default=300),
    ],
)
def run(ctx, asc_file, defs_dir, can, cantp, spi, include_unknown, raw_tp_frames, tlv_tree, id_filter, t_start, t_end,
        output_dir, preview_lines):
    if not os.path.isfile(asc_file):
        raise FileNotFoundError(asc_file)
    defs = defs_dir.strip() or decoder.default_defs_dir()
    layers = {name for name, on in (("can", can), ("cantp", cantp), ("spi", spi)) if on}
    dec = decoder.Decoder(defs, layers, include_unknown, raw_tp_frames)
    info = dec.summary_defs()
    ctx.log(f"Definitions: {defs}", "sys")
    ctx.log(f"  CAN messages: {info['can_messages']}  |  CAN-TP connections: {', '.join(info['cantp_connections']) or '-'}"
            f"  |  services: {info['services']}  |  SPI mirror IDs: {', '.join(info['spi_mirror_ids']) or '-'}"
            f"  |  TLV tags: {info['tlv_tags']}", "sys")
    if os.path.basename(os.path.normpath(defs)) == "defs":
        ctx.log("Using the bundled EXAMPLE definitions - put the customer catalogue / formats in candecode/defs_local/", "warn")
    for w in info["warnings"]:
        ctx.log(w, "warn")

    ids = _parse_ids(id_filter)
    base = os.path.splitext(os.path.basename(asc_file))[0]
    out_dir = output_dir.strip() or os.path.dirname(os.path.abspath(asc_file))
    os.makedirs(out_dir, exist_ok=True)
    txt_path = os.path.join(out_dir, f"{base}_decoded.txt")
    csv_path = os.path.join(out_dir, f"{base}_decoded.csv")

    size = os.path.getsize(asc_file) or 1
    shown = 0
    layer_counts: Counter = Counter()
    t0 = time.time()
    with open(asc_file, encoding="utf-8", errors="replace") as fin, \
            open(txt_path, "w", encoding="utf-8") as ftxt, \
            open(csv_path, "w", encoding="utf-8", newline="") as fcsv:
        w = csv.writer(fcsv)
        w.writerow(["time", "channel", "layer", "id", "dir", "name", "decoded", "raw"])
        ftxt.write(f"# {asc_file}\n# definitions: {defs}\n")
        header = asc.AscHeader()
        read = [0]

        def counted(f):
            for line in f:
                read[0] += len(line)
                yield line

        for n, item in enumerate(asc.parse(counted(fin), header)):
            if n % 5000 == 0:
                ctx.check_cancel()
                ctx.progress(min(read[0] / size, 0.99), f"{n} frames")
            if t_start is not None and item.t < t_start:
                continue
            if t_end is not None and item.t > t_end:
                break
            if ids and isinstance(item, asc.Frame) and item.id not in ids:
                continue
            for rec in dec.feed(item):
                layer_counts[rec.layer] += 1
                lines = rec.lines() if tlv_tree else [rec.line()]
                ftxt.write("\n".join(lines) + "\n")
                w.writerow(rec.row())
                if shown < preview_lines:
                    bad = "ERROR" in rec.name or rec.layer == "EVT" or "error:" in rec.text.lower() or \
                        ("SW=" in rec.text and "SW=9000" not in rec.text and "SW=61" not in rec.text)
                    level = "error" if bad else "warn" if rec.name == "NegativeResponse" else "info"
                    for i, ln in enumerate(lines):
                        ctx.log(ln, level if i == 0 else "sys")
                    shown += 1
                    if shown == preview_lines:
                        ctx.log(f"… preview limit reached, full output in {txt_path}", "sys")
    ctx.progress(1.0)
    secs = time.time() - t0
    ctx.log(f"Decoded {dec.stats['frames']} frames in {secs:.1f}s -> {txt_path}", "sys")
    return {
        "output_files": [txt_path, csv_path],
        "frames": dec.stats["frames"],
        "records": dict(layer_counts),
        "error_frames": dec.stats["error_frames"],
        "cantp": {**dec.tp.stats},
        "spi_frames": dec.spi.count,
        "top_messages": dict(dec.msg_counts.most_common(25)),
        "unknown_ids": dict(dec.unknown_ids.most_common(25)),
        "definitions": info,
        "asc_base": "dec" if header.base == 10 else "hex",
        "seconds": round(secs, 2),
    }
