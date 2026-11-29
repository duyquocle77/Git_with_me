# CAN log decoder definitions

The `.asc` decoder reads three optional files from the definitions folder:

| File | Layer | What it describes |
|---|---|---|
| `can_catalogue.json` and/or `*.dbc` | CAN | Customer CAN messages and signals (DBC needs `pip install cantools`) |
| `cantp.json` | CAN-TP | Connections (request/response/functional IDs, addressing) and the (custom) services carried in them |
| `spi_mirror.json` | SPI | CAN IDs that mirror SPI frames, SPI header, dispatch field and message layouts |

**The files in this folder are EXAMPLES.** Put the real customer definitions in
`python/candecode/defs_local/` (same file names). That folder is git-ignored so the customer
catalogue is never committed, and the tool uses it automatically when it exists.

## Decoding order per frame
1. ID belongs to a CAN-TP connection → reassemble (SF/FF/CF/FC, classic + FD) → decode the PDU with
   `services` (or as SPI when the connection has `"payload": "spi"`).
2. ID is an SPI mirror ID → decode one SPI frame.
3. ID is in the CAN catalogue → decode signals / fields.
4. Otherwise → counted as unknown (and printed raw if "Include unknown frames" is on).

## Field layouts (services, SPI, byte-based CAN messages)
See the docstring in `../layout.py`. Summary:

```json
{"name": "DID",   "type": "u16", "hex": true, "enum": {"0xF190": "VIN"}}
{"name": "temp",  "type": "i8",  "scale": 0.5, "offset": -40, "unit": "°C"}
{"name": "flags", "type": "u8",  "bits": {"locked": "0", "mode": "4-5"}}
{"name": "len",   "type": "u8"},  {"name": "blob", "type": "bytes", "len": "len"}
{"name": "name",  "type": "ascii", "len": 8},  {"name": "tail", "type": "rest"}
```
Integer types `u8 i8 u16 i16 u24 i24 u32 i32 u64 i64`, `"endian": "little"` per field or per layout.

## CAN signals (DBC semantics)
`start` / `length` / `byte_order` (`intel` = start is LSB, `motorola` = start is MSB in DBC
numbering) / `signed` / `factor` / `offset` / `unit` / `enum`.

## Services
Matched by the longest hex prefix in `match`, filtered by `dir` (`req` / `resp` / `any`); fields
are decoded after the prefix. Negative responses `7F <SID> <NRC>` are decoded automatically
(NRC names can be extended with `"nrc": {"0x80": "CustomError"}`).
