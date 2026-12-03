"""Texecom Connect protocol (panel firmware v4+), as spoken by a COM port set to "No Module Fitted".

Needs 19200 8N2 on the line (esphome/texecom-bridge.yaml): with one stop bit the panel NAKs
everything. Tested on a Premier Elite 64, V6.06.02, through the ESP32 bridge.

Frames, both ways:  't' type length seq payload crc8
  type    'C' command (us), 'R' response (panel), 'M' unsolicited message (panel)
  length  the whole frame, header and CRC included
  seq     ours for commands; the panel echoes it in the response. Messages count on their own.
  crc8    polynomial 0x85, initial 0xFF, not reflected, over everything before it
A response payload starts with the command byte; then the data, or ACK 06 / NAK 15.

Command and message numbers, zone types and log event names follow the protocol decoder by
Joseph Heenan and Charly Anderson (github.com/mpredfearn/texecom-connect, texecomDefines.py,
Apache License 2.0). Area flag numbers, the fault/tamper log tables and groups, the user-name
layout and "reset before disarm after an alarm" follow metaljay/ha-texecom (MIT), which took the
flags from the Texecom Connect specification as published with texecom-connect. The code here is
our own.
"""
from __future__ import annotations

from dataclasses import dataclass
from enum import IntEnum

ACK = 0x06
NAK = 0x15


class Cmd(IntEnum):
    LOGIN = 1
    GET_ZONE_STATE = 2
    GET_ZONE_DETAILS = 3
    ARM_AREAS = 6
    DISARM_AREAS = 8
    RESET_AREAS = 9
    GET_SYSTEM_FLAGS = 10
    GET_AREA_FLAGS = 11
    GET_LCD_DISPLAY = 13
    GET_USER = 27  # the reply holds the user's code after the name: only the name is ever read
    GET_PANEL_IDENTIFICATION = 22
    GET_DATE_TIME = 23
    GET_SYSTEM_POWER = 25
    GET_AREA_DETAILS = 35
    GET_ZONE_CHANGES = 36
    SET_EVENT_MESSAGES = 37


class Msg(IntEnum):
    DEBUG = 0
    ZONE = 1
    AREA = 2
    OUTPUT = 3
    USER = 4
    LOG = 5


# SET_EVENT_MESSAGES flags (bit per Msg type)
EVENTS_ZONE = 1 << 1
EVENTS_AREA = 1 << 2
EVENTS_OUTPUT = 1 << 3
EVENTS_USER = 1 << 4
EVENTS_LOG = 1 << 5

ARM_FULL = 0

# GET_AREA_FLAGS: one area bitmap per flag. Read 0..AREA_FLAG_COUNT-1 in one request.
AREA_FLAG_COUNT = 72
FLAG_ALARM = 0
FLAG_READY = 16  # ready to arm: no zone open
FLAG_ENTRY = 17
FLAG_SECOND_ENTRY = 18
FLAG_EXIT = 19
FLAG_ARMED = 21
FLAG_FULL_ARMED = 22
FLAG_PART_ARMED = 23
FLAG_PART_ARMING = 24
FLAG_FORCE_ARMED = 26
FLAG_BELL_SAB = 28
FLAG_BELL_SCB = 29
FLAG_STROBE = 30
FLAG_RESET_REQUIRED = 36

USER_NAME_LENGTH = 8

# Log event groups: whether an entry starts or ends a condition.
GROUPS_STARTING = {1, 3, 9, 11, 20}  # priority alarm, alarm, maintenance alarm, tamper, fault
GROUPS_RESTORING = {2, 4, 10, 12}
# Tampers that aren't zones, and faults, by log event type.
TAMPER_LOGS = {60: "Panel Box Tamper", 61: "Bell Tamper", 62: "Auxiliary Tamper",
               63: "Expander Tamper", 64: "Keypad Tamper", 110: "PSU Tamper", 121: "GSM Tamper"}
FAULT_LOGS = {47: "AC Fail", 48: "Low Battery", 50: "Mains Over Voltage", 51: "Telephone Line Fault",
              52: "Fail to Communicate", 65: "Expander Trouble", 66: "Remote Keypad Trouble",
              96: "Expander Low Voltage", 97: "Supervision Fault", 99: "RF Device Low Battery",
              101: "Radio Jamming", 104: "Zone Fault", 105: "Zone Masked", 107: "PSU AC Fail",
              109: "PSU Low Output Fail"}
ZONE_FAULT_LOGS = {97, 99, 104, 105}  # the parameter is the zone

