"""Texecom Simple Protocol <-> MQTT, with Home Assistant discovery.

One TCP connection to the ESP32 bridge (a transparent serial server on the panel's COM port, set to
Crestron mode). Zones become binary sensors and each configured area an alarm panel. Secrets come
from the environment: UDL_PASSWORD, MQTT_PASSWORD, ALARM_CODE (disarming from HA needs it; without
it, disarm requests are refused).
"""
from __future__ import annotations

import asyncio
import hmac
import json
import logging
import os
import signal
import sys
import time
from dataclasses import dataclass

import paho.mqtt.client as mqtt
import yaml

from . import protocol as p
from .state import UNKNOWN, Area

log = logging.getLogger("texecom")

STATUS_INTERVAL_S = 60.0  # ASTATUS: heartbeat and missed-event check
ALIVE_TIMEOUT_S = 180.0  # no answer from the panel for this long → unavailable
QUIET_AFTER_SESSION_S = 40.0  # the panel holds the text feed back for ~30 s after a logout
LOGIN_REPLY_S = 3.0
COMMAND_REPLY_S = 5.0
RECONNECT_MAX_S = 60.0
# A repeat of the command that last succeeded for an area, within this window, is dropped (a double
# tap, or the dashboard resending). Each extra session silences the panel's event feed for ~30 s.
DUPLICATE_WINDOW_S = 60.0


def is_duplicate(last: tuple[str, float] | None, action: str, now: float) -> bool:
    """True if `action` is what last succeeded for the area, and recently.

    Only the most recent success counts, so disarm, arm, disarm within the window all run.
    It never looks at the area's state: that can be stale, and skipping a real disarm is worse
    than running a duplicate.
    """
    return last is not None and last[0] == action and now - last[1] < DUPLICATE_WINDOW_S


@dataclass
class Command:
    area: int
    action: str  # arm_away | disarm


