"""ISO 15765-2 (CAN-TP) reassembly for configured connections, classic CAN and CAN FD.

Connection (cantp.json):
  {"name": "PhoneKeyECU", "channel": null, "request_id": "0x7E0", "response_id": "0x7E8",
   "functional_id": "0x7DF", "ext": false, "addressing": "normal" | "extended",
   "payload": "services" | "spi"}

Each direction is reassembled independently. Single/First/Consecutive/Flow-Control frames are
recognised; sequence errors, aborted messages and unexpected frames are reported instead of
being dropped silently.
"""

from __future__ import annotations

from dataclasses import dataclass, field

from . import layout


@dataclass
class Conn:
    name: str
    req: int
    resp: int
    func: int | None
    ext: bool
    channel: int | None
    addressing: str
    payload: str
    raw: dict = field(default_factory=dict)


@dataclass
class _Rx:
    total: int = 0
    buf: bytearray = field(default_factory=bytearray)
    sn: int = 0
    t0: float = 0.0
    active: bool = False


@dataclass
class TpEvent:
    kind: str          # "pdu" | "fc" | "error"
    t: float
    t_start: float = 0.0
    data: bytes = b""
    text: str = ""


FC_STATUS = {0: "CTS", 1: "WAIT", 2: "OVERFLOW"}


def load_connections(cfg: dict) -> list[Conn]:
    out = []
    for c in cfg.get("connections", []):
        out.append(Conn(
            name=c["name"], req=layout.parse_int(c["request_id"]), resp=layout.parse_int(c["response_id"]),
            func=layout.parse_int(c["functional_id"]) if c.get("functional_id") else None,
            ext=bool(c.get("ext", False)), channel=c.get("channel"),
            addressing=c.get("addressing", "normal"), payload=c.get("payload", "services"), raw=c))
    return out


class TpDecoder:
    def __init__(self, conns: list[Conn]):
        self.conns = conns
        self.index: dict[tuple[int, bool], list[tuple[Conn, str]]] = {}
        for c in conns:
            self.index.setdefault((c.req, c.ext), []).append((c, "req"))
            self.index.setdefault((c.resp, c.ext), []).append((c, "resp"))
            if c.func is not None:
                self.index.setdefault((c.func, c.ext), []).append((c, "func"))
        self.state: dict[tuple, _Rx] = {}
        self.stats = {"pdus": 0, "errors": 0, "fc": 0}

    def match(self, ch: int, can_id: int, ext: bool) -> tuple[Conn, str] | None:
        for c, side in self.index.get((can_id, ext), []):
            if c.channel in (None, ch):
                return c, side
        return None

    def feed(self, t: float, ch: int, conn: Conn, side: str, data: bytes) -> list[TpEvent]:
        off = 1 if conn.addressing == "extended" else 0
        if len(data) <= off:
            return [self._err(t, "empty frame")]
        pci = data[off]
        kind = pci >> 4
        key = (ch, conn.name, "req" if side == "func" else side)
        st = self.state.setdefault(key, _Rx())
        out: list[TpEvent] = []
        if kind == 0:  # Single Frame
            ln, start = pci & 0x0F, off + 1
            if ln == 0 and len(data) > 8:            # CAN FD escape
                ln, start = data[off + 1], off + 2
            if st.active:
                out.append(self._err(t, f"SF while multi-frame in progress ({len(st.buf)}/{st.total}B lost)"))
                st.active = False
            if len(data) - start < ln:
                out.append(self._err(t, f"SF length {ln} > available {len(data) - start}"))
                return out
            self.stats["pdus"] += 1
            out.append(TpEvent("pdu", t, t, bytes(data[start:start + ln])))
        elif kind == 1:  # First Frame
            ln, start = ((pci & 0x0F) << 8) | data[off + 1], off + 2
            if ln == 0:                                # > 4095 bytes
                ln, start = int.from_bytes(data[off + 2:off + 6], "big"), off + 6
            if st.active:
                out.append(self._err(t, f"new FF aborts previous message ({len(st.buf)}/{st.total}B)"))
            st.total, st.buf, st.sn, st.t0, st.active = ln, bytearray(data[start:]), 1, t, True
        elif kind == 2:  # Consecutive Frame
            sn = pci & 0x0F
            if not st.active:
                return [self._err(t, f"unexpected CF SN={sn}")]
            if sn != st.sn:
                out.append(self._err(t, f"CF sequence error: expected {st.sn}, got {sn} — message dropped"))
                st.active = False
                return out
            st.sn = (st.sn + 1) & 0x0F
            st.buf += data[off + 1:]
            if len(st.buf) >= st.total:
                st.active = False
                self.stats["pdus"] += 1
                out.append(TpEvent("pdu", t, st.t0, bytes(st.buf[:st.total])))
        elif kind == 3:  # Flow Control
            fs = pci & 0x0F
            bs = data[off + 1] if len(data) > off + 1 else 0
            stmin = data[off + 2] if len(data) > off + 2 else 0
            self.stats["fc"] += 1
            out.append(TpEvent("fc", t, t, text=f"FC {FC_STATUS.get(fs, fs)} BS={bs} STmin={stmin}"))
        else:
            out.append(self._err(t, f"invalid PCI 0x{pci:02X}"))
        return out

    def _err(self, t: float, msg: str) -> TpEvent:
        self.stats["errors"] += 1
        return TpEvent("error", t, t, text=msg)
