"""Byte-layout decoding shared by CAN-TP services, SPI frames and byte-oriented CAN messages.

A layout is a list of fields, decoded in order from a byte buffer:

    {"name": "DID",    "type": "u16", "hex": true, "enum": {"0xF190": "VIN"}}
    {"name": "temp",   "type": "i8",  "scale": 0.5, "offset": -40, "unit": "°C"}
    {"name": "flags",  "type": "u8",  "bits": {"locked": "0", "mode": "4-5"}}
    {"name": "len",    "type": "u8"}
    {"name": "blob",   "type": "bytes", "len": "len"}       # length taken from an earlier field
    {"name": "name",   "type": "ascii", "len": 8}
    {"name": "tail",   "type": "rest"}                       # remaining bytes as hex
    {"name": "crc",    "type": "u16", "endian": "little", "optional": true}

Integer types: u8 i8 u16 i16 u24 i24 u32 i32 u64 i64 (endianness from the field, else the layout
default). Other types: bytes / hex (needs len), ascii (len), ascii_rest, rest, skip (len).

Structured types (take "len" or, without it, the rest of the buffer):
    {"name": "apdu", "type": "apdu"}                 # command on requests, response (data+SW) on responses
    {"name": "cmd",  "type": "apdu_cmd"} / {"type": "apdu_resp"}
    {"name": "data", "type": "tlv"}                  # BER-TLV
    {"name": "data", "type": "tlv", "format": "simple", "tag_size": 1, "len_size": 2}
Tag / INS / SW / AID names come from apdu.json. Nested TLV trees are added as detail lines.
"""

from __future__ import annotations

from typing import Any

INT_TYPES = {"u8": (1, False), "i8": (1, True), "u16": (2, False), "i16": (2, True), "u24": (3, False),
             "i24": (3, True), "u32": (4, False), "i32": (4, True), "u64": (8, False), "i64": (8, True)}


class LayoutError(Exception):
    pass


def parse_int(v: Any) -> int:
    if isinstance(v, int):
        return v
    return int(str(v).strip().replace(" ", ""), 0)


def parse_hex_bytes(s: str) -> bytes:
    s = str(s).replace("0x", "").replace("0X", "")
    for ch in " ,:-_":
        s = s.replace(ch, "")
    return bytes.fromhex(s)


def norm_enum(enum: dict | None) -> dict[int, str]:
    return {parse_int(k): v for k, v in (enum or {}).items()}


def _bit_range(spec: Any) -> tuple[int, int]:
    s = str(spec)
    if "-" in s:
        a, b = (int(x) for x in s.split("-"))
        return min(a, b), max(a, b)
    return int(s), int(s)


def fmt_value(f: dict, v: int) -> str:
    enum = f.get("_enum")
    if enum is None:
        enum = f["_enum"] = norm_enum(f.get("enum"))
    if v in enum:
        return f"{enum[v]}({_hex_or_dec(f, v)})"
    if "scale" in f or "offset" in f:
        phys = v * float(f.get("scale", 1)) + float(f.get("offset", 0))
        txt = f"{phys:.6g}"
    else:
        txt = _hex_or_dec(f, v)
    return f"{txt} {f['unit']}".rstrip() if f.get("unit") else txt


def _hex_or_dec(f: dict, v: int) -> str:
    if f.get("hex"):
        size = INT_TYPES.get(f.get("type", "u8"), (1, False))[0]
        return f"0x{v & ((1 << (8 * size)) - 1):0{size * 2}X}"
    return str(v)


STRUCT_TYPES = {"tlv", "apdu", "apdu_cmd", "apdu_resp"}


def decode(fields: list[dict], data: bytes, endian: str = "big", start: int = 0,
           ctx: dict | None = None) -> tuple[list[tuple[str, str]], dict[str, int], int]:
    """Returns (display pairs, raw integer values by name, end offset).

    ctx (optional): {"dir": "req"|"resp", "apdu": ApduDefs, "detail": list} – used by tlv/apdu fields;
    tree lines are appended to ctx["detail"].
    """
    out: list[tuple[str, str]] = []
    values: dict[str, int] = {}
    pos = start
    for f in fields:
        name, typ = f.get("name", "?"), f.get("type", "u8")
        remaining = len(data) - pos
        if typ in INT_TYPES:
            size, signed = INT_TYPES[typ]
            if remaining < size:
                if f.get("optional"):
                    break
                out.append((name, f"<missing {size}B>"))
                break
            v = int.from_bytes(data[pos:pos + size], f.get("endian", endian), signed=signed)
            pos += size
            values[name] = v
            if f.get("bits"):
                parts = []
                for sub, rng in f["bits"].items():
                    lo, hi = _bit_range(rng)
                    sv = (v >> lo) & ((1 << (hi - lo + 1)) - 1)
                    values[f"{name}.{sub}"] = sv
                    parts.append(f"{sub}={sv}")
                out.append((name, f"{_hex_or_dec({**f, 'hex': True}, v)} [{' '.join(parts)}]"))
            else:
                out.append((name, fmt_value(f, v)))
            continue
        if typ in STRUCT_TYPES and f.get("len") is None:
            chunk = data[pos:]
            pos = len(data)
            out.append((name, _structured(f, typ, chunk, ctx, endian)))
            continue
        if typ in ("rest", "ascii_rest"):
            chunk = data[pos:]
            pos = len(data)
        else:
            ln = f.get("len")
            if ln is None:
                raise LayoutError(f"field '{name}' of type {typ} needs 'len'")
            n = values.get(ln) if isinstance(ln, str) and not str(ln).isdigit() else parse_int(ln)
            if n is None:
                raise LayoutError(f"field '{name}': length field '{ln}' not decoded yet")
            if remaining < n:
                if f.get("optional"):
                    break
                chunk = data[pos:]
                out.append((name, f"<short: {len(chunk)}/{n}B> {chunk.hex(' ').upper()}"))
                pos = len(data)
                break
            chunk = data[pos:pos + n]
            pos += n
        if typ == "skip":
            continue
        if typ in STRUCT_TYPES:
            out.append((name, _structured(f, typ, chunk, ctx, endian)))
            continue
        if typ in ("ascii", "ascii_rest"):
            out.append((name, repr(chunk.rstrip(b"\x00").decode("ascii", "replace"))))
        else:
            out.append((name, chunk.hex(" ").upper() if chunk else "-"))
    return out, values, pos


def _structured(f: dict, typ: str, chunk: bytes, ctx: dict | None, endian: str) -> str:
    from . import apdu  # local import: apdu has no dependency on layout
    ctx = ctx if ctx is not None else {}
    defs = ctx.get("apdu") or apdu.ApduDefs()
    if typ == "tlv":
        text, tree = apdu.decode_tlv(chunk, defs, f.get("format", "ber"), int(f.get("tag_size", 1)),
                                     int(f.get("len_size", 1)), f.get("endian", endian))
    else:
        mode = {"apdu_cmd": "req", "apdu_resp": "resp"}.get(typ) or ("resp" if ctx.get("dir") in ("resp", "MISO") else "req")
        fn = apdu.decode_command if mode == "req" else apdu.decode_response
        text, tree = fn(chunk, defs, tlv=f.get("tlv", True))
    if tree and "detail" in ctx:
        ctx["detail"].extend(tree)
    return text


def render(pairs: list[tuple[str, str]]) -> str:
    return " ".join(f"{k}={v}" for k, v in pairs)
