"""Texecom Connect protocol <-> MQTT, with Home Assistant discovery.

One TCP connection to the ESP32 bridge, a transparent serial server on the panel's COM port (type
"No Module Fitted", 19200 8N2). The service holds one logged-in Connect session: it subscribes to
zone, area, user and log events, and sends a command at least every 25 s because the panel drops
an idle session after 60 s. Those idle commands also re-read zone states and the armed flags, so
a missed event corrects itself.

Home Assistant gets: an alarm panel per configured area, a binary sensor per used zone (with
tamper/fault/bypass attributes), panel power sensors, and an event entity for the panel's log.
Secrets come from the environment: UDL_PASSWORD, MQTT_PASSWORD, ALARM_CODE (disarming from HA
needs it; without it, disarm requests are refused).
"""
from __future__ import annotations

import asyncio
import hmac
import json
import logging
import os
import re
import signal
import sys
import time
from dataclasses import dataclass

import paho.mqtt.client as mqtt
import yaml

from . import connect as c

log = logging.getLogger("texecom")

CMD_TIMEOUT_S = 2.0  # the protocol spec suggests 2-3 s; a reply can be lost if an event collides
CMD_RETRIES = 3
IDLE_INTERVAL_S = 25.0  # the panel drops a session after 60 s without a command
POWER_INTERVAL_S = 60.0
CONNECT_SETTLE_S = 2.0  # early bytes get lost while the bridge sets up; Texecom asks for >= 0.5 s
RECONNECT_MAX_S = 60.0
# A repeat of the command that last succeeded for an area, within this window, is dropped (a double
# tap, or the dashboard resending).
DUPLICATE_WINDOW_S = 60.0

# Bytes per area bitmap, by panel size (zones).
AREA_BYTES = {12: 1, 24: 1, 48: 1, 64: 1, 88: 1, 168: 2, 640: 8}
# Default HA device class by zone type, when config.yml doesn't say.
ZONE_DEVICE_CLASS = {1: "door", 2: "door", 3: "motion", 4: "window", 9: "smoke", 11: "gas"}


def is_duplicate(last: tuple[str, float] | None, action: str, now: float) -> bool:
    """True if `action` is what last succeeded for the area, and recently.

    Only the most recent success counts, so disarm, arm, disarm within the window all run.
    It never looks at the area's state: that can be stale, and skipping a real disarm is worse
    than running a duplicate.
    """
    return last is not None and last[0] == action and now - last[1] < DUPLICATE_WINDOW_S


def slug(text: str) -> str:
    return re.sub(r"[^a-z0-9]+", "_", text.lower()).strip("_")


EVENT_TYPES = sorted({slug(n) for n in c.LOG_EVENTS.values()})


@dataclass
class Command:
    area: int
    action: str  # arm_away | disarm


class PanelError(Exception):
    pass


class Session:
    """One Connect session: matches responses to our commands, hands messages on."""

    def __init__(self, reader: asyncio.StreamReader, writer: asyncio.StreamWriter, on_message) -> None:
        self.reader, self.writer, self.on_message = reader, writer, on_message
        self.parser = c.Parser()
        self.seq = 0
        self.lock = asyncio.Lock()
        self.pending: tuple[int, int, asyncio.Future] | None = None  # (seq, cmd, future)
        self.last_msg_seq: int | None = None

    async def read_loop(self) -> None:
        while data := await self.reader.read(4096):
            for item in self.parser.feed(data):
                if isinstance(item, c.Hangup):
                    raise ConnectionError("panel ended the session (+++)")
                if item.kind == "R":
                    p = self.pending
                    if p and item.seq == p[0] and item.payload[:1] == bytes([p[1]]) and not p[2].done():
                        p[2].set_result(item.payload[1:])
                    else:
                        log.debug("stray response seq %s: %s", item.seq, item.payload.hex(" "))
                elif item.kind == "M":
                    if item.seq == self.last_msg_seq:
                        continue  # the panel resent it
                    self.last_msg_seq = item.seq
                    self.on_message(c.decode_message(item.payload))
        raise ConnectionError("bridge closed the connection")

    async def request(self, cmd: int, body: bytes = b"") -> bytes:
        async with self.lock:
            seq, self.seq = self.seq, (self.seq + 1) % 256
            frame = c.command(seq, cmd, body)
            fut = asyncio.get_running_loop().create_future()
            self.pending = (seq, cmd, fut)
            try:
                for _ in range(CMD_RETRIES):
                    self.writer.write(frame)
                    await self.writer.drain()
                    try:
                        return await asyncio.wait_for(asyncio.shield(fut), CMD_TIMEOUT_S)
                    except asyncio.TimeoutError:
                        log.debug("no reply to %s (seq %s): resending", c.Cmd(cmd).name, seq)
                raise PanelError(f"no reply to {c.Cmd(cmd).name}")
            finally:
                self.pending = None

    async def acked(self, cmd: int, body: bytes = b"") -> bool:
        reply = await self.request(cmd, body)
        if reply[:1] not in (bytes([c.ACK]), bytes([c.NAK])):
            log.warning("%s: unexpected reply %s", c.Cmd(cmd).name, reply.hex(" "))
        return reply[:1] == bytes([c.ACK])


