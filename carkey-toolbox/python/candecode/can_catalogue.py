"""CAN message catalogue: signal-based (DBC semantics) or byte-layout based messages.

Sources in the definitions folder (all optional, merged):
  * can_catalogue.json  – our JSON format (see defs/README.md)
  * *.dbc               – loaded with `cantools` when it is installed (pip install cantools)

JSON message:
  {"id": "0x123", "ext": false, "channel": null, "name": "BodyStatus",
   "signals": [{"name": "DoorLock", "start": 0, "length": 2, "byte_order": "intel",
                "signed": false, "factor": 1, "offset": 0, "unit": "", "enum": {"0": "UNLOCKED"}}]}
or with "fields": [...] (layout.py) instead of "signals".

Bit numbering follows DBC: intel = start is the LSB; motorola = start is the MSB in the
sawtooth numbering (bit 7 = MSB of byte 0).
"""

from __future__ import annotations

import glob
import json
import os
from typing import Any

from . import layout


def extract(data: bytes, start: int, length: int, byte_order: str, signed: bool) -> int | None:
    nbits = len(data) * 8
    if byte_order.lower() in ("intel", "little", "little_endian"):
        if start + length > nbits:
            return None
        v = (int.from_bytes(data, "little") >> start) & ((1 << length) - 1)
    else:
        msb = (start // 8) * 8 + (7 - start % 8)          # linear position from the first bit
        shift = nbits - msb - length
        if shift < 0:
            return None
        v = (int.from_bytes(data, "big") >> shift) & ((1 << length) - 1)
    if signed and v & (1 << (length - 1)):
        v -= 1 << length
    return v


class Catalogue:
    def __init__(self) -> None:
        self.msgs: dict[tuple[int, bool], list[dict]] = {}
        self.dbcs: list[Any] = []
        self.sources: list[str] = []
        self.warnings: list[str] = []

    def load(self, folder: str) -> "Catalogue":
        path = os.path.join(folder, "can_catalogue.json")
        if os.path.exists(path):
            with open(path, encoding="utf-8") as f:
                cfg = json.load(f)
            for m in cfg.get("messages", []):
                key = (layout.parse_int(m["id"]), bool(m.get("ext", False)))
                for s in m.get("signals", []):
                    s["_enum"] = layout.norm_enum(s.get("enum"))
                    if "factor" in s and "scale" not in s:      # DBC naming
                        s["scale"] = s["factor"]
                self.msgs.setdefault(key, []).append(m)
            self.sources.append(path)
        for dbc in sorted(glob.glob(os.path.join(folder, "*.dbc"))):
            try:
                import cantools  # optional dependency
                self.dbcs.append(cantools.database.load_file(dbc, strict=False))
                self.sources.append(dbc)
            except ImportError:
                self.warnings.append(f"{os.path.basename(dbc)} ignored: pip install cantools to use DBC files")
            except Exception as exc:
                self.warnings.append(f"{os.path.basename(dbc)}: {exc}")
        return self

    def __len__(self) -> int:
        return sum(len(v) for v in self.msgs.values()) + sum(len(d.messages) for d in self.dbcs)

    def decode(self, ch: int, can_id: int, ext: bool, data: bytes) -> tuple[str, str] | None:
        """Returns (message name, decoded text) or None if the frame is not in the catalogue."""
        for m in self.msgs.get((can_id, ext), []):
            if m.get("channel") not in (None, ch):
                continue
            if "fields" in m:
                pairs, _, _ = layout.decode(m["fields"], data, m.get("endian", "big"))
                return m["name"], layout.render(pairs)
            parts = []
            for s in m.get("signals", []):
                v = extract(data, int(s["start"]), int(s["length"]), s.get("byte_order", "intel"), bool(s.get("signed")))
                parts.append(f"{s['name']}={'<n/a>' if v is None else layout.fmt_value(s, v)}")
            return m["name"], " ".join(parts)
        for db in self.dbcs:
            try:
                msg = db.get_message_by_frame_id(can_id)
            except KeyError:
                continue
            if bool(getattr(msg, "is_extended_frame", False)) != ext:
                continue
            try:
                sig = msg.decode(data, decode_choices=True, allow_truncated=True)
            except TypeError:
                sig = msg.decode(data, decode_choices=True)
            except Exception as exc:
                return msg.name, f"<decode error: {exc}>"
            units = {s.name: s.unit for s in msg.signals}
            return msg.name, " ".join(f"{k}={v}{(' ' + units[k]) if units.get(k) else ''}" for k, v in sig.items())
        return None