# Area states in AREA messages -> Home Assistant alarm_control_panel states.
AREA_STATES = {
    0: "disarmed",
    1: "arming",  # exit delay
    2: "pending",  # entry delay
    3: "armed_away",
    4: "armed_home",  # part armed
    5: "triggered",
}

ZONE_TYPES = {
    0: "Unused", 1: "Entry/Exit 1", 2: "Entry/Exit 2", 3: "Interior", 4: "Perimeter",
    5: "24hr Audible", 6: "24hr Silent", 7: "Audible PA", 8: "Silent PA", 9: "Fire Alarm",
    10: "Medical", 11: "24hr Gas Alarm", 12: "Auxiliary Alarm", 13: "24hr Tamper Alarm",
    14: "Exit Terminator", 15: "Keyswitch - Momentary", 16: "Keyswitch - Latching",
    17: "Security Key", 18: "Omit Key", 19: "Custom Alarm", 20: "Confirmed PA Audible",
    21: "Confirmed PA Silent",
}

LOG_EVENTS = {
    1: "Entry/Exit 1", 2: "Entry/Exit 2", 3: "Interior", 4: "Perimeter", 5: "24hr Audible",
    6: "24hr Silent", 7: "Audible PA", 8: "Silent PA", 9: "Fire Alarm", 10: "Medical",
    11: "24hr Gas Alarm", 12: "Auxiliary Alarm", 13: "24hr Tamper Alarm", 14: "Exit Terminator",
    15: "Keyswitch - Momentary", 16: "Keyswitch - Latching", 17: "Security Key", 18: "Omit Key",
    19: "Custom Alarm", 20: "Confirmed PA Audible", 21: "Confirmed PA Silent", 22: "Keypad Medical",
    23: "Keypad Fire", 24: "Keypad Audible PA", 25: "Keypad Silent PA", 26: "Duress Code Alarm",
    27: "Alarm Active", 28: "Bell Active", 29: "Re-arm", 30: "Verified Cross Zone Alarm",
    31: "User Code", 32: "Exit Started", 33: "Exit Error (Arming Failed)", 34: "Entry Started",
    35: "Part Arm Suite", 36: "Armed with Line Fault", 37: "Open/Close (Away Armed)",
    38: "Part Armed", 39: "Auto Open/Close", 40: "Auto Arm Deferred",
    41: "Open After Alarm (Alarm Abort)", 42: "Remote Open/Close", 43: "Quick Arm",
    44: "Recent Closing", 45: "Reset After Alarm", 46: "Power O/P Fault", 47: "AC Fail",
    48: "Low Battery", 49: "System Power Up", 50: "Mains Over Voltage", 51: "Telephone Line Fault",
    52: "Fail to Communicate", 53: "Download Start", 54: "Download End",
    55: "Log Capacity Alert (80%)", 56: "Date Changed", 57: "Time Changed",
    58: "Installer Programming Start", 59: "Installer Programming End", 60: "Panel Box Tamper",
    61: "Bell Tamper", 62: "Auxiliary Tamper", 63: "Expander Tamper", 64: "Keypad Tamper",
    65: "Expander Trouble (Network error)", 66: "Remote Keypad Trouble (Network error)",
    67: "Fire Zone Tamper", 68: "Zone Tamper", 69: "Keypad Lockout", 70: "Code Tamper Alarm",
    71: "Soak Test Alarm", 72: "Manual Test Transmission", 73: "Automatic Test Transmission",
    74: "User Walk Test Start/End", 75: "NVM Defaults Loaded", 76: "First Knock",
    77: "Door Access", 78: "Part Arm 1", 79: "Part Arm 2", 80: "Part Arm 3",
    81: "Auto Arming Started", 82: "Confirmed Alarm", 83: "Prox Tag",
    84: "Access Code Changed/Deleted", 85: "Arm Failed", 86: "Log Cleared", 87: "iD Loop Shorted",
    88: "Communication Port", 89: "TAG System Exit (Batt. OK)", 90: "TAG System Exit (Batt. LOW)",
    91: "TAG System Entry (Batt. OK)", 92: "TAG System Entry (Batt. LOW)",
    93: "Microphone Activated", 94: "AV Cleared Down", 95: "Monitored Alarm",
    96: "Expander Low Voltage", 97: "Supervision Fault", 98: "PA from Remote FOB",
    99: "RF Device Low Battery", 100: "Site Data Changed", 101: "Radio Jamming",
    104: "Zone Fault", 105: "Zone Masked", 107: "PSU AC Fail", 109: "PSU Low Output Fail",
    110: "PSU Tamper", 121: "GSM Tamper",
}


