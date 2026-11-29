"""Run: python -m unittest candecode.test_decoder   (from the python/ folder)"""
import os
import unittest

from candecode import asc, can_catalogue, decoder, layout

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
        self.assertEqual(dec.stats["frames"], 27)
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
        self.assertEqual(c.decode(1, 0x18FF1234, True, bytes([0xD4, 0x30, 0, 0, 0]))  # intel: 0x30D4[1], "Voltage=12.5 V")
        self.assertIsNone(c.decode(1, 0x18FF1234, False, bytes(5)))   # extended id must not match a standard frame
        self.assertIsNone(c.decode(1, 0x7FF, False, bytes(8)))

    def test_canfd_line(self):
        line = "   1.000000 CANFD   1 Rx        7E8  SomeMsg  1 0 d 32 " + " ".join(["11"] * 32) + "  0 0 1000 0 0 0 0 0"
        fr = next(asc.parse([line]))
        self.assertTrue(fr.fd and fr.brs)
        self.assertEqual(len(fr.data), 32)


if __name__ == "__main__":
    unittest.main()
