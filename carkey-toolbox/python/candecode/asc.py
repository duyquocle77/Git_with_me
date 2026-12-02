"""Streaming parser for Vector ASCII logs (.asc): classic CAN, CAN FD, remote and error frames.

Handles `base hex|dec`, extended IDs written with an `x` suffix and CAN FD lines with or without a
symbolic message name. Lines that are not CAN frames (comments, statistics, LIN, ...) are yielded
as Event objects so nothing is silently lost.
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from typing import Iterator, TextIO

FD_LEN = [0, 1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 20, 24, 32, 48, 64]
_FLOAT = re.compile(r"^\d+\.\d+$")
_HEX = re.compile(r"^[0-9A-Fa-f]+$")


@dataclass
class Frame:
    t: float
    ch: int
    id: int
    ext: bool
    dir: str            # "Rx" | "Tx"
    data: bytes
    fd: bool = False
    brs: bool = False
    remote: bool = False
    line: int = 0

    @property
    def id_str(self) -> str:
        return f"0x{self.id:08X}x" if self.ext else f"0x{self.id:03X}"


@dataclass
class Event:
    t: float
    ch: int | None
    kind: str           # "error" | "start" | "other"
    text: str
    line: int = 0


@dataclass
class AscHeader:
    base: int = 16
    timestamps: str = "absolute"
    date: str = ""
    extra: list[str] = field(default_factory=list)


def _id(tok: str, base: int) -> tuple[int, bool] | None:
    ext = tok[-1:] in ("x", "X")
    core = tok[:-1] if ext else tok
    try:
        return int(core, base), ext
    except ValueError:
        return None


def _bytes(tokens: list[str], n: int, base: int) -> bytes | None:
    if len(tokens) < n:
        return None
    try:
        return bytes(int(x, base) for x in tokens[:n])
    except ValueError:
        return None


def parse(f: TextIO, header: AscHeader | None = None) -> Iterator[Frame | Event]:
    hdr = header or AscHeader()
    for n, raw in enumerate(f, 1):
        line = raw.strip()
        if not line or line.startswith("//"):
            continue
        tok = line.split()
        if not _FLOAT.match(tok[0]):
            low = line.lower()
            if low.startswith("base"):
                hdr.base = 10 if "dec" in tok[1:2] else 16
                if "timestamps" in tok:
                    hdr.timestamps = tok[tok.index("timestamps") + 1]
            elif low.startswith("date"):
                hdr.date = line[5:]
            continue
        t = float(tok[0])
        if len(tok) < 3:
            yield Event(t, None, "other", line, n)
            continue
        if tok[1] == "CANFD":
            yield _parse_fd(t, tok, hdr.base, n, line)
            continue
        if not tok[1].isdigit():
            kind = "start" if "Start of measurement" in line else "other"
            yield Event(t, None, kind, " ".join(tok[1:]), n)
            continue
        ch = int(tok[1])
        if tok[2] == "ErrorFrame" or "ErrorFrame" in tok[2:4]:
            yield Event(t, ch, "error", "ErrorFrame", n)
            continue
        ident = _id(tok[2], hdr.base)
        # classic: t ch id dir d|r dlc data...
        if ident is None or len(tok) < 5 or tok[3] not in ("Rx", "Tx") or tok[4] not in ("d", "r", "D", "R"):
            yield Event(t, ch, "other", " ".join(tok[2:]), n)
            continue
        if tok[4] in ("r", "R"):
            yield Frame(t, ch, ident[0], ident[1], tok[3], b"", remote=True, line=n)
            continue
        dlc = int(tok[5], 16)
        data = _bytes(tok[6:], min(dlc, 8), hdr.base)
        if data is None:
            yield Event(t, ch, "other", f"malformed frame: {line}", n)
            continue
        yield Frame(t, ch, ident[0], ident[1], tok[3], data, line=n)


def _parse_fd(t: float, tok: list[str], base: int, n: int, line: str) -> Frame | Event:
    # t CANFD ch dir id [symbolic name] brs esi dlc datalen data...
    try:
        ch = int(tok[2])
    except ValueError:
        return Event(t, None, "other", line, n)
    if "ErrorFrame" in tok:
        return Event(t, ch, "error", "CAN FD ErrorFrame", n)
    if len(tok) < 9 or tok[3] not in ("Rx", "Tx"):
        return Event(t, ch, "other", line, n)
    ident = _id(tok[4], base)
    if ident is None:
        return Event(t, ch, "other", line, n)
    for i in (5, 6):  # with or without a symbolic name
        try:
            brs, esi, dlc, dlen = tok[i], tok[i + 1], int(tok[i + 2], 16), int(tok[i + 3])
        except (IndexError, ValueError):
            continue
        if brs in ("0", "1") and esi in ("0", "1") and dlc < 16 and FD_LEN[dlc] == dlen:
            data = _bytes(tok[i + 4:], dlen, base)
            if data is not None:
                return Frame(t, ch, ident[0], ident[1], tok[3], data, fd=True, brs=brs == "1", line=n)
    return Event(t, ch, "other", f"unparsed CAN FD line: {line}", n)