def crc8(data: bytes, crc: int = 0xFF) -> int:
    for b in data:
        crc ^= b
        for _ in range(8):
            crc = ((crc << 1) ^ 0x85) & 0xFF if crc & 0x80 else (crc << 1) & 0xFF
    return crc


def command(seq: int, cmd: int, body: bytes = b"") -> bytes:
    payload = bytes([cmd]) + body
    head = b"tC" + bytes([len(payload) + 5, seq & 0xFF]) + payload
    return head + bytes([crc8(head)])


# ------------------------------------------------------------------------------------- parsing
@dataclass(frozen=True)
class Frame:
    kind: str  # "R" response | "M" message | "C" command (never expected from the panel)
    seq: int
    payload: bytes


@dataclass(frozen=True)
class Hangup:
    """'+++': the panel dropping the session (idle for 60 s, or a modem-style hangup)."""


class Parser:
    """Turns the byte stream into Frames. Skips noise and frames with a bad CRC."""

    MAX_FRAME = 200

    def __init__(self) -> None:
        self.buf = b""
        self.dropped = 0  # bytes skipped while resyncing, for logging

    def feed(self, data: bytes) -> list[Frame | Hangup]:
        self.buf += data
        out: list[Frame | Hangup] = []
        while self.buf:
            # Skip to the next possible start: 't' (a frame) or '+' (maybe '+++').
            starts = [i for i in (self.buf.find(b"t"), self.buf.find(b"+")) if i >= 0]
            if not starts:
                self._drop(len(self.buf))
                break
            self._drop(min(starts))
            if len(self.buf) < 3:
                break
            if self.buf[:1] == b"+":
                if self.buf.startswith(b"+++"):
                    out.append(Hangup())
                    self.buf = self.buf[3:]
                else:
                    self._drop(1)
                continue
            kind, length = self.buf[1:2], self.buf[2]
            if kind not in (b"R", b"M", b"C") or not 5 <= length <= self.MAX_FRAME:
                self._drop(1)
                continue
            if len(self.buf) < length:
                break
            raw = self.buf[:length]
            if crc8(raw[:-1]) != raw[-1]:
                self._drop(1)
                continue
            self.buf = self.buf[length:]
            out.append(Frame(kind.decode(), raw[3], raw[4:-1]))
        return out

    def _drop(self, n: int) -> None:
        self.dropped += n
        self.buf = self.buf[n:]


# ------------------------------------------------------------------------------------ messages
@dataclass(frozen=True)
class ZoneState:
    raw: int

    @property
    def condition(self) -> str:
        return ("secure", "active", "tamper", "short")[self.raw & 0x3]

    @property
    def active(self) -> bool:
        return self.raw & 0x3 == 1

    def attributes(self) -> dict:
        r = self.raw
        return {
            "condition": self.condition,
            "fault": bool(r & 1 << 2),
            "failed_test": bool(r & 1 << 3),
            "alarmed": bool(r & 1 << 4),
            "bypassed": bool(r & 0x60),  # manual (bit 5) or auto (bit 6)
            "masked": bool(r & 1 << 7),
        }


@dataclass(frozen=True)
class ZoneEvent:
    zone: int
    state: ZoneState


@dataclass(frozen=True)
class AreaEvent:
    area: int
    state: str  # an AREA_STATES value, or "unknown_<n>"


@dataclass(frozen=True)
class UserEvent:
    user: int
    method: str  # code | tag | code+tag


@dataclass(frozen=True)
class LogEvent:
    code: int
    name: str
    group: int
    parameter: int  # often the zone or user number
    areas: int  # bitmap
    timestamp: str  # panel clock, "YYYY-MM-DD HH:MM:SS"


@dataclass(frozen=True)
class OtherMessage:
    payload: bytes


Message = ZoneEvent | AreaEvent | UserEvent | LogEvent | OtherMessage


