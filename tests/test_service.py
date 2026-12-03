"""The service against a fake panel speaking Connect over a local socket. MQTT is captured in memory."""
import asyncio
import json

import pytest

from texecom_mqtt import connect as c
from texecom_mqtt import service as svc

IDENT = b"Elite 64     ENG->SW V6.06.02LS1"
NAMES = {9: (1, "Front Door"), 10: (3, "Living Room"), 11: (3, "Bedroom"), 12: (3, "Bathroom")}


class FakePanel:
    def __init__(self, password: bytes):
        self.password = password
        self.received: list[int] = []
        self.writer = None
        self.msg_seq = 0
        self.armed = False
        self.alarm = False
        self.open_zones: set[int] = set()
        self.power = bytes.fromhex("b0 ae ad 1c 01")  # 13.56 V, 252 mA: mains on

    def reply(self, seq: int, payload: bytes) -> None:
        head = b"tR" + bytes([len(payload) + 5, seq]) + payload
        self.writer.write(head + bytes([c.crc8(head)]))

    def push(self, payload: bytes) -> None:
        head = b"tM" + bytes([len(payload) + 5, self.msg_seq]) + payload
        self.msg_seq += 1
        self.writer.write(head + bytes([c.crc8(head)]))

    async def handle(self, reader, writer):
        self.writer = writer
        parser = c.Parser()
        while data := await reader.read(1024):
            for f in parser.feed(data):
                cmd, body = f.payload[0], f.payload[1:]
                self.received.append(cmd)
                r = bytes([cmd])
                if cmd == c.Cmd.LOGIN:
                    self.reply(f.seq, r + bytes([c.ACK if body == self.password else c.NAK]))
                elif cmd == c.Cmd.GET_PANEL_IDENTIFICATION:
                    self.reply(f.seq, r + IDENT)
                elif cmd == c.Cmd.SET_EVENT_MESSAGES:
                    self.reply(f.seq, r + bytes([c.ACK]))
                elif cmd == c.Cmd.GET_ZONE_DETAILS:
                    ztype, name = NAMES.get(body[0], (0, ""))
                    self.reply(f.seq, r + bytes([ztype, 1]) + name.encode().ljust(32, b"\0"))
                elif cmd == c.Cmd.GET_ZONE_STATE:
                    self.reply(f.seq, r + bytes(body[1]))
                elif cmd == c.Cmd.GET_AREA_FLAGS:
                    flags = bytearray(c.AREA_FLAG_COUNT)
                    flags[c.FLAG_ARMED] = flags[c.FLAG_FULL_ARMED] = 1 if self.armed else 0
                    flags[c.FLAG_READY] = 0 if self.armed or self.open_zones else 1
                    flags[c.FLAG_ALARM] = flags[c.FLAG_RESET_REQUIRED] = 1 if self.alarm else 0
                    self.reply(f.seq, r + bytes(flags[body[0]:body[0] + body[1]]))
                elif cmd == c.Cmd.GET_SYSTEM_POWER:
                    self.reply(f.seq, r + self.power)
                elif cmd == c.Cmd.GET_USER:
                    name = {2: b"Dan"}.get(body[0], b"")
                    self.reply(f.seq, r + name.ljust(8, b"\0") + b"\x12\x34" + bytes(13))  # code after it
                elif cmd == c.Cmd.RESET_AREAS:
                    self.reply(f.seq, r + bytes([c.ACK]))
                elif cmd == c.Cmd.ARM_AREAS:
                    self.reply(f.seq, r + bytes([c.ACK]))
                    self.push(bytes([c.Msg.AREA, 1, 1]))  # exit delay...
                    self.armed = True
                    self.push(bytes([c.Msg.AREA, 1, 3]))  # ...then armed
                elif cmd == c.Cmd.DISARM_AREAS:
                    if self.alarm and c.Cmd.RESET_AREAS not in self.received:
                        self.reply(f.seq, r + bytes([c.NAK]))  # wants a reset first
                        continue
                    self.reply(f.seq, r + bytes([c.ACK]))
                    self.armed = self.alarm = False
                    self.push(bytes([c.Msg.AREA, 1, 0]))
            await writer.drain()


