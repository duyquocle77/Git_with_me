"""Routes every frame of an .asc log through the three decoding layers:

  1. CAN-TP connections (cantp.json)  -> reassembled PDUs -> services or SPI payloads
  2. SPI mirror IDs (spi_mirror.json)  -> SPI frames
  3. CAN catalogue (can_catalogue.json / *.dbc) -> signals

and produces Record objects for the text / CSV output.
"""

from __future__ import annotations

import json
import os
from collections import Counter
from dataclasses import dataclass

from . import apdu, asc, can_catalogue, cantp, layout, services, spi

HERE = os.path.dirname(os.path.abspath(__file__))


def default_defs_dir() -> str:
    local = os.path.join(HERE, "defs_local")          # customer definitions, git-ignored
    return local if os.path.isdir(local) else os.path.join(HERE, "defs")


@dataclass
class Record:
    t: float
    ch: int | None
    layer: str        # CAN | TP | SPI | EVT | RAW
    ident: str        # CAN id or connection name
    dir: str
    name: str
    text: str
    raw: str = ""
    detail: list | None = None      # extra indented lines (e.g. TLV tree)

    def line(self) -> str:
        ch = f"CAN{self.ch}" if self.ch is not None else "    "
        return f"{self.t:12.6f} {ch:<5} {self.layer:<3} {self.dir:<4} {self.ident:<14} {self.name:<28} {self.text}"

    def lines(self) -> list[str]:
        return [self.line()] + [" " * 16 + "│ " + d for d in (self.detail or [])]

    def row(self) -> list:
        return [f"{self.t:.6f}", self.ch if self.ch is not None else "", self.layer, self.ident, self.dir, self.name, self.text, self.raw]


def _load_json(folder: str, name: str) -> dict:
    p = os.path.join(folder, name)
    if not os.path.exists(p):
        return {}
    with open(p, encoding="utf-8") as f:
        return json.load(f)


class Decoder:
    def __init__(self, defs_dir: str, layers: set[str], include_unknown: bool, raw_tp_frames: bool = False):
        self.defs_dir = defs_dir
        self.layers = layers
        self.include_unknown = include_unknown
        self.raw_tp_frames = raw_tp_frames
        self.catalogue = can_catalogue.Catalogue().load(defs_dir)
        self.apdu = apdu.ApduDefs.from_cfg(_load_json(defs_dir, "apdu.json"))
        tp_cfg = _load_json(defs_dir, "cantp.json")
        self.tp = cantp.TpDecoder(cantp.load_connections(tp_cfg))
        self.services = services.ServiceSet(tp_cfg, self.apdu)
        self.spi = spi.SpiDecoder(_load_json(defs_dir, "spi_mirror.json"), self.apdu)
        self.stats: Counter = Counter()
        self.unknown_ids: Counter = Counter()
        self.msg_counts: Counter = Counter()

    def summary_defs(self) -> dict:
        return {"defs_dir": self.defs_dir, "can_messages": len(self.catalogue), "can_sources": self.catalogue.sources,
                "cantp_connections": [c.name for c in self.tp.conns], "services": len(self.services.entries),
                "spi_mirror_ids": [f"0x{k[0]:X}" for k in self.spi.mirror], "tlv_tags": len(self.apdu.tags),
                "warnings": self.catalogue.warnings}

    def feed(self, item: asc.Frame | asc.Event) -> list[Record]:
        if isinstance(item, asc.Event):
            self.stats["events"] += 1
            if item.kind == "error":
                self.stats["error_frames"] += 1
                return [Record(item.t, item.ch, "EVT", "-", "", "ErrorFrame", item.text)]
            return []
        f = item
        self.stats["frames"] += 1
        if f.remote:
            self.stats["remote"] += 1
            return [Record(f.t, f.ch, "RAW", f.id_str, f.dir, "RemoteFrame", "")] if self.include_unknown else []
        raw = f.data.hex(" ").upper()

        # 1. CAN-TP
        m = self.tp.match(f.ch, f.id, f.ext)
        if m and "cantp" in self.layers:
            conn, side = m
            out = []
            if self.raw_tp_frames:
                out.append(Record(f.t, f.ch, "RAW", f.id_str, f.dir, f"{conn.name}/{side}", "", raw))
            for ev in self.tp.feed(f.t, f.ch, conn, side, f.data):
                arrow = {"req": "→", "func": "⇒", "resp": "←"}[side]
                if ev.kind == "pdu":
                    if conn.payload == "spi" and "spi" in self.layers:
                        name, text, detail = self.spi.decode(ev.data, "MOSI" if side != "resp" else "MISO")
                        layer = "SPI"
                    elif conn.payload == "apdu":
                        fn = apdu.decode_response if side == "resp" else apdu.decode_command
                        text, detail = fn(ev.data, self.apdu)
                        name, layer = ("R-APDU" if side == "resp" else "C-APDU"), "TP"
                    else:
                        name, text, detail = self.services.decode(ev.data, side)
                        layer = "TP"
                    self.msg_counts[f"{layer} {name}"] += 1
                    out.append(Record(ev.t, f.ch, layer, conn.name, arrow, name, text, ev.data.hex(" ").upper(), detail))
                elif ev.kind == "fc":
                    self.stats["tp_fc"] += 1
                    if self.raw_tp_frames:
                        out.append(Record(ev.t, f.ch, "TP", conn.name, arrow, "FlowControl", ev.text, raw))
                else:
                    self.stats["tp_errors"] += 1
                    out.append(Record(ev.t, f.ch, "TP", conn.name, arrow, "TP-ERROR", ev.text, raw))
            return out

        # 2. SPI mirror
        sm = self.spi.match(f.ch, f.id, f.ext)
        if sm and "spi" in self.layers:
            name, text, detail = self.spi.decode(f.data, sm.get("direction", ""))
            self.msg_counts[f"SPI {name}"] += 1
            return [Record(f.t, f.ch, "SPI", f.id_str, sm.get("direction", f.dir), name, text, raw, detail)]

        # 3. CAN catalogue
        if "can" in self.layers:
            res = self.catalogue.decode(f.ch, f.id, f.ext, f.data)
            if res:
                self.msg_counts[f"CAN {res[0]}"] += 1
                return [Record(f.t, f.ch, "CAN", f.id_str, f.dir, res[0], res[1], raw)]
        if not (m or sm):
            self.unknown_ids[f.id_str] += 1
        if self.include_unknown:
            return [Record(f.t, f.ch, "RAW", f.id_str, f.dir, "", raw, raw)]
        return []
