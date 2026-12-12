"""ISO 7816-4 APDUs and TLV (BER or simple fixed-size) decoding with configurable dictionaries.

apdu.json (definitions folder):
  {"tlv_tags": {"6F": "FCI template",
                "84": {"name": "DF name", "type": "aid"},
                "5F20": {"name": "Label", "type": "ascii"},
                "C1": {"name": "Counter", "type": "uint"},
                "C2": {"name": "Mode", "type": "enum", "enum": {"1": "OWNER"}},
                "E0": {"name": "Container", "type": "tlv"}},      # force nested parse of a primitive tag
   "ins": {"80": "AUTH0"},             # extra / proprietary INS names (key: INS or "CLA:INS")
   "sw":  {"6A88": "Referenced data not found"},
   "aid": {"A000000809434343444B417631": "Digital Key applet"}}

Value types per tag: hex (default), ascii, uint, aid, enum, tlv.
"""

from __future__ import annotations

from dataclasses import dataclass, field

ISO_INS = {
    0x0E: "ERASE BINARY", 0x20: "VERIFY", 0x22: "MANAGE SECURITY ENVIRONMENT", 0x24: "CHANGE REFERENCE DATA",
    0x2A: "PERFORM SECURITY OPERATION", 0x44: "ACTIVATE FILE", 0x46: "GENERATE ASYMMETRIC KEY PAIR",
    0x70: "MANAGE CHANNEL", 0x82: "EXTERNAL AUTHENTICATE", 0x84: "GET CHALLENGE", 0x86: "GENERAL AUTHENTICATE",
    0x87: "GENERAL AUTHENTICATE", 0x88: "INTERNAL AUTHENTICATE", 0xA4: "SELECT", 0xB0: "READ BINARY",
    0xB1: "READ BINARY", 0xB2: "READ RECORD", 0xC0: "GET RESPONSE", 0xCA: "GET DATA", 0xCB: "GET DATA",
    0xD6: "UPDATE BINARY", 0xDA: "PUT DATA", 0xDB: "PUT DATA", 0xDC: "UPDATE RECORD", 0xE2: "APPEND RECORD",
}

SW = {
    0x9000: "OK", 0x6200: "Warning: no information", 0x6281: "Warning: data may be corrupted",
    0x6282: "Warning: end of file reached", 0x6283: "Warning: selected file deactivated", 0x6300: "Verification failed",
    0x6581: "Memory failure", 0x6700: "Wrong length", 0x6881: "Logical channel not supported",
    0x6882: "Secure messaging not supported", 0x6982: "Security status not satisfied",
    0x6983: "Authentication method blocked", 0x6984: "Reference data not usable", 0x6985: "Conditions of use not satisfied",
    0x6986: "Command not allowed", 0x6987: "Expected SM data objects missing", 0x6988: "Incorrect SM data objects",
    0x6A80: "Incorrect data", 0x6A81: "Function not supported", 0x6A82: "File or application not found",
    0x6A84: "Not enough memory", 0x6A86: "Incorrect P1-P2", 0x6A88: "Referenced data not found",
    0x6B00: "Wrong P1-P2", 0x6D00: "INS not supported", 0x6E00: "CLA not supported", 0x6F00: "No precise diagnosis",
}


def _hexkey(k) -> str:
    return str(k).upper().replace("0X", "").replace(" ", "")


@dataclass
class ApduDefs:
    tags: dict[str, dict] = field(default_factory=dict)
    ins: dict[str, str] = field(default_factory=dict)
    sw: dict[int, str] = field(default_factory=dict)
    aid: dict[str, str] = field(default_factory=dict)

    @classmethod
    def from_cfg(cls, cfg: dict | None) -> "ApduDefs":
        cfg = cfg or {}
        tags = {}
        for k, v in cfg.get("tlv_tags", {}).items():
            tags[_hexkey(k)] = {"name": v} if isinstance(v, str) else dict(v)
        return cls(tags=tags,
                   ins={_hexkey(k): v for k, v in cfg.get("ins", {}).items()},
                   sw={int(_hexkey(k), 16): v for k, v in cfg.get("sw", {}).items()},
                   aid={_hexkey(k): v for k, v in cfg.get("aid", {}).items()})

    def ins_name(self, cla: int, ins: int) -> str:
        return (self.ins.get(f"{cla:02X}:{ins:02X}") or self.ins.get(f"{ins:02X}")
                or ISO_INS.get(ins) or f"INS {ins:02X}")

    def sw_text(self, sw: int) -> str:
        if sw in self.sw:
            return self.sw[sw]
        if sw in SW:
            return SW[sw]
        hi, lo = sw >> 8, sw & 0xFF
        if hi == 0x61:
            return f"OK, {lo} more bytes available"
        if hi == 0x6C:
            return f"Wrong Le, exact length {lo}"
        if hi == 0x63 and lo & 0xF0 == 0xC0:
            return f"Verification failed, {lo & 0x0F} tries left"
        return "?"