class FakeMqtt:
    def __init__(self):
        self.published: dict[str, str] = {}
        self.log: list[tuple[str, str]] = []

    def publish(self, topic, payload, qos=0, retain=False):
        self.published[topic] = payload
        self.log.append((topic, payload))


async def until(cond, timeout=5.0):
    end = asyncio.get_running_loop().time() + timeout
    while not cond():
        if asyncio.get_running_loop().time() > end:
            raise AssertionError("timed out")
        await asyncio.sleep(0.02)


@pytest.fixture
def setup(monkeypatch):
    monkeypatch.setattr(svc, "CONNECT_SETTLE_S", 0.0)
    monkeypatch.setattr(svc, "CMD_TIMEOUT_S", 0.5)
    monkeypatch.setattr(svc, "IDLE_INTERVAL_S", 0.1)  # keep-alive refreshes interleave with everything
    monkeypatch.setattr(svc, "POWER_INTERVAL_S", 0.1)

    async def make():
        panel = FakePanel(b"udl123")
        server = await asyncio.start_server(panel.handle, "127.0.0.1", 0)
        port = server.sockets[0].getsockname()[1]
        cfg = {
            "bridge": {"host": "127.0.0.1", "port": port},
            "mqtt": {"host": "unused", "username": "t", "topic": "texecom"},
            "areas": [{"number": 1, "entity_id": "alarm_control_panel.house_alarm"}],
            "zones": {9: {"name": "Front door", "device_class": "door",
                            "entity_id": "binary_sensor.alarm_front_door"}},
        }
        s = svc.Service(cfg, {"UDL_PASSWORD": "udl123", "MQTT_PASSWORD": "x", "ALARM_CODE": "4321"})
        s.mqtt = FakeMqtt()
        s.loop = asyncio.get_running_loop()
        task = asyncio.create_task(s._panel())
        return panel, server, s, task

    return make