class Service:
    def __init__(self, cfg: dict, env: dict[str, str]) -> None:
        self.cfg = cfg
        self.udl = env["UDL_PASSWORD"]
        self.alarm_code = env.get("ALARM_CODE", "")
        self.base = cfg["mqtt"].get("topic", "texecom")
        self.disco = cfg["mqtt"].get("discovery_prefix", "homeassistant")
        self.area_cfg = {a["number"]: a for a in cfg["areas"]}
        self.area_state: dict[int, str | None] = {n: None for n in self.area_cfg}
        self.zone_cfg: dict[int, dict] = {int(k): v or {} for k, v in (cfg.get("zones") or {}).items()}
        self.zone_details: dict[int, c.ZoneDetails] = {}
        self.zone_state: dict[int, c.ZoneState] = {}
        self.info: c.PanelInfo | None = None
        self.area_bytes = 1
        self.alive = False
        self.loop: asyncio.AbstractEventLoop | None = None
        self.commands: asyncio.Queue[Command] = asyncio.Queue()
        self.queued: set[tuple[int, str]] = set()  # (area, action) waiting in self.commands
        self.last_done: dict[int, tuple[str, float]] = {}  # area -> (action, when it succeeded)
        self.mqtt = self._make_mqtt(cfg["mqtt"], env["MQTT_PASSWORD"])

    # ---------------------------------------------------------------- MQTT
    def _make_mqtt(self, mc: dict, password: str) -> mqtt.Client:
        cl = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2, client_id=mc.get("client_id", "texecom-mqtt"))
        cl.username_pw_set(mc["username"], password)
        cl.will_set(f"{self.base}/status", "offline", qos=1, retain=True)
        cl.on_connect = self._on_mqtt_connect
        cl.on_message = self._on_mqtt_message
        return cl

    def _pub(self, topic: str, payload, retain: bool = True) -> None:
        if not isinstance(payload, str):
            payload = json.dumps(payload)
        self.mqtt.publish(topic, payload, qos=1, retain=retain)

    def _device(self) -> dict:
        d = {
            "identifiers": ["texecom_panel"],
            "name": self.cfg.get("panel_name", "Texecom alarm"),
            "manufacturer": "Texecom",
            "model": self.info.model if self.info else self.cfg.get("panel_model", "Premier Elite"),
        }
        if self.info:
            d["sw_version"] = self.info.firmware
        return d

    def _availability(self) -> list[dict]:
        return [{"topic": f"{self.base}/status"}]

    def _on_mqtt_connect(self, client, userdata, flags, reason_code, properties) -> None:
        if reason_code.is_failure:
            log.error("MQTT connect failed: %s", reason_code)
            return
        log.info("MQTT connected")
        client.subscribe(f"{self.base}/area/+/set", qos=1)
        self._announce_all()
        self._publish_availability()
        for n, state in self.area_state.items():
            if state:
                self._pub(f"{self.base}/area/{n}/state", state)

    def _announce_all(self) -> None:
        for n in self.area_cfg:
            self._announce_area(n)
        for z in sorted(set(self.zone_cfg) | set(self.zone_details)):
            self._announce_zone(z)
        self._announce_panel()

    def _announce_area(self, n: int) -> None:
        ac = self.area_cfg[n]
        config = {
            "name": None,  # the entity takes the device's name
            "unique_id": f"texecom_area_{n}",
            "device": self._device(),
            "availability": self._availability(),
            "state_topic": f"{self.base}/area/{n}/state",
            "command_topic": f"{self.base}/area/{n}/set",
            "command_template": '{"action": "{{ action }}", "code": "{{ code }}"}',
            "supported_features": ["arm_away"],
            "code": "REMOTE_CODE",
            "code_arm_required": False,
            "code_disarm_required": True,
        }
        if len(self.area_cfg) > 1 or ac.get("name"):
            config["name"] = ac.get("name", f"Area {n}")
        if ac.get("entity_id"):
            config["default_entity_id"] = ac["entity_id"]
        self._pub(f"{self.disco}/alarm_control_panel/texecom/area_{n}/config", config)

    def _zone_name(self, z: int) -> str:
        if self.zone_cfg.get(z, {}).get("name"):
            return self.zone_cfg[z]["name"]
        if z in self.zone_details and self.zone_details[z].name:
            return self.zone_details[z].name
        return f"Zone {z:03d}"

    def _announce_zone(self, z: int) -> None:
        zc = self.zone_cfg.get(z, {})
        ztype = self.zone_details[z].zone_type if z in self.zone_details else 0
        config = {
            "name": self._zone_name(z),
            "unique_id": f"texecom_zone_{z:03d}",
            "device": self._device(),
            "availability": self._availability(),
            "state_topic": f"{self.base}/zone/{z:03d}",
            "json_attributes_topic": f"{self.base}/zone/{z:03d}/attributes",
            "payload_on": "ON",
            "payload_off": "OFF",
            "device_class": zc.get("device_class", ZONE_DEVICE_CLASS.get(ztype, "motion")),
        }
        if zc.get("entity_id"):
            config["default_entity_id"] = zc["entity_id"]  # only applies when HA first creates it
        self._pub(f"{self.disco}/binary_sensor/texecom/zone_{z:03d}/config", config)

    def _announce_panel(self) -> None:
        sensors = [
            ("panel_voltage", "Panel voltage", "voltage", "V", "sensor.alarm_panel_voltage"),
            ("battery_voltage", "Battery voltage", "voltage", "V", "sensor.alarm_battery_voltage"),
            ("panel_current_ma", "Panel current", "current", "mA", "sensor.alarm_panel_current"),
            ("battery_current_ma", "Battery charging current", "current", "mA",
             "sensor.alarm_battery_charging_current"),
        ]
        for key, name, dclass, unit, entity_id in sensors:
            self._pub(f"{self.disco}/sensor/texecom/{key}/config", {
                "name": name,
                "unique_id": f"texecom_{key}",
                "default_entity_id": entity_id,
                "device": self._device(),
                "availability": self._availability(),
                "state_topic": f"{self.base}/power",
                "value_template": f"{{{{ value_json.{key} }}}}",
                "device_class": dclass,
                "unit_of_measurement": unit,
                "state_class": "measurement",
                "entity_category": "diagnostic",
            })
        self._pub(f"{self.disco}/event/texecom/panel_log/config", {
            "name": "Panel event",
            "unique_id": "texecom_panel_log",
            "default_entity_id": "event.alarm_panel_event",
            "device": self._device(),
            "availability": self._availability(),
            "state_topic": f"{self.base}/event",
            "event_types": EVENT_TYPES,
        })

    def _publish_availability(self) -> None:
        self._pub(f"{self.base}/status", "online" if self.alive else "offline")

    def _on_mqtt_message(self, client, userdata, msg) -> None:
        # paho's thread: validate here, hand over to the event loop.
        try:
            area = int(msg.topic.split("/")[-2])
            body = json.loads(msg.payload.decode())
            action = {"ARM_AWAY": "arm_away", "DISARM": "disarm"}[body["action"]]
        except (ValueError, KeyError, json.JSONDecodeError):
            log.warning("ignoring malformed command on %s", msg.topic)
            return
        if area not in self.area_cfg:
            log.warning("ignoring command for unconfigured area %s", area)
            return
        if action == "disarm":
            code = str(body.get("code") or "")
            if not self.alarm_code or not hmac.compare_digest(code, self.alarm_code):
                log.warning("disarm of area %s refused: wrong or missing code", area)
                return
        assert self.loop is not None
        self.loop.call_soon_threadsafe(self._enqueue, Command(area, action))

    def _enqueue(self, cmd: Command) -> None:
        key = (cmd.area, cmd.action)
        if key in self.queued:
            log.info("%s for area %s already queued: dropping the repeat", cmd.action, cmd.area)
            return
        self.queued.add(key)
        log.info("queued %s for area %s", cmd.action, cmd.area)
        self.commands.put_nowait(cmd)

    # ---------------------------------------------------------------- panel -> MQTT
    def _set_area(self, n: int, state: str, why: str) -> None:
        if n not in self.area_state or self.area_state[n] == state:
            return
        log.info("area %s now %s (%s)", n, state, why)
        self.area_state[n] = state
        self._pub(f"{self.base}/area/{n}/state", state)

    def _set_zone(self, z: int, state: c.ZoneState) -> None:
        if z not in self.zone_details and z not in self.zone_cfg:
            return  # unused, or an event during setup before the zone list is read
        old = self.zone_state.get(z)
        if old == state:
            return
        self.zone_state[z] = state
        if old is not None:
            log.info("zone %s %s: %s", z, self._zone_name(z), state.condition)
        self._pub(f"{self.base}/zone/{z:03d}/attributes", state.attributes())
        self._pub(f"{self.base}/zone/{z:03d}", "ON" if state.active else "OFF")

    def _on_message(self, m: c.Message) -> None:
        if isinstance(m, c.ZoneEvent):
            self._set_zone(m.zone, m.state)
        elif isinstance(m, c.AreaEvent):
            self._set_area(m.area, m.state, "event")
        elif isinstance(m, c.LogEvent):
            event = {"event_type": slug(m.name), "name": m.name, "parameter": m.parameter,
                     "areas": m.areas, "panel_time": m.timestamp}
            if m.parameter in self.zone_details and (m.code <= 21 or m.code in (67, 68)):
                event["zone"] = self._zone_name(m.parameter)
            log.info("panel log: %s (parameter %s)", m.name, m.parameter)
            self._pub(f"{self.base}/event", event, retain=False)
        elif isinstance(m, c.UserEvent):
            log.info("user %s logged on by %s", m.user, m.method)
        else:
            log.debug("message: %s", m)

    # ---------------------------------------------------------------- panel session
    async def _setup(self, s: Session) -> None:
        if not await s.acked(c.Cmd.LOGIN, self.udl.encode()):
            raise PanelError("login refused: check the UDL password")
        self.info = c.parse_identification(await s.request(c.Cmd.GET_PANEL_IDENTIFICATION))
        self.area_bytes = AREA_BYTES.get(self.info.zones, 1)
        log.info("panel: %s, %s zones, firmware %s", self.info.model, self.info.zones, self.info.firmware)
        events = c.EVENTS_ZONE | c.EVENTS_AREA | c.EVENTS_USER | c.EVENTS_LOG
        if not await s.acked(c.Cmd.SET_EVENT_MESSAGES, events.to_bytes(2, "little")):
            raise PanelError("panel refused the event subscription")
        if not self.zone_details:  # names and types only change in engineer programming
            for z in range(1, min(self.info.zones, 255) + 1):
                d = c.parse_zone_details(await s.request(c.Cmd.GET_ZONE_DETAILS, bytes([z])), self.area_bytes)
                if d.used:
                    self.zone_details[z] = d
                    log.info("zone %s: %s (%s)", z, d.name, c.ZONE_TYPES.get(d.zone_type, d.zone_type))
        self._announce_all()
        await self._refresh_zones(s)
        await self._refresh_areas(s)
        await self._refresh_power(s)

    async def _refresh_zones(self, s: Session) -> None:
        n = min(self.info.zones, 168)  # the panel returns at most 168 per request
        states = await s.request(c.Cmd.GET_ZONE_STATE, bytes([1, n]))
        for z, raw in enumerate(states[:n], start=1):
            self._set_zone(z, c.ZoneState(raw))

    async def _refresh_areas(self, s: Session) -> None:
        """Reconcile with the armed flags, in case an area event was missed.

        The flag only says armed or not, so it never overrides an exit/entry delay or an alarm.
        """
        data = await s.request(c.Cmd.GET_AREA_FLAGS, bytes([c.AREA_FLAG_ARMED, 1]))
        armed = int.from_bytes(data[: self.area_bytes], "little")
        for n, state in self.area_state.items():
            is_armed = bool(armed >> (n - 1) & 1)
            if is_armed and state in (None, "disarmed"):
                self._set_area(n, "armed_away", "armed flag")
            elif not is_armed and state in (None, "armed_away", "armed_home"):
                self._set_area(n, "disarmed", "armed flag")

    async def _refresh_power(self, s: Session) -> None:
        p = c.parse_power(await s.request(c.Cmd.GET_SYSTEM_POWER))
        self._pub(f"{self.base}/power", p.__dict__)

    async def _run_command(self, s: Session, cmd: Command) -> None:
        self.queued.discard((cmd.area, cmd.action))
        last = self.last_done.get(cmd.area)
        if is_duplicate(last, cmd.action, time.monotonic()):
            log.info("%s area %s: dropped, it already succeeded %.0fs ago",
                     cmd.action, cmd.area, time.monotonic() - last[1])
            return
        mask = c.area_bitmap(cmd.area, self.area_bytes)
        if cmd.action == "arm_away":
            ok = await s.acked(c.Cmd.ARM_AREAS, bytes([c.ARM_FULL]) + mask)
        else:
            ok = await s.acked(c.Cmd.DISARM_AREAS, mask)
        if ok:
            log.info("%s area %s: accepted", cmd.action, cmd.area)
            self.last_done[cmd.area] = (cmd.action, time.monotonic())
        else:
            log.error("%s area %s: refused by the panel (a zone open, or already in that state?)",
                      cmd.action, cmd.area)

    async def _driver(self, s: Session) -> None:
        """Run queued commands; otherwise keep the session alive and re-check state."""
        next_idle = time.monotonic() + IDLE_INTERVAL_S
        next_power = time.monotonic() + POWER_INTERVAL_S
        zones_next = True
        while True:
            try:
                cmd = await asyncio.wait_for(self.commands.get(), max(next_idle - time.monotonic(), 0))
            except asyncio.TimeoutError:
                cmd = None
            if cmd:
                await self._run_command(s, cmd)
            else:
                await (self._refresh_zones(s) if zones_next else self._refresh_areas(s))
                zones_next = not zones_next
                if time.monotonic() >= next_power:
                    await self._refresh_power(s)
                    next_power = time.monotonic() + POWER_INTERVAL_S
            next_idle = time.monotonic() + IDLE_INTERVAL_S

    async def _session(self, reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
        """Set up a session and run it until something fails. Always raises."""
        s = Session(reader, writer, self._on_message)
        tasks = [asyncio.create_task(s.read_loop()), asyncio.create_task(self._setup(s))]
        try:
            done, _ = await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
            for t in done:
                t.result()  # a failed setup or a dropped connection raises here
            self.alive = True
            self._publish_availability()
            log.info("session up: %s zones in use, listening for events", len(self.zone_details))
            tasks[1] = asyncio.create_task(self._driver(s))
            done, _ = await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
            for t in done:
                t.result()
            raise ConnectionError("session ended")
        finally:
            for t in tasks:
                t.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)

    async def _panel(self) -> None:
        backoff = 2.0
        host, port = self.cfg["bridge"]["host"], int(self.cfg["bridge"]["port"])
        while True:
            writer = None
            started = time.monotonic()
            try:
                reader, writer = await asyncio.wait_for(asyncio.open_connection(host, port), 10)
                log.info("connected to bridge %s:%s", host, port)
                await asyncio.sleep(CONNECT_SETTLE_S)
                await self._session(reader, writer)
            except (OSError, ConnectionError, asyncio.TimeoutError, PanelError) as e:
                log.warning("panel session ended: %s", e)
            finally:
                if writer:
                    writer.close()
                if self.alive:
                    self.alive = False
                    self._publish_availability()
            if time.monotonic() - started > 300:
                backoff = 2.0  # the session had been up a while: retry promptly
            log.info("reconnecting in %.0fs", backoff)
            await asyncio.sleep(backoff)
            backoff = min(backoff * 2, RECONNECT_MAX_S)

    async def run(self) -> None:
        self.loop = asyncio.get_running_loop()
        mc = self.cfg["mqtt"]
        self.mqtt.connect_async(mc["host"], int(mc.get("port", 1883)), keepalive=60)
        self.mqtt.loop_start()
        try:
            await self._panel()
        finally:
            self._pub(f"{self.base}/status", "offline")
            self.mqtt.loop_stop()
            self.mqtt.disconnect()


def main() -> None:
    logging.basicConfig(
        level=os.environ.get("LOG_LEVEL", "INFO"),
        format="%(asctime)s %(levelname)s %(message)s",
        stream=sys.stdout,
    )
    with open(os.environ.get("CONFIG", "/config/config.yml")) as f:
        cfg = yaml.safe_load(f)
    for key in ("UDL_PASSWORD", "MQTT_PASSWORD"):
        if not os.environ.get(key):
            sys.exit(f"{key} is not set")
    if not os.environ.get("ALARM_CODE"):
        log.warning("ALARM_CODE not set: disarming from Home Assistant is disabled")
    service = Service(cfg, dict(os.environ))
    loop = asyncio.new_event_loop()
    for sig in (signal.SIGTERM, signal.SIGINT):
        loop.add_signal_handler(sig, lambda: [t.cancel() for t in asyncio.all_tasks(loop)])
    try:
        loop.run_until_complete(service.run())
    except asyncio.CancelledError:
        pass


if __name__ == "__main__":
    main()
