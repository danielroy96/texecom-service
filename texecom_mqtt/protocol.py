"""Texecom Simple Protocol, as spoken by a COM port set to "Crestron System".

Tested on a Premier Elite running V6.06.02 through the ESP32 bridge (docs/alarm-bridge.md):

    ASTATUS\\r\\n           -> '"NNNN'  one letter per area, Y armed / N not (no login needed)
    \\W<udl>/               -> 'OK'     login; the first one after a quiet spell gets no reply
    \\A<mask>/ \\D<mask>/    -> 'OK' / 'ERROR' / 'NOT READY'   arm / disarm (mask: 1 byte, bit 0 = area 1)
    03 48 B4               -> ACK 03 06 F6                    Wintex logout frame
    pushed: '"Z0091' zone 9 active, '"A0013' area 1 armed by user 3, '"D', '"L' alarm,
            '"X' exit started, '"E' entry started, '"U0030' user 3 entered a code
"""
from __future__ import annotations

import re
from dataclasses import dataclass

LOGOUT = bytes([0x03, 0x48, 0xB4])
ACK = bytes([0x03, 0x06, 0xF6])
NAK = bytes([0x03, 0x0F, 0xED])


@dataclass(frozen=True)
class ZoneEvent:
    zone: int
    active: bool


@dataclass(frozen=True)
class AreaEvent:
    kind: str  # armed | disarmed | alarm | exit | entry
    area: int
    user: int | None


@dataclass(frozen=True)
class CodeEntered:
    user: int


@dataclass(frozen=True)
class AreaStatus:
    armed: tuple[bool, ...]  # index 0 = area 1


@dataclass(frozen=True)
class Reply:
    text: str  # OK | ERROR | NOT READY

    @property
    def ok(self) -> bool:
        return self.text == "OK"


@dataclass(frozen=True)
class Frame:
    """A binary Wintex frame: ACK, NAK or something else."""

    data: bytes


@dataclass(frozen=True)
class Unknown:
    raw: bytes


Message = ZoneEvent | AreaEvent | CodeEntered | AreaStatus | Reply | Frame | Unknown

AREA_KINDS = {"A": "armed", "D": "disarmed", "L": "alarm", "X": "exit", "E": "entry"}
_ZONE = re.compile(rb'"Z(\d{3})([01])')
_AREA = re.compile(rb'"([ADLXE])(\d{3})(\d*)')
_CODE = re.compile(rb'"U(\d{3})\d*')
_STATUS = re.compile(rb'"([YN]+)')
_REPLIES = {b"OK", b"ERROR", b"NOT READY"}


def wintex_frame(cmd: int) -> bytes:
    """A 3-byte Wintex frame: length, command, checksum = 0xFF - (length + command)."""
    return bytes([3, cmd, (0xFF - (3 + cmd)) & 0xFF])


def wintex_valid(data: bytes) -> bool:
    return len(data) == data[0] and (0xFF - sum(data[:-1])) & 0xFF == data[-1]


def area_mask(area: int) -> bytes:
    if not 1 <= area <= 8:
        raise ValueError(f"area {area} out of range 1-8")
    return bytes([1 << (area - 1)])


def login(udl_password: str) -> bytes:
    return b"\\W" + udl_password.encode("latin1") + b"/"


def arm(area: int) -> bytes:
    return b"\\A" + area_mask(area) + b"/"


def disarm(area: int) -> bytes:
    return b"\\D" + area_mask(area) + b"/"


STATUS_REQUEST = b"ASTATUS\r\n"


def parse_line(line: bytes) -> Message:
    line = line.strip(b"\r\n")
    if line in _REPLIES:
        return Reply(line.decode())
    if m := _ZONE.fullmatch(line):
        return ZoneEvent(int(m[1]), m[2] == b"1")
    if m := _AREA.fullmatch(line):
        return AreaEvent(AREA_KINDS[m[1].decode()], int(m[2]), int(m[3]) if m[3] else None)
    if m := _CODE.fullmatch(line):
        return CodeEntered(int(m[1]))
    if m := _STATUS.fullmatch(line):
        return AreaStatus(tuple(c == ord("Y") for c in m[1]))
    return Unknown(line)


class Parser:
    """Splits the byte stream into text lines and binary frames.

    Besides CRLF-terminated text, the port carries 3-byte Wintex frames (ACK/NAK, no terminator)
    and, for a while after a session, Texecom Connect frames ('t' 'R'|'M' length ...).
    """

    MAX_LINE = 512

    def __init__(self) -> None:
        self.buf = bytearray()

    def feed(self, data: bytes) -> list[Message]:
        self.buf += data
        out: list[Message] = []
        while self.buf:
            first = self.buf[0]
            if first in (0x0D, 0x0A):
                del self.buf[0]
                continue
            if first == 0x03:  # Wintex frame
                if len(self.buf) < 3:
                    break
                frame = bytes(self.buf[:3])
                if wintex_valid(frame):
                    out.append(Frame(frame))
                    del self.buf[:3]
                else:
                    out.append(Unknown(bytes(self.buf[:1])))
                    del self.buf[0]
                continue
            if first == 0x74 and len(self.buf) >= 2 and self.buf[1] in b"RM":  # Connect frame
                if len(self.buf) < 3:
                    break
                size = self.buf[2]
                if size < 3:
                    del self.buf[0]
                    continue
                if len(self.buf) < size:
                    break
                out.append(Unknown(bytes(self.buf[:size])))
                del self.buf[:size]
                continue
            end = self.buf.find(b"\r\n")
            if end < 0:
                if len(self.buf) > self.MAX_LINE:
                    out.append(Unknown(bytes(self.buf)))
                    self.buf.clear()
                break
            out.append(parse_line(bytes(self.buf[:end])))
            del self.buf[: end + 2]
        return out