# ---------------------------------------------------------------------------
# TLV
# ---------------------------------------------------------------------------
@dataclass
class Tlv:
    tag: str
    value: bytes
    children: list["Tlv"] | None = None   # parsed nested TLV (constructed tags)
    error: str = ""


class TlvError(Exception):
    pass


def parse_ber(data: bytes) -> list[Tlv]:
    out: list[Tlv] = []
    i = 0
    while i < len(data):
        if data[i] in (0x00, 0xFF):            # inter-object padding (ISO 7816-4)
            i += 1
            continue
        t0 = i
        first = data[i]
        i += 1
        if first & 0x1F == 0x1F:
            while i < len(data) and data[i] & 0x80:
                i += 1
            i += 1
        if i > len(data):
            raise TlvError(f"truncated tag at offset {t0}")
        tag = data[t0:i].hex().upper()
        if i >= len(data):
            raise TlvError(f"tag {tag}: missing length")
        ln = data[i]
        i += 1
        if ln == 0x80:
            raise TlvError(f"tag {tag}: indefinite length not supported")
        if ln > 0x80:
            n = ln & 0x7F
            if n > 4 or i + n > len(data):
                raise TlvError(f"tag {tag}: bad long-form length")
            ln = int.from_bytes(data[i:i + n], "big")
            i += n
        if i + ln > len(data):
            raise TlvError(f"tag {tag}: length {ln} exceeds remaining {len(data) - i} bytes")
        value = data[i:i + ln]
        i += ln
        node = Tlv(tag, value)
        if first & 0x20:                       # constructed
            try:
                node.children = parse_ber(value)
            except TlvError as exc:
                node.error = str(exc)
        out.append(node)
    return out


def parse_simple(data: bytes, tag_size: int = 1, len_size: int = 1, endian: str = "big") -> list[Tlv]:
    out, i = [], 0
    while i < len(data):
        if i + tag_size + len_size > len(data):
            raise TlvError(f"truncated header at offset {i}")
        tag = data[i:i + tag_size].hex().upper()
        ln = int.from_bytes(data[i + tag_size:i + tag_size + len_size], endian)
        i += tag_size + len_size
        if i + ln > len(data):
            raise TlvError(f"tag {tag}: length {ln} exceeds remaining {len(data) - i} bytes")
        out.append(Tlv(tag, data[i:i + ln]))
        i += ln
    return out


def _value_text(node: Tlv, spec: dict, defs: ApduDefs) -> str:
    v = node.value
    typ = spec.get("type", "hex")
    if typ == "ascii":
        return repr(v.decode("ascii", "replace"))
    if typ == "uint":
        return str(int.from_bytes(v, "big")) if v else "0"
    if typ == "enum":
        n = int.from_bytes(v, "big") if v else 0
        enum = {int(str(k), 0): x for k, x in spec.get("enum", {}).items()}
        return f"{enum.get(n, '?')}({n})"
    if typ == "aid":
        name = defs.aid.get(v.hex().upper())
        return v.hex().upper() + (f" ({name})" if name else "")
    return v.hex(" ").upper() if v else "-"


def _expand(nodes: list[Tlv], defs: ApduDefs) -> None:
    """Parse primitive tags declared as type tlv."""
    for n in nodes:
        spec = defs.tags.get(n.tag, {})
        if n.children is None and spec.get("type") == "tlv":
            try:
                n.children = parse_ber(n.value)
            except TlvError as exc:
                n.error = str(exc)
        if n.children:
            _expand(n.children, defs)


def tlv_inline(nodes: list[Tlv], defs: ApduDefs) -> str:
    parts = []
    for n in nodes:
        spec = defs.tags.get(n.tag, {})
        label = n.tag + (f"({spec['name']})" if spec.get("name") else "")
        if n.children is not None:
            inner = tlv_inline(n.children, defs)
            parts.append(f"{label}[{inner}{' !' + n.error if n.error else ''}]")
        else:
            parts.append(f"{label}={_value_text(n, spec, defs)}")
    return ", ".join(parts)


