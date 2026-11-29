"""Decode APDUs (ISO 7816-4) and BER-TLV - handy when debugging digital key NFC/SE exchanges.
Uses the same decoder and dictionaries (apdu.json) as the CAN log decoder."""
import os

from toolkit import tool, Param
from candecode import apdu, decoder


def _defs(folder: str) -> apdu.ApduDefs:
    import json
    path = os.path.join(folder or decoder.default_defs_dir(), "apdu.json")
    cfg = json.load(open(path, encoding="utf-8")) if os.path.exists(path) else {}
    return apdu.ApduDefs.from_cfg(cfg)


@tool(
    name="apdu_parser",
    title="APDU / TLV parser",
    description="Paste an APDU command or response in hex; splits the header and decodes BER-TLV "
                "(tag names from candecode apdu.json).",
    category="NFC / SE",
    params=[
        Param("hex", "string", label="Hex", required=True, default="00A404000DA000000809434343444B41763100"),
        Param("kind", "choice", label="Kind", default="command", options=["command", "response", "tlv"]),
        Param("defs_dir", "string", label="Definitions folder", default="", help="Empty = defs_local, else examples"),
    ],
)
def run(ctx, hex, kind, defs_dir):
    b = bytes.fromhex(hex.replace(" ", "").replace(":", "").replace("0x", ""))
    defs = _defs(defs_dir)
    if kind == "command":
        text, tree = apdu.decode_command(b, defs)
    elif kind == "response":
        text, tree = apdu.decode_response(b, defs)
    else:
        text, tree = apdu.decode_tlv(b, defs)
    ctx.log(text, "warn" if kind == "response" and not text.startswith("SW=9000") else "info")
    for line in tree:
        ctx.log("  " + line)
    return {"bytes": len(b), "decoded": text, "tlv_tree": tree}
