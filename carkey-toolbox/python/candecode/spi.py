"""SPI mirror decoding: SPI transfers mirrored onto CAN (one CAN frame = one SPI frame) or carried
in CAN-TP PDUs (connection with "payload": "spi").

spi_mirror.json:
  {"mirror": [{"id": "0x6F0", "ext": false, "channel": null, "direction": "MOSI"},
              {"id": "0x6F1", "direction": "MISO"}],
   "endian": "big",
   "header": [{"name": "cmd", "type": "u8", "hex": true}, {"name": "len", "type": "u8"}],
   "dispatch": "cmd",                 # header field selecting the message type
   "length_field": "len",             # optional: payload length after the header
   "messages": {"0x01": {"name": "GetStatus", "fields": [...]},
                "0x81": {"name": "StatusResponse", "fields": [...]}},
   "direction_messages": {"MISO": {...}}   # optional: separate tables per direction
  }
"""

from __future__ import annotations

from . import layout


class SpiDecoder:
    def __init__(self, cfg: dict, apdu_defs=None):
        self.apdu = apdu_defs
        self.cfg = cfg
        self.endian = cfg.get("endian", "big")
        self.mirror: dict[tuple[int, bool], list[dict]] = {}
        for m in cfg.get("mirror", []):
            self.mirror.setdefault((layout.parse_int(m["id"]), bool(m.get("ext", False))), []).append(m)
        self.tables = {"*": {layout.parse_int(k): v for k, v in cfg.get("messages", {}).items()}}
        for d, msgs in cfg.get("direction_messages", {}).items():
            self.tables[d.upper()] = {layout.parse_int(k): v for k, v in msgs.items()}
        self.count = 0

    def match(self, ch: int, can_id: int, ext: bool) -> dict | None:
        for m in self.mirror.get((can_id, ext), []):
            if m.get("channel") in (None, ch):
                return m
        return None

    def decode(self, data: bytes, direction: str = "") -> tuple[str, str, list[str]]:
        self.count += 1
        header = self.cfg.get("header", [])
        detail: list[str] = []
        ctx = {"dir": "resp" if direction.upper() in ("MISO", "RESP") else "req", "apdu": self.apdu, "detail": detail}
        try:
            hpairs, hvals, pos = layout.decode(header, data, self.endian, ctx=ctx)
        except layout.LayoutError as exc:
            return "SPI", f"<header layout error: {exc}>", []
        end = len(data)
        lf = self.cfg.get("length_field")
        if lf and lf in hvals:
            end = min(len(data), pos + hvals[lf])
        key = hvals.get(self.cfg.get("dispatch", ""))
        table = self.tables.get(direction.upper(), self.tables["*"])
        msg = table.get(key) if key is not None else None
        if msg is None and table is not self.tables["*"]:
            msg = self.tables["*"].get(key)
        txt = layout.render(hpairs)
        if msg is None:
            name = f"SPI cmd {('0x%02X' % key) if key is not None else '?'}"
            body = data[pos:end]
            return name, (txt + (" | " + body.hex(" ").upper() if body else "")).strip(), []
        try:
            pairs, _, used = layout.decode(msg.get("fields", []), data[:end], msg.get("endian", self.endian),
                                           start=pos, ctx=ctx)
        except layout.LayoutError as exc:
            return msg["name"], f"<layout error: {exc}>", []
        txt = (txt + " | " + layout.render(pairs)).strip(" |")
        if used < end:
            txt += f" +{end - used}B: {data[used:end].hex(' ').upper()}"
        if end < len(data) and any(data[end:]):
            txt += f" (pad {len(data) - end}B)"
        return msg["name"], txt, detail