def tlv_tree(nodes: list[Tlv], defs: ApduDefs, indent: int = 0) -> list[str]:
    lines = []
    for n in nodes:
        spec = defs.tags.get(n.tag, {})
        name = f" {spec['name']}" if spec.get("name") else ""
        pad = "  " * indent
        if n.children is not None:
            lines.append(f"{pad}{n.tag}{name} [{len(n.value)}]")
            lines += tlv_tree(n.children, defs, indent + 1)
            if n.error:
                lines.append(f"{pad}  ! {n.error}")
        else:
            lines.append(f"{pad}{n.tag}{name} [{len(n.value)}] = {_value_text(n, spec, defs)}")
    return lines


def decode_tlv(data: bytes, defs: ApduDefs, fmt: str = "ber", tag_size: int = 1, len_size: int = 1,
               endian: str = "big") -> tuple[str, list[str]]:
    """Returns (inline text, tree lines)."""
    if not data:
        return "-", []
    try:
        nodes = parse_ber(data) if fmt == "ber" else parse_simple(data, tag_size, len_size, endian)
    except TlvError as exc:
        return f"<TLV error: {exc}> {data.hex(' ').upper()}", []
    _expand(nodes, defs)
    return tlv_inline(nodes, defs), tlv_tree(nodes, defs)


# ---------------------------------------------------------------------------
# APDU
# ---------------------------------------------------------------------------
def split_command(b: bytes) -> dict:
    if len(b) < 4:
        raise ValueError("APDU command needs at least 4 bytes (CLA INS P1 P2)")
    cla, ins, p1, p2 = b[:4]
    body = b[4:]
    r = {"cla": cla, "ins": ins, "p1": p1, "p2": p2, "data": b"", "lc": None, "le": None, "extended": False}
    if not body:
        return r
    if len(body) == 1:
        r["le"] = body[0] or 256
    elif body[0] == 0 and len(body) >= 3:                       # extended length
        r["extended"] = True
        if len(body) == 3:
            r["le"] = int.from_bytes(body[1:3], "big") or 65536
        else:
            lc = int.from_bytes(body[1:3], "big")
            r["lc"], r["data"] = lc, body[3:3 + lc]
            if len(body) == 3 + lc + 2:
                r["le"] = int.from_bytes(body[-2:], "big") or 65536
            elif len(body) != 3 + lc:
                raise ValueError(f"extended APDU length mismatch (Lc={lc}, body={len(body)})")
    else:
        lc = body[0]
        r["lc"], r["data"] = lc, body[1:1 + lc]
        if len(body) == 1 + lc + 1:
            r["le"] = body[-1] or 256
        elif len(body) != 1 + lc:
            raise ValueError(f"APDU length mismatch (Lc={lc}, body={len(body)})")
    return r


def decode_command(b: bytes, defs: ApduDefs, tlv: bool = True) -> tuple[str, list[str]]:
    try:
        c = split_command(b)
    except ValueError as exc:
        return f"<APDU error: {exc}> {b.hex(' ').upper()}", []
    name = defs.ins_name(c["cla"], c["ins"])
    chan = c["cla"] & 0x03
    sm = (c["cla"] >> 2) & 0x03
    head = (f"{name} CLA={c['cla']:02X}{' prop' if c['cla'] & 0x80 else ''}{f' ch{chan}' if chan else ''}"
            f"{' SM' if sm else ''} P1={c['p1']:02X} P2={c['p2']:02X}")
    detail: list[str] = []
    data = c["data"]
    if data:
        head += f" Lc={c['lc']}"
        if c["ins"] == 0xA4 and c["p1"] == 0x04:              # SELECT by AID: raw AID
            aid = data.hex().upper()
            head += f" AID={aid}" + (f" ({defs.aid[aid]})" if aid in defs.aid else "")
        elif tlv:
            inline, detail = decode_tlv(data, defs)
            head += f" data: {inline}"
        else:
            head += f" data={data.hex(' ').upper()}"
    if c["le"] is not None:
        head += f" Le={c['le']}"
    return head, detail


def decode_response(b: bytes, defs: ApduDefs, tlv: bool = True) -> tuple[str, list[str]]:
    if len(b) < 2:
        return f"<APDU response too short> {b.hex(' ').upper()}", []
    sw = int.from_bytes(b[-2:], "big")
    data = b[:-2]
    head = f"SW={sw:04X}({defs.sw_text(sw)})"
    detail: list[str] = []
    if data:
        if tlv:
            inline, detail = decode_tlv(data, defs)
            head += f" data: {inline}"
        else:
            head += f" data={data.hex(' ').upper()}"
    return head, detail
