"""Generates samples/sample.asc covering every decoding path (run: python make_sample.py)."""
import pathlib

L = []
t = 0.0


def frame(ch, can_id, data, d="Rx", ext=False):
    global t
    t += 0.0101
    ident = f"{can_id:X}x" if ext else f"{can_id:X}"
    L.append(f"{t:11.6f} {ch}  {ident:<15} {d}   d {len(data)} {' '.join(f'{b:02X}' for b in data)}")


def fd(ch, can_id, data, d="Rx"):
    global t
    t += 0.0101
    dlc = [0, 1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 20, 24, 32, 48, 64].index(len(data))
    L.append(f"{t:11.6f} CANFD {ch:>3} {d}  {can_id:>8X}                                   1 0 {dlc:x} {len(data):>2} "
             f"{' '.join(f'{b:02X}' for b in data)}   0    0      1000 0 0 0 0 0")


frame(1, 0x123, [0b1001, 0x10, 0x27, 0, 0, 0, 0, 0])                       # LOCKED, ON, 100.00 km/h
frame(1, 0x3A0, [0b10100000, 0xBA, 0, 0, 0, 0, 0, 0])                       # present, APPROACH, -70 dBm
frame(1, 0x18FF1234, [0x30, 0xD4, 0xFF, 0x38, 0x55], ext=True)              # 12.5 V, -2.00 A, 85 %
fd(1, 0x123, [0b0101, 0x88, 0x13] + [0] * 9)                                # CAN FD, 12 bytes
frame(1, 0x7E0, [0x02, 0x10, 0x03, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA], "Tx")     # session extended
frame(1, 0x7E8, [0x06, 0x50, 0x03, 0x00, 0x32, 0x01, 0xF4, 0xAA])
frame(1, 0x7E0, [0x03, 0x22, 0xF1, 0x90, 0xAA, 0xAA, 0xAA, 0xAA], "Tx")     # read VIN
vin = b"WBA12345678901234"
pdu = bytes([0x62, 0xF1, 0x90]) + vin                                       # 20 bytes -> FF + 2 CF
frame(1, 0x7E8, [0x10, len(pdu)] + list(pdu[:6]))
frame(1, 0x7E0, [0x30, 0x00, 0x00, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA], "Tx")
frame(1, 0x7E8, [0x21] + list(pdu[6:13]))
frame(1, 0x7E8, [0x22] + list(pdu[13:20]) + [0xAA] * (7 - len(pdu[13:20])))
frame(1, 0x7E0, [0x03, 0x22, 0xD0, 0x01, 0xAA, 0xAA, 0xAA, 0xAA], "Tx")
frame(1, 0x7E8, [0x05, 0x62, 0xD0, 0x01, 0x01, 0x03, 0xAA, 0xAA])
frame(1, 0x7DF, [0x03, 0x22, 0xF1, 0x8C, 0xAA, 0xAA, 0xAA, 0xAA], "Tx")     # functional request
frame(1, 0x7E8, [0x03, 0x7F, 0x22, 0x31, 0xAA, 0xAA, 0xAA, 0xAA])           # NRC requestOutOfRange
custom = bytes([0xBA, 0x01, 0x02, 0x06, 0xA1, 0xB2, 0xC3, 0xD4, 0xE5, 0xF6, 0b011])
frame(1, 0x7E0, [0x10, len(custom)] + list(custom[:6]), "Tx")
frame(1, 0x7E8, [0x30, 0x00, 0x00, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA])
frame(1, 0x7E0, [0x21] + list(custom[6:]) + [0xAA] * (7 - len(custom[6:])), "Tx")
frame(1, 0x7E8, [0x07, 0xFA, 0x01, 0x00, 0x12, 0x34, 0x56, 0x78])
frame(1, 0x6F0, [0x01, 0x00, 0, 0, 0, 0, 0, 0], "Tx")                       # SPI mirror
frame(1, 0x6F1, [0x81, 0x04, 0x03, 0xC4, 0x0C, 0xE4, 0, 0])                 # RANGING, -60 dBm, 3.300 V
frame(1, 0x6F0, [0x10, 0x03, 0x2A, 0xBE, 0xEF, 0, 0, 0], "Tx")
frame(1, 0x6F1, [0x90, 0x02, 0x2A, 0x00, 0, 0, 0, 0])
frame(1, 0x6A0, [0x05, 0x10, 0x03, 0x11, 0x00, 0x01, 0xAA, 0xAA], "Tx")     # SPI inside CAN-TP
frame(1, 0x7E8, [0x10, 0x14, 0x62, 0xF1, 0x90, 0x41, 0x42, 0x43])           # TP sequence error
frame(1, 0x7E8, [0x23, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49, 0x4A])


def tp_send(can_id, pdu, d, fc_id):
    """Send a PDU with ISO-TP (SF or FF+CF with a flow control from the peer)."""
    if len(pdu) <= 7:
        frame(1, can_id, [len(pdu)] + list(pdu) + [0xAA] * (7 - len(pdu)), d)
        return
    frame(1, can_id, [0x10 | (len(pdu) >> 8), len(pdu) & 0xFF] + list(pdu[:6]), d)
    frame(1, fc_id, [0x30, 0, 0, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA], "Rx" if d == "Tx" else "Tx")
    rest, sn = pdu[6:], 1
    while rest:
        chunk, rest = rest[:7], rest[7:]
        frame(1, can_id, [0x20 | sn] + list(chunk) + [0xAA] * (7 - len(chunk)), d)
        sn = (sn + 1) & 0xF


AID = bytes.fromhex("A000000809434343444B417631")
select = bytes([0x00, 0xA4, 0x04, 0x00, len(AID)]) + AID + bytes([0x00])
fci = bytes.fromhex("6F") + bytes([2 + len(AID) + 5]) + bytes([0x84, len(AID)]) + AID + bytes.fromhex("A503C00102") + b"\x90\x00"
tp_send(0x6B0, select, "Tx", 0x6B8)                                          # raw APDU connection
tp_send(0x6B8, fci, "Rx", 0x6B0)
get_data = bytes.fromhex("80CA00C100")
tp_send(0x6B0, get_data, "Tx", 0x6B8)
tp_send(0x6B8, bytes.fromhex("6A88"), "Rx", 0x6B0)
name = b"Alice"
put = bytes.fromhex("80DA0000") + bytes([2 + 3 + 2 + len(name)]) + bytes.fromhex("D0") + bytes([3 + 2 + len(name)]) \
    + bytes.fromhex("C10101") + bytes([0xC2, len(name)]) + name
tp_send(0x7E0, bytes([0xBC, 0x01, 0x02]) + put, "Tx", 0x7E8)                 # APDU inside a custom service
tp_send(0x7E8, bytes([0xFC, 0x01, 0x02, 0x90, 0x00]), "Rx", 0x7E0)
tp_send(0x7E0, bytes([0xBC, 0x02]) + bytes.fromhex("C00103C2034B6579"), "Tx", 0x7E8)   # plain TLV payload
t += 0.01
L.append(f"{t:11.6f} 1  ErrorFrame")
frame(2, 0x555, [0xDE, 0xAD])                                               # unknown id

out = ["date Sat Nov 29 09:00:00.000 am 2026", "base hex  timestamps absolute", "internal events logged",
       "// version 17.0.0", "Begin Triggerblock Sat Nov 29 09:00:00.000 am 2026",
       "   0.000000 Start of measurement"] + L + ["End TriggerBlock"]
pathlib.Path(__file__).with_name("sample.asc").write_text("\n".join(out) + "\n")
print(f"wrote {len(L)} lines")