def decode_message(payload: bytes) -> Message:
    if not payload:
        return OtherMessage(payload)
    kind, body = payload[0], payload[1:]
    if kind == Msg.ZONE and len(body) in (2, 3):
        zone = body[0] if len(body) == 2 else body[0] | body[1] << 8
        return ZoneEvent(zone, ZoneState(body[-1]))
    if kind == Msg.AREA and len(body) >= 2:
        return AreaEvent(body[0], AREA_STATES.get(body[1], f"unknown_{body[1]}"))
    if kind == Msg.USER and len(body) >= 2:
        return UserEvent(body[0], {0: "code", 1: "tag", 2: "code+tag"}.get(body[1], str(body[1])))
    if kind == Msg.LOG and len(body) in (8, 9):  # 9 on 168-zone panels (two area bytes)
        areas = body[3] | (body[8] << 8 if len(body) == 9 else 0)
        return LogEvent(body[0], LOG_EVENTS.get(body[0], f"Event {body[0]}"), body[1] & 0x3F,
                        body[2], areas, log_timestamp(body[4:8]))
    return OtherMessage(payload)


def log_timestamp(b: bytes) -> str:
    t = int.from_bytes(b, "little")
    return "%04d-%02d-%02d %02d:%02d:%02d" % (
        2000 + (t >> 26 & 63), t >> 12 & 15, t >> 21 & 31, t >> 16 & 31, t >> 6 & 63, t & 63)


# ----------------------------------------------------------------------------------- responses
@dataclass(frozen=True)
class PanelInfo:
    model: str
    zones: int
    firmware: str


def parse_identification(data: bytes) -> PanelInfo:
    """'Elite 64     ENG->SW V6.06.02LS1' -> model, zone count, firmware."""
    words = data.decode("ascii", "replace").split()
    n = next((i for i, w in enumerate(words) if w.isdigit()), None)
    if n is None:
        return PanelInfo(model=" ".join(words[:-1]), zones=0, firmware=words[-1] if words else "")
    return PanelInfo(model=" ".join(words[: n + 1]), zones=int(words[n]), firmware=words[-1])


@dataclass(frozen=True)
class ZoneDetails:
    zone_type: int
    areas: int
    name: str

    @property
    def used(self) -> bool:
        return self.zone_type != 0


def parse_zone_details(data: bytes, area_bytes: int = 1) -> ZoneDetails:
    name = data[1 + area_bytes:].replace(b"\0", b" ").decode("ascii", "replace").strip()
    return ZoneDetails(data[0], int.from_bytes(data[1:1 + area_bytes], "little"), name)


@dataclass(frozen=True)
class Power:
    panel_voltage: float
    battery_voltage: float
    panel_current_ma: int
    battery_current_ma: int


def parse_power(data: bytes) -> Power:
    ref, sys_v, bat_v, sys_i, bat_i = data[:5]
    return Power(round(13.7 + (sys_v - ref) * 0.07, 2), round(13.7 + (bat_v - ref) * 0.07, 2),
                 sys_i * 9, bat_i * 9)


def area_bitmap(area: int, size: int = 1) -> bytes:
    return (1 << (area - 1)).to_bytes(size, "little")


@dataclass(frozen=True)
class AreaFlags:
    """A GET_AREA_FLAGS reply from flag 0, for reading one area's flags."""
    data: bytes
    size: int = 1  # bytes per area bitmap

    def __contains__(self, key: tuple[int, int]) -> bool:  # (flag, area) in flags
        flag, area = key
        chunk = self.data[flag * self.size:(flag + 1) * self.size]
        return len(chunk) == self.size and bool(int.from_bytes(chunk, "little") >> (area - 1) & 1)

    @property
    def complete(self) -> bool:
        return len(self.data) == AREA_FLAG_COUNT * self.size

    def state(self, area: int) -> str:
        """The area's HA state. An exit delay sets Exit (or Part Arming) before Armed; after a full
        arm, Exit can stay set a moment longer, so Armed wins."""
        def on(*flags: int) -> bool:
            return any((f, area) in self for f in flags)
        if on(FLAG_ALARM):
            return "triggered"
        if on(FLAG_ENTRY, FLAG_SECOND_ENTRY):
            return "pending"
        if on(FLAG_EXIT, FLAG_PART_ARMING) and not on(FLAG_ARMED):
            return "arming"
        if on(FLAG_PART_ARMED):
            return "armed_home"
        if on(FLAG_ARMED, FLAG_FULL_ARMED, FLAG_FORCE_ARMED):
            return "armed_away"
        return "disarmed"


def parse_user_name(data: bytes) -> str | None:
    """A user's name from a GET_USER reply; None for a NAK. The rest of the reply (the code) is
    never decoded."""
    if len(data) <= USER_NAME_LENGTH:
        return None
    return data[:USER_NAME_LENGTH].replace(b"\0", b" ").decode("ascii", "replace").strip() or None