def test_session_setup_and_events(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        # Zones from the panel, with config.yml names winning over the panel's.
        z9 = json.loads(pub["homeassistant/binary_sensor/texecom/zone_009/config"])
        z11 = json.loads(pub["homeassistant/binary_sensor/texecom/zone_011/config"])
        assert (z9["name"], z9["device_class"]) == ("Front door", "door")
        assert (z11["name"], z11["device_class"]) == ("Bedroom", "motion")
        assert "homeassistant/binary_sensor/texecom/zone_001/config" not in pub  # unused zone
        assert pub["texecom/zone/011"] == "OFF"
        assert pub["texecom/area/1/state"] == "disarmed"
        assert json.loads(pub["texecom/power"])["battery_voltage"] == 13.49
        assert json.loads(pub["homeassistant/binary_sensor/texecom/zone_011/config"])["device"]["sw_version"] == "V6.06.02LS1"

        panel.push(bytes([c.Msg.ZONE, 11, 0x01]))
        await panel.writer.drain()
        await until(lambda: pub["texecom/zone/011"] == "ON")
        panel.push(bytes([c.Msg.ZONE, 11, 0x02]))  # tamper: not active, but flagged
        await panel.writer.drain()
        await until(lambda: json.loads(pub["texecom/zone/011/attributes"])["condition"] == "tamper")
        assert pub["texecom/zone/011"] == "OFF"

        t = (26 << 26) | (3 << 21) | (1 << 16) | (12 << 12)
        panel.push(bytes([c.Msg.LOG, 99, 1, 11, 1]) + t.to_bytes(4, "little"))
        await panel.writer.drain()
        await until(lambda: "texecom/event" in pub)
        ev = json.loads(pub["texecom/event"])
        assert ev["event_type"] == "rf_device_low_battery"
        # Idle refreshes keep the session alive, alternating zone states and armed flags.
        await until(lambda: panel.received.count(c.Cmd.GET_ZONE_STATE) >= 3
                    and panel.received.count(c.Cmd.GET_AREA_FLAGS) >= 3)
        assert pub["texecom/zone/011"] == "OFF"  # the refresh agrees with the last event
        task.cancel()
        server.close()
    asyncio.run(run())


def test_arm_disarm_and_guards(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        s._enqueue(svc.Command(1, "arm_away"))
        await until(lambda: pub["texecom/area/1/state"] == "armed_away")
        states = [p for t, p in s.mqtt.log if t == "texecom/area/1/state"]
        assert states[-2:] == ["arming", "armed_away"]

        # A repeat right after success is dropped: the panel sees one ARM.
        s._enqueue(svc.Command(1, "arm_away"))
        await asyncio.sleep(0.3)
        assert panel.received.count(c.Cmd.ARM_AREAS) == 1

        # Disarm from MQTT needs the code; the wrong one never reaches the panel.
        class Msg:
            topic = "texecom/area/1/set"
            payload = b'{"action": "DISARM", "code": "0000"}'
        s._on_mqtt_message(None, None, Msg())
        await asyncio.sleep(0.3)
        assert c.Cmd.DISARM_AREAS not in panel.received
        Msg.payload = b'{"action": "DISARM", "code": "4321"}'
        s._on_mqtt_message(None, None, Msg())
        await until(lambda: pub["texecom/area/1/state"] == "disarmed")
        assert panel.received.count(c.Cmd.DISARM_AREAS) == 1
        task.cancel()
        server.close()
    asyncio.run(run())


def test_wrong_udl_password_is_not_a_session(setup):
    async def run():
        panel, server, s, task = await setup()
        panel.password = b"other"
        await asyncio.sleep(0.5)
        assert s.mqtt.published.get("texecom/status") != "online"
        task.cancel()
        server.close()
    asyncio.run(run())


def log_msg(code: int, group: int, parameter: int = 0) -> bytes:
    t = (26 << 26) | (3 << 21) | (1 << 16) | (12 << 12)
    return bytes([c.Msg.LOG, code, group, parameter, 1]) + t.to_bytes(4, "little")


def test_zone_tamper_fault_and_ready(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        assert pub["texecom/zone/010/tamper"] == "OFF" and pub["texecom/zone/010/fault"] == "OFF"
        cfg = json.loads(pub["homeassistant/binary_sensor/texecom/zone_009_tamper/config"])
        assert cfg["default_entity_id"] == "binary_sensor.alarm_front_door_tamper"
        assert (cfg["device_class"], cfg["entity_category"]) == ("tamper", "diagnostic")
        assert pub["texecom/area/1/ready"] == "ON"
        who = json.loads(pub["homeassistant/sensor/texecom/area_1_changed_by/config"])
        assert who["default_entity_id"] == "sensor.house_alarm_changed_by"
        assert "json_attributes_topic" not in json.loads(pub["homeassistant/alarm_control_panel/texecom/area_1/config"])
        ready = json.loads(pub["homeassistant/binary_sensor/texecom/area_1_ready/config"])
        assert ready["default_entity_id"] == "binary_sensor.house_alarm_ready"
        panel.push(bytes([c.Msg.ZONE, 10, 0x02 | 0x04]))  # tamper + fault
        await panel.writer.drain()
        await until(lambda: pub["texecom/zone/010/tamper"] == "ON" and pub["texecom/zone/010/fault"] == "ON")
        task.cancel()
        server.close()
    asyncio.run(run())


def test_panel_conditions(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        cond = lambda: json.loads(pub["texecom/conditions"])  # noqa: E731
        await until(lambda: cond()["mains"] is True)
        panel.push(log_msg(60, 11))  # panel lid opened
        panel.push(log_msg(99, 20, 11))  # wireless low battery, zone 11
        await panel.writer.drain()
        await until(lambda: cond()["tampers"] == ["Panel Box Tamper"])
        await until(lambda: cond()["faults"] == ["RF Device Low Battery: Bedroom"])
        panel.push(log_msg(60, 12))  # lid closed
        await panel.writer.drain()
        await until(lambda: cond()["tampers"] == [])
        # Mains off: the panel logs it, and the readings agree; only readings say it's back.
        panel.power = bytes.fromhex("b0 a0 a0 00 00")  # 12.72 V, no current
        panel.push(log_msg(47, 20))
        await panel.writer.drain()
        await until(lambda: cond()["mains"] is False and "AC Fail" in cond()["faults"])
        panel.power = bytes.fromhex("b0 ae ad 1c 01")
        await until(lambda: cond()["mains"] is True and "AC Fail" not in cond()["faults"])
        task.cancel()
        server.close()
    asyncio.run(run())


def test_conditions_survive_a_restart(setup):
    async def run():
        panel, server, s, task = await setup()
        s._restore_conditions({"mains": True, "tampers": [], "faults": ["Supervision Fault: Bedroom"]})
        s._restore_conditions({"faults": ["something stale"]})  # only the first copy counts
        assert s.faults == {"Supervision Fault: Bedroom"}
        task.cancel()
        server.close()
    asyncio.run(run())


def test_changed_by(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        attrs = lambda: json.loads(pub.get("texecom/area/1/attributes", "{}"))  # noqa: E731
        # Dan arms at the keypad: his code, then the exit delay.
        panel.push(bytes([c.Msg.USER, 2, 0]))
        await panel.writer.drain()
        await until(lambda: s.users.get(2) == "Dan")
        panel.armed = True
        panel.push(bytes([c.Msg.AREA, 1, 1]))
        await panel.writer.drain()
        await until(lambda: attrs().get("changed_by") == "Dan")
        panel.push(bytes([c.Msg.AREA, 1, 3]))
        await panel.writer.drain()
        await until(lambda: pub["texecom/area/1/state"] == "armed_away")
        assert attrs()["changed_by"] == "Dan"  # kept through arming -> armed
        # HA disarms.
        s.last_user = None
        s._enqueue(svc.Command(1, "disarm"))
        await until(lambda: pub["texecom/area/1/state"] == "disarmed")
        assert attrs()["changed_by"] == "Home Assistant"
        task.cancel()
        server.close()
    asyncio.run(run())


def test_disarm_after_alarm_resets_first(setup):
    async def run():
        panel, server, s, task = await setup()
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        panel.armed = panel.alarm = True
        panel.push(bytes([c.Msg.AREA, 1, 5]))
        await panel.writer.drain()
        await until(lambda: pub["texecom/area/1/state"] == "triggered")
        s._enqueue(svc.Command(1, "disarm"))
        await until(lambda: pub["texecom/area/1/state"] == "disarmed")
        assert panel.received.index(c.Cmd.RESET_AREAS) < panel.received.index(c.Cmd.DISARM_AREAS)
        task.cancel()
        server.close()
    asyncio.run(run())


def test_ready_follows_zone_events_quickly(setup, monkeypatch):
    async def run():
        panel, server, s, task = await setup()
        monkeypatch.setattr(svc, "IDLE_INTERVAL_S", 30.0)  # only the post-event read can update it
        pub = s.mqtt.published
        await until(lambda: pub.get("texecom/status") == "online")
        await until(lambda: pub.get("texecom/area/1/ready") == "ON")
        await asyncio.sleep(0.3)  # let the driver settle into its long idle wait
        panel.open_zones.add(11)
        panel.push(bytes([c.Msg.ZONE, 11, 0x01]))
        await panel.writer.drain()
        await until(lambda: pub["texecom/area/1/ready"] == "OFF", timeout=2.5)
        panel.open_zones.clear()
        panel.push(bytes([c.Msg.ZONE, 11, 0x00]))
        await panel.writer.drain()
        await until(lambda: pub["texecom/area/1/ready"] == "ON", timeout=2.5)
        task.cancel()
        server.close()
    asyncio.run(run())
