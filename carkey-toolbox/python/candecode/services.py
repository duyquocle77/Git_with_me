"""Decoding of reassembled CAN-TP payloads into (custom) services.

Service definitions (cantp.json → "services"): each entry is matched by the longest hex prefix:

  {"name": "ReadDataByIdentifier", "match": "22", "dir": "req",
   "fields": [{"name": "DID", "type": "u16", "hex": true, "enum": {"0xF190": "VIN"}}]}
  {"name": "VIN", "match": "62 F1 90", "dir": "resp", "fields": [{"name": "VIN", "type": "ascii_rest"}]}

"dir" is req | resp | any. Fields are decoded after the matched prefix. Negative responses
(0x7F SID NRC) are decoded built-in; an unmatched positive response (SID+0x40) falls back to the
request's name.
"""

from __future__ import annotations

from . import layout

NRC = {
    0x10: "generalReject", 0x11: "serviceNotSupported", 0x12: "subFunctionNotSupported",
    0x13: "incorrectMessageLengthOrInvalidFormat", 0x14: "responseTooLong", 0x21: "busyRepeatRequest",
    0x22: "conditionsNotCorrect", 0x24: "requestSequenceError", 0x25: "noResponseFromSubnetComponent",
    0x26: "failurePreventsExecutionOfRequestedAction", 0x31: "requestOutOfRange", 0x33: "securityAccessDenied",
    0x35: "invalidKey", 0x36: "exceedNumberOfAttempts", 0x37: "requiredTimeDelayNotExpired",
    0x70: "uploadDownloadNotAccepted", 0x71: "transferDataSuspended", 0x72: "generalProgrammingFailure",
    0x73: "wrongBlockSequenceCounter", 0x78: "requestCorrectlyReceived-ResponsePending",
    0x7E: "subFunctionNotSupportedInActiveSession", 0x7F: "serviceNotSupportedInActiveSession",
}


class ServiceSet:
    def __init__(self, cfg: dict, apdu_defs=None):
        self.apdu = apdu_defs
        self.endian = cfg.get("endian", "big")
        self.no_nrc = bool(cfg.get("disable_negative_response"))
        self.nrc = {**NRC, **layout.norm_enum(cfg.get("nrc"))}
        self.entries = []
        for e in cfg.get("services", []):
            self.entries.append({**e, "_prefix": layout.parse_hex_bytes(e["match"])})
        self.entries.sort(key=lambda e: len(e["_prefix"]), reverse=True)
        self.req_names = {e["_prefix"][0]: e["name"] for e in reversed(self.entries) if e.get("dir", "any") in ("req", "any") and e["_prefix"]}

    def decode(self, pdu: bytes, side: str) -> tuple[str, str, list[str]]:
        """Returns (service name, decoded text, detail lines)."""
        if not pdu:
            return "empty", "", []
        d = "req" if side in ("req", "func") else "resp"
        if d == "resp" and pdu[0] == 0x7F and len(pdu) >= 3 and not self.no_nrc:
            sid, nrc = pdu[1], pdu[2]
            return "NegativeResponse", f"SID=0x{sid:02X}({self.req_names.get(sid, '?')}) NRC=0x{nrc:02X}({self.nrc.get(nrc, '?')})", []
        detail: list[str] = []
        ctx = {"dir": d, "apdu": self.apdu, "detail": detail}
        for e in self.entries:
            if e.get("dir", "any") not in ("any", d):
                continue
            p = e["_prefix"]
            if pdu[:len(p)] == p:
                try:
                    pairs, _, end = layout.decode(e.get("fields", []), pdu, e.get("endian", self.endian),
                                                  start=len(p), ctx=ctx)
                except layout.LayoutError as exc:
                    return e["name"], f"<layout error: {exc}>", []
                txt = layout.render(pairs)
                if end < len(pdu):
                    txt += f" +{len(pdu) - end}B: {pdu[end:].hex(' ').upper()}"
                return e["name"], txt, detail
        if d == "resp" and pdu[0] >= 0x40 and (pdu[0] - 0x40) in self.req_names:
            return f"{self.req_names[pdu[0] - 0x40]} +resp", pdu[1:].hex(" ").upper(), []
        return f"Unknown SID 0x{pdu[0]:02X}", pdu.hex(" ").upper(), []