class Service:
    def __init__(self, cfg: dict, env: dict[str, str]) -> None:
        self.cfg = cfg
        self.udl = env["UDL_PASSWORD"]
        self.alarm_code = env.get("ALARM_CODE", "")
        self.base = cfg["mqtt"].get("topic", "texecom")
        self.disco = cfg["mqtt"].get("discovery_prefix", "homeassistant")
        self.areas = {a["number"]: Area(a["number"]) for a in cfg["areas"]}
        self.area_cfg = {a["number"]: a for a in cfg["areas"]}
        self.zone_cfg: dict[int, dict] = {int(k): v or {} for k, v in (cfg.get("zones") or {}).items()}
        self.zones: dict[int, bool] = {}
        self.announced_zones: set[int] = set()
        self.alive = False
        self.last_heard = 0.0
        self.session_open = False
        self.last_logout = 0.0
        self.writer: asyncio.StreamWriter | None = None
        self.loop: asyncio.AbstractEventLoop | None = None
        self.commands: asyncio.Queue[Command] = asyncio.Queue()
        self.queued: set[tuple[int, str]] = set()  # (area, action) waiting in self.commands
        self.last_done: dict[int, tuple[str, float]] = {}  # area -> (action, when it succeeded)
        self.session_msgs: asyncio.Queue[p.Message] = asyncio.Queue()
        self.mqtt = self._make_mqtt(cfg["mqtt"], env["MQTT_PASSWORD"])

    # ---------------------------------------------------------------- MQTT
    def _make_mqtt(self, mc: dict, password: str) -> mqtt.Client:
        c = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2, client_id=mc.get("client_id", "texecom-mqtt"))
        c.username_pw_set(mc["username"], password)
        c.will_set(f"{self.base}/status", "offline", qos=1, retain=True)
        c.on_connect = self._on_mqtt_connect
        c.on_message = self._on_mqtt_message
        return c

    def _pub(self, topic: str, payload, retain: bool = True) -> None:
        if not isinstance(payload, str):
            payload = json.dumps(payload)
        self.mqtt.publish(topic, payload, qos=1, retain=retain)

    def _device(self) -> dict:
        return {
            "identifiers": ["texecom_panel"],
            "name": self.cfg.get("panel_name", "Texecom alarm"),
            "manufacturer": "Texecom",
            "model": self.cfg.get("panel_model", "Premier Elite"),
        }

    def _availability(self) -> list[dict]:
        return [{"topic": f"{self.base}/status"}]

    def _on_mqtt_connect(self, client, userdata, flags, reason_code, properties) -> None:
        if reason_code.is_failure:
            log.error("MQTT connect failed: %s", reason_code)
            return
        log.info("MQTT connected")
        client.subscribe(f"{self.base}/area/+/set", qos=1)
        for n in self.areas:
            self._announce_area(n)
        self.announced_zones.clear()
        for z in sorted(set(self.zone_cfg) | set(self.zones)):
            self._announce_zone(z)
        self._publish_availability()
        for n, a in self.areas.items():
            if a.state != UNKNOWN:
                self._pub(f"{self.base}/area/{n}/state", a.state)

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
        if len(self.areas) > 1 or ac.get("name"):
            config["name"] = ac.get("name", f"Area {n}")
        if ac.get("entity_id"):
            config["default_entity_id"] = ac["entity_id"]
        self._pub(f"{self.disco}/alarm_control_panel/texecom/area_{n}/config", config)

    def _announce_zone(self, z: int) -> None:
        zc = self.zone_cfg.get(z, {})
        config = {
            "name": zc.get("name", f"Zone {z:03d}"),
            "unique_id": f"texecom_zone_{z:03d}",
            "device": self._device(),
            "availability": self._availability(),
            "state_topic": f"{self.base}/zone/{z:03d}",
            "payload_on": "ON",
            "payload_off": "OFF",
            "device_class": zc.get("device_class", "motion"),
        }
        if zc.get("entity_id"):
            config["default_entity_id"] = zc["entity_id"]  # only applies when HA first creates it
        self._pub(f"{self.disco}/binary_sensor/texecom/zone_{z:03d}/config", config)
        self.announced_zones.add(z)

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
        if area not in self.areas:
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

    # ---------------------------------------------------------------- panel
    def _heard(self) -> None:
        self.last_heard = time.monotonic()
        if not self.alive:
            self.alive = True
            log.info("panel answering")
            self._publish_availability()

    def _handle(self, msg: p.Message) -> None:
        now = time.monotonic()
        if not isinstance(msg, p.Unknown):
            self._heard()
        if self.session_open and isinstance(msg, (p.Reply, p.Frame)):
            self.session_msgs.put_nowait(msg)
            return
        if isinstance(msg, p.ZoneEvent):
            self.zones[msg.zone] = msg.active
            if msg.zone not in self.announced_zones:
                self._announce_zone(msg.zone)
            self._pub(f"{self.base}/zone/{msg.zone:03d}", "ON" if msg.active else "OFF")
        elif isinstance(msg, p.AreaEvent):
            log.info("area %s %s (user %s)", msg.area, msg.kind, msg.user)
            area = self.areas.get(msg.area)
            if area and area.on_event(msg.kind, now):
                self._pub(f"{self.base}/area/{msg.area}/state", area.state)
        elif isinstance(msg, p.CodeEntered):
            for area in self.areas.values():
                area.on_code(now)
        elif isinstance(msg, p.AreaStatus):
            for n, area in self.areas.items():
                if n <= len(msg.armed) and area.on_status(msg.armed[n - 1], now):
                    log.info("area %s now %s (from ASTATUS)", n, area.state)
                    self._pub(f"{self.base}/area/{n}/state", area.state)
        elif isinstance(msg, p.Unknown):
            log.debug("unrecognised: %r", msg.raw)
        else:
            log.debug("outside a session: %r", msg)

    async def _reader(self, reader: asyncio.StreamReader) -> None:
        parser = p.Parser()
        while data := await reader.read(4096):
            for msg in parser.feed(data):
                self._handle(msg)
        raise ConnectionError("bridge closed the connection")

    async def _send(self, data: bytes) -> None:
        assert self.writer is not None
        self.writer.write(data)
        await self.writer.drain()

    async def _expect(self, timeout: float) -> p.Message | None:
        try:
            return await asyncio.wait_for(self.session_msgs.get(), timeout)
        except asyncio.TimeoutError:
            return None

    async def _run_command(self, cmd: Command) -> None:
        self.queued.discard((cmd.area, cmd.action))
        last = self.last_done.get(cmd.area)
        if is_duplicate(last, cmd.action, time.monotonic()):
            log.info("%s area %s: dropped, it already succeeded %.0fs ago",
                     cmd.action, cmd.area, time.monotonic() - last[1])
            return
        wait = self.last_logout + QUIET_AFTER_SESSION_S - time.monotonic()
        if wait > 0:
            log.info("waiting %.0fs for the panel's post-session quiet time", wait)
            await asyncio.sleep(wait)
        while not self.session_msgs.empty():
            self.session_msgs.get_nowait()
        self.session_open = True
        try:
            ok = False
            for attempt in (1, 2):  # the first login after a quiet spell is ignored
                await self._send(p.login(self.udl))
                reply = await self._expect(LOGIN_REPLY_S)
                if isinstance(reply, p.Reply):
                    ok = reply.ok
                    break
            if not ok:
                log.error("%s area %s: login not accepted (%r)", cmd.action, cmd.area, reply)
                return
            await self._send(p.arm(cmd.area) if cmd.action == "arm_away" else p.disarm(cmd.area))
            reply = await self._expect(COMMAND_REPLY_S)
            if isinstance(reply, p.Reply) and reply.ok:
                log.info("%s area %s: OK", cmd.action, cmd.area)
                self.last_done[cmd.area] = (cmd.action, time.monotonic())
                area = self.areas[cmd.area]
                if area.on_own_command(cmd.action, time.monotonic()):
                    self._pub(f"{self.base}/area/{cmd.area}/state", area.state)
            else:
                log.error("%s area %s refused: %r", cmd.action, cmd.area, reply)
        finally:
            await self._send(p.LOGOUT)
            await self._expect(COMMAND_REPLY_S)  # ACK
            self.session_open = False
            self.last_logout = time.monotonic()

    async def _driver(self) -> None:
        """Poll status, run queued commands, and mark the panel unavailable when silent."""
        next_status = 0.0
        while True:
            now = time.monotonic()
            if self.alive and now - self.last_heard > ALIVE_TIMEOUT_S:
                log.warning("panel silent for %.0fs: marking unavailable", now - self.last_heard)
                self.alive = False
                self._publish_availability()
            if not self.commands.empty():
                await self._run_command(self.commands.get_nowait())
                next_status = self.last_logout + QUIET_AFTER_SESSION_S
                continue
            if now >= next_status and now >= self.last_logout + QUIET_AFTER_SESSION_S:
                await self._send(p.STATUS_REQUEST)
                next_status = now + STATUS_INTERVAL_S
            try:
                cmd = await asyncio.wait_for(self.commands.get(), timeout=1.0)
            except asyncio.TimeoutError:
                continue
            self.commands.put_nowait(cmd)

    async def _panel(self) -> None:
        backoff = 2.0
        host, port = self.cfg["bridge"]["host"], int(self.cfg["bridge"]["port"])
        while True:
            try:
                reader, self.writer = await asyncio.wait_for(asyncio.open_connection(host, port), 10)
                log.info("connected to bridge %s:%s", host, port)
                await asyncio.sleep(2)  # early bytes get lost while the bridge sets up
                backoff = 2.0
                tasks = [asyncio.create_task(self._reader(reader)), asyncio.create_task(self._driver())]
                try:
                    done, _ = await asyncio.wait(tasks, return_when=asyncio.FIRST_EXCEPTION)
                finally:
                    # Stop both before the writer goes, so neither touches a closed connection.
                    for t in tasks:
                        t.cancel()
                    await asyncio.gather(*tasks, return_exceptions=True)
                for t in done:
                    if not t.cancelled() and t.exception():
                        raise t.exception()
            except (OSError, ConnectionError, asyncio.TimeoutError) as e:
                log.warning("bridge connection lost: %s (retrying in %.0fs)", e, backoff)
            finally:
                self.session_open = False
                if self.writer:
                    self.writer.close()
                    self.writer = None
                if self.alive:
                    self.alive = False
                    self._publish_availability()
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
