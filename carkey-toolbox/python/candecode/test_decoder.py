"""Run: python -m unittest candecode.test_decoder   (from the python/ folder)"""
import os
import unittest

from candecode import apdu, asc, can_catalogue, decoder, layout

HERE = os.path.dirname(os.path.abspath(__file__))


def decode_sample():
    dec = decoder.Decoder(os.path.join(HERE, "defs"), {"can", "cantp", "spi"}, include_unknown=True)
    with open(os.path.join(HERE, "samples", "sample.asc"), encoding="utf-8") as f:
        recs = [r for item in asc.parse(f) for r in dec.feed(item)]
    return dec, recs


class TestDecoder(unittest.TestCase):
    def test_bit_extraction(self):
        d = bytes([0b10100000, 0xBA, 0, 0, 0, 0, 0, 0])
        self.assertEqual(can_catalogue.extract(d, 7, 1, "motorola", False), 1)
        self.assertEqual(can_catalogue.extract(d, 6, 3, "motorola", False), 2)
        self.assertEqual(can_catalogue.extract(d, 15, 8, "motorola", True), -70)
        self.assertEqual(can_catalogue.extract(bytes([0x09, 0x10, 0x27]), 8, 16, "intel", False), 10000)
        self.assertEqual(can_catalogue.extract(bytes([0x12, 0x34]), 7, 16, "motorola", False), 0x1234)

    def test_layout(self):
        pairs, vals, end = layout.decode(
            [{"name": "n", "type": "u8"}, {"name": "b", "type": "bytes", "len": "n"}, {"name": "v", "type": "u16", "endian": "little"}],
            bytes([2, 0xAA, 0xBB, 0x34, 0x12]))
        self.assertEqual(vals["v"], 0x1234)
        self.assertEqual(dict(pairs)["b"], "AA BB")
        self.assertEqual(end, 5)

    def test_sample(self):
        dec, recs = decode_sample()
        text = "\n".join(r.line() for r in recs)
        for expected in ["VehicleSpeed=100 km/h", "Zone=APPROACH(2)", "Voltage=12.5 V", "VIN='WBA12345678901234'",
                         "NRC=0x31(requestOutOfRange)", "flags=0x03 [ble=1 uwb=1 nfc=0]", "sessionId=0x12345678",
                         "state=RANGING(3) rssi=-60 dBm vbat=3.3 V", "CF sequence error", "ErrorFrame"]:
            self.assertIn(expected, text)
        self.assertGreaterEqual(dec.stats["frames"], 27)
        self.assertEqual(dec.unknown_ids, {"0x555": 1})

    def test_dbc(self):
        try:
            import cantools  # noqa: F401
        except ImportError:
            self.skipTest("cantools not installed")
        c = can_catalogue.Catalogue().load(os.path.join(HERE, "samples", "dbc_test"))
        self.assertEqual(c.warnings, [])
        name, text = c.decode(1, 0x123, False, bytes([0b1001, 0x10, 0x27, 0, 0, 0, 0, 0]))
        self.assertEqual((name, text), ("BodyStatus", "DoorLock=LOCKED Ignition=ON VehicleSpeed=100.0 km/h"))
        self.assertIn("Zone=APPROACH RSSI=-70 dBm", c.decode(1, 0x3A0, False, bytes([0b10100000, 0xBA] + [0] * 6))[1])
        self.assertEqual(c.decode(1, 0x18FF1234, True, bytes([0xD4, 0x30, 0, 0, 0]))[1], "Voltage=12.5 V")  # intel: 0x30D4
        self.assertIsNone(c.decode(1, 0x18FF1234, False, bytes(5)))   # extended id must not match a standard frame
        self.assertIsNone(c.decode(1, 0x7FF, False, bytes(8)))

    def test_apdu_and_tlv(self):
        defs = apdu.ApduDefs.from_cfg({"tlv_tags": {"84": {"name": "DF name", "type": "aid"}, "C2": {"name": "Name", "type": "ascii"},
                                                    "D0": {"name": "Box", "type": "tlv"}},
                                       "aid": {"A0000008": "Test"}})
        # BER: multi-byte tag, long-form length, constructed nesting, padding
        nodes = apdu.parse_ber(bytes.fromhex("7F498184868181") + bytes(129) + b"\x00\xff")   # 0x84 = 3 + 129
        self.assertEqual(nodes[0].tag, "7F49")
        self.assertEqual(nodes[0].children[0].tag, "86")
        self.assertEqual(len(nodes[0].children[0].value), 129)
        text, tree = apdu.decode_tlv(bytes.fromhex("6F0884 04A0000008 D0 00".replace(" ", "")) + bytes.fromhex("C2024869"), defs)
        self.assertIn("84(DF name)=A0000008 (Test)", text)
        self.assertIn("C2(Name)='Hi'", text)
        self.assertEqual(tree[0], "6F [8]")
        # primitive tag forced to nested TLV
        text, _ = apdu.decode_tlv(bytes.fromhex("D004C2024869"), defs)
        self.assertEqual(text, "D0(Box)[C2(Name)='Hi']")
        # errors are reported, not raised
        self.assertIn("TLV error", apdu.decode_tlv(bytes.fromhex("6F05840101"), defs)[0])
        bad = apdu.parse_ber(bytes.fromhex("7F4904868181AA"))           # nested length overflow
        self.assertIsNone(bad[0].children)
        self.assertIn("exceeds", bad[0].error)
        # simple TLV with 2-byte length
        self.assertIn("01=AA BB", apdu.decode_tlv(bytes.fromhex("010002AABB"), defs, fmt="simple", len_size=2)[0])
        # command cases incl. extended length
        self.assertEqual(apdu.split_command(bytes.fromhex("00B0000010"))["le"], 16)
        c = apdu.split_command(bytes.fromhex("80DA0000") + bytes([0, 0x01, 0x00]) + bytes(256) + bytes(2))
        self.assertTrue(c["extended"]); self.assertEqual(c["lc"], 256); self.assertEqual(c["le"], 65536)
        self.assertIn("SW=63C2(Verification failed, 2 tries left)", apdu.decode_response(bytes.fromhex("63C2"), defs)[0])

    def test_sample_apdu(self):
        _, recs = decode_sample()
        text = "\n".join(l for r in recs for l in r.lines())
        for expected in ["SELECT CLA=00 P1=04 P2=00 Lc=13 AID=A000000809434343444B417631",
                         "SW=9000(OK) data: 6F(FCI template)[84(DF name)=A000000809434343444B417631",
                         "SW=6A88(Referenced data not found)", "slot=2 apdu=PUT DATA",
                         "C1(KeyRole (example))=OWNER(1)", "│   C2 KeyName (example) [5] = 'Alice'",
                         "info=C0(Version (example))=3"]:
            self.assertIn(expected, text)

    def test_canfd_line(self):
        line = "   1.000000 CANFD   1 Rx        7E8  SomeMsg  1 0 d 32 " + " ".join(["11"] * 32) + "  0 0 1000 0 0 0 0 0"
        fr = next(asc.parse([line]))
        self.assertTrue(fr.fd and fr.brs)
        self.assertEqual(len(fr.data), 32)


if __name__ == "__main__":
    unittest.main()
