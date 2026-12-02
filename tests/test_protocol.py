from texecom_mqtt import protocol as p


def test_frames_match_the_panel():
    assert p.wintex_frame(0x48) == p.LOGOUT == bytes.fromhex("0348b4")
    assert p.wintex_frame(0x06) == p.ACK == bytes.fromhex("0306f6")
    assert p.wintex_frame(0x0F) == p.NAK == bytes.fromhex("030fed")


def test_commands():
    assert p.login("ab12") == b"\\Wab12/"
    assert p.disarm(1) == b"\\D\x01/"
    assert p.arm(3) == b"\\A\x04/"


def test_lines_seen_on_the_panel():
    assert p.parse_line(b'"Z0091') == p.ZoneEvent(9, True)
    assert p.parse_line(b'"Z0110') == p.ZoneEvent(11, False)
    assert p.parse_line(b'"NNNN') == p.AreaStatus((False,) * 4)
    assert p.parse_line(b'"YN') == p.AreaStatus((True, False))
    assert p.parse_line(b"OK") == p.Reply("OK")
    assert p.parse_line(b"NOT READY") == p.Reply("NOT READY")


def test_area_lines():
    assert p.parse_line(b'"A0013') == p.AreaEvent("armed", 1, 3)
    assert p.parse_line(b'"A001204') == p.AreaEvent("armed", 1, 204)
    assert p.parse_line(b'"D0010') == p.AreaEvent("disarmed", 1, 0)
    assert p.parse_line(b'"X0010') == p.AreaEvent("exit", 1, 0)
    assert p.parse_line(b'"L001') == p.AreaEvent("alarm", 1, None)
    assert p.parse_line(b'"U0030') == p.CodeEntered(3)


def test_parser_mixes_text_and_frames_across_chunks():
    parser = p.Parser()
    out = parser.feed(b'"Z00')
    assert out == []
    out = parser.feed(b'91\r\n' + p.ACK + b'OK\r\n"NN')
    assert out == [p.ZoneEvent(9, True), p.Frame(p.ACK), p.Reply("OK")]
    assert parser.feed(b'NN\r\n') == [p.AreaStatus((False,) * 4)]


def test_parser_skips_connect_frames_and_modem_noise():
    parser = p.Parser()
    connect = bytes.fromhex("744d08b8010901ff")  # a Connect zone message after a session
    out = parser.feed(connect + b'"Z0090\r\nATZ\r\n')
    assert out[0] == p.Unknown(connect)
    assert out[1] == p.ZoneEvent(9, False)
    assert out[2] == p.Unknown(b"ATZ")
