"""Connect protocol tests. Frames marked "captured" are real traffic with the panel (2026-12-03)."""
from texecom_mqtt import connect as c

LOGIN_ACK = bytes.fromhex("74 52 07 00 01 06 e3")  # captured
IDENT = bytes.fromhex(
    "74 52 26 01 16 45 6c 69 74 65 20 36 34 20 20 20 20 20 45 4e 47 2d 3e 53 57"
    " 20 56 36 2e 30 36 2e 30 32 4c 53 31 0e")  # captured: 'Elite 64     ENG->SW V6.06.02LS1'
POWER = bytes.fromhex("74 52 0b 02 19 b0 ae ad 1c 01 b0")  # captured


def message(seq: int, payload: bytes) -> bytes:
    head = b"tM" + bytes([len(payload) + 5, seq]) + payload
    return head + bytes([c.crc8(head)])


def test_commands_match_captured_frames():
    assert c.command(1, c.Cmd.GET_PANEL_IDENTIFICATION) == bytes.fromhex("74 43 06 01 16 fb")
    assert c.command(2, c.Cmd.GET_SYSTEM_POWER) == bytes.fromhex("74 43 06 02 19 e5")
    assert c.command(3, c.Cmd.GET_LCD_DISPLAY) == bytes.fromhex("74 43 06 03 0d 0a")


def test_parser_reads_captured_responses():
    frames = c.Parser().feed(LOGIN_ACK + IDENT + POWER)
    assert [(f.kind, f.seq) for f in frames] == [("R", 0), ("R", 1), ("R", 2)]
    assert frames[0].payload == bytes([c.Cmd.LOGIN, c.ACK])
    assert frames[1].payload[0] == c.Cmd.GET_PANEL_IDENTIFICATION


def test_parser_handles_split_frames_and_noise():
    p = c.Parser()
    assert p.feed(b"\x00\xffxyz" + IDENT[:10]) == []
    frames = p.feed(IDENT[10:] + b"junk" + LOGIN_ACK)
    assert [f.seq for f in frames] == [1, 0]
    assert p.dropped == 5 + 4


def test_parser_skips_bad_crc_and_resyncs():
    bad = LOGIN_ACK[:-1] + b"\x00"
    frames = c.Parser().feed(bad + POWER)
    assert [f.seq for f in frames] == [2]


def test_parser_reports_hangup():
    p = c.Parser()
    out = p.feed(LOGIN_ACK + b"++")
    assert len(out) == 1
    assert p.feed(b"+") == [c.Hangup()]
    assert p.feed(b"+a+") == []  # lone '+' is noise


def test_identification():
    info = c.parse_identification(IDENT[5:-1])
    assert info == c.PanelInfo(model="Elite 64", zones=64, firmware="V6.06.02LS1")


def test_power():
    assert c.parse_power(POWER[5:-1]) == c.Power(13.56, 13.49, 252, 9)


def test_zone_details():
    d = c.parse_zone_details(bytes([3, 0b1]) + b"Bedroom".ljust(32, b"\0"))
    assert d == c.ZoneDetails(zone_type=3, areas=1, name="Bedroom")
    assert d.used and not c.parse_zone_details(bytes([0, 0]) + b"\0" * 32).used


def test_zone_event_and_states():
    frame = c.Parser().feed(message(7, bytes([c.Msg.ZONE, 9, 0x01])))[0]
    ev = c.decode_message(frame.payload)
    assert ev == c.ZoneEvent(9, c.ZoneState(1)) and ev.state.active
    tamper = c.ZoneState(0x02 | 0x04 | 0x20)
    assert not tamper.active
    assert tamper.attributes() == {"condition": "tamper", "fault": True, "failed_test": False,
                                   "alarmed": False, "bypassed": True, "masked": False}


def test_area_events():
    assert c.decode_message(bytes([c.Msg.AREA, 1, 1])) == c.AreaEvent(1, "arming")
    assert c.decode_message(bytes([c.Msg.AREA, 1, 3])) == c.AreaEvent(1, "armed_away")
    assert c.decode_message(bytes([c.Msg.AREA, 1, 5])) == c.AreaEvent(1, "triggered")
    assert c.decode_message(bytes([c.Msg.AREA, 1, 9])) == c.AreaEvent(1, "unknown_9")


def test_log_event():
    # 2026-12-03 00:55:22: year 26, month 12, day 3, hour 0, minute 55, second 22
    t = (26 << 26) | (3 << 21) | (0 << 16) | (12 << 12) | (55 << 6) | 22
    ev = c.decode_message(bytes([c.Msg.LOG, 99, 0x41, 12, 0b1]) + t.to_bytes(4, "little"))
    assert ev == c.LogEvent(99, "RF Device Low Battery", 1, 12, 1, "2026-12-03 00:55:22")


def test_unknown_message_is_kept():
    assert c.decode_message(bytes([c.Msg.OUTPUT, 0, 1])) == c.OtherMessage(bytes([3, 0, 1]))


def test_area_bitmap():
    assert c.area_bitmap(1) == b"\x01" and c.area_bitmap(3) == b"\x04"


def test_area_flags_state():
    def flags(*on):
        b = bytearray(c.AREA_FLAG_COUNT)
        for f in on:
            b[f] = 1
        return c.AreaFlags(bytes(b))
    assert flags().state(1) == "disarmed"
    assert flags(c.FLAG_EXIT).state(1) == "arming"
    assert flags(c.FLAG_EXIT, c.FLAG_ARMED, c.FLAG_FULL_ARMED).state(1) == "armed_away"  # Exit lingers
    assert flags(c.FLAG_PART_ARMING, c.FLAG_ARMED, c.FLAG_PART_ARMED).state(1) == "armed_home"
    assert flags(c.FLAG_ENTRY, c.FLAG_ARMED).state(1) == "pending"
    assert flags(c.FLAG_ALARM, c.FLAG_ARMED).state(1) == "triggered"
    assert flags(c.FLAG_ARMED).state(2) == "disarmed"  # area 2's bit isn't set
    assert flags().complete and not c.AreaFlags(b"\x00").complete
    # Captured 2026-12-03 (area 1 disarmed): Ready, Force Armable, Bell SCB, Detector Reset, LED control.
    live = flags(16, 25, 29, 32, 67)
    assert live.state(1) == "disarmed" and (c.FLAG_READY, 1) in live


def test_user_name_never_reads_the_code():
    assert c.parse_user_name(b"Dan\0\0\0\0\0" + b"\x12\x34" + bytes(13)) == "Dan"
    assert c.parse_user_name(b"\0" * 23) is None
    assert c.parse_user_name(bytes([c.NAK])) is None
