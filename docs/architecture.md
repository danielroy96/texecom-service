# How texecom-service works

The service sits between a Texecom Premier Elite panel and everything that wants to talk to it. It owns the only connection to the panel, through an ESP32 bridge on one of the panel's COM ports, and shares it out: live state to Home Assistant over MQTT, and an HTTP API (the gateway) for [texecom-dashboard](https://github.com/danielroy96/texecom-dashboard).

## How it talks to the panel

The COM port is set to **No Module Fitted**, at 19200 baud, **8N2**. With one stop bit the panel rejects every frame. On that port the panel speaks two protocols, and **both share one connection**:

| | Connect (`internal/connect`) | UDL (`internal/udl`) |
|---|---|---|
| For | Live state and control: zones, areas, arm/disarm, power, pushed events | The panel's memory: its settings and its event log |
| Framing | `t`, type, length, sequence, payload, CRC-8 | length, body, checksum (bytes sum to `0xFF`) |
| Session | Logged in all the time; the panel hangs up after 60 s idle | Logged in on first use; heartbeats keep it for 5 min after the last request |

### The bridge transport (`bridge.transport`)

| | `esphome_api` | `tcp` (default) |
|---|---|---|
| Bridge firmware | ESPHome `serial_proxy` | ESPHome `stream_server`, or any raw TCP ↔ serial bridge |
| Port | 6053 (ESPHome's native API) | 10001 |
| Encrypted | Yes: Noise, with the bridge's `api.encryption.key` (`ESPHOME_API_KEY`) | No: the UDL password crosses the network in clear |
| Other clients | Need the key, and can't take the port while the service holds it | Any LAN device can connect, sees the traffic, and breaks the session |

`internal/esphomeapi` implements just enough of ESPHome's native API: the Noise handshake, hello, device info, the serial proxy messages, ping and disconnect. It hands the service a `net.Conn`, so nothing above it changes. `serial_proxy` is experimental in ESPHome. Before flashing the bridge with a newer ESPHome, check its `api.proto` for changes to those messages. Tested against ESPHome 2026.11.2's own API code, built for the `host` platform, with a pty for the UART.

If another API client holds the serial proxy, the service logs an error and keeps retrying. Home Assistant only takes one if an integration asks it to.

**One goroutine owns the link** (`internal/link`). Every Connect command and UDL request goes through it, one at a time, by priority:

1. **High:** arm, disarm, reset, and writes.
2. **Normal:** state refreshes, keep-alives and small reads.
3. **Low:** bulk reads and heartbeats.

So an arm never waits behind a backup. A reader goroutine separates the replies from the Connect messages the panel pushes between them.

Tested on an Elite 64, firmware V6.06.02, on 2026-12-03:

- UDL reads take up to 248 bytes at a time (the frame's length is one byte), and the service asks for 248. Writes send up to 240: they're a few bytes each, so the margin costs nothing.
- A UDL request costs about 27 ms on top of its bytes, which go at about 1.7 bytes a millisecond (19200 baud 8N2): through the gateway on 2026-12-22, a 1-byte read took 27 ms and a 248-byte one 173 ms, with some much slower (100-300 ms) as the bridge's Wi-Fi delays them. So many small requests cost more than reading through a gap: the cache (`internal/panelmem`) reads in one request any wanted bytes under 128 bytes apart.

A Connect request costs about 0.31 s on the test panel, whatever its size (from the service's startup log, 2026-12-20): the panel runs a Connect command only when a timer that every received byte restarts has run out (firmware 0xFA6E6), and a UDL request as soon as it's complete. So reads that only show the panel's state (`GET /v1/alerts`, `chime`, `clock`, the tests' flags and the virtual keypad's screen) use live memory while a UDL login is up, where the address has been checked against Connect's reply on that exact firmware (`memmap.LiveStateFor`), and Connect otherwise. They never log in. Commands, and the checks before and after them, use Connect alone.

For the same reason, the session reads as little as it can before it comes up: it logs in, reads the panel's identity, subscribes to events, and reads the zones' and areas' state and the power. The zones' details come from `data_dir` (`zones.json`) and are read again behind the session; the output locations are read just after it.

The config cache keeps what's been read in 16-byte blocks until the service stops. A write, or a change the panel logs, marks it stale rather than dropping it: reads that decide something go back to the panel, and the dashboard's `?stale=1` reads show the older bytes at once while the resource is read again behind them (`internal/api/configcache.go`). At startup it's filled from the latest snapshot, if it's of the same model and firmware, leaving out the ranges a snapshot masks; those bytes count as stale.
- Config memory is 32 KB and repeats above 0x8000.
- A UDL login can add a "Download Start" entry to the panel's log, though not every time: 3 of 7 test logins did, and the first live one from the gateway didn't. Why isn't known.

## The memory map (`internal/memmap`)

The panel's settings are raw bytes in config memory. The memory map says where each one lives and what it means: zones, areas and their options, users, keypads, expanders, wireless devices, outputs, system timers, config and options, text, communications, and the three logs (system, mandatory and alarm). [memory-map.md](memory-map.md) covers every region of memory, mapped or not, with the evidence for each. Each field has a type, its allowed values, help text, the manual's name for it (`ref`, such as "System config 37"), a section, and a status:

- **verified:** checked against the real panel, by matching what Connect reports or changing it at the keypad and diffing memory.
- **derived:** placed on another model from Wintex's tables of where each model keeps its settings (`internal/memmap/derived.go`), cross-checked against Wintex's default images but not against a real panel of that model. Written only with `gateway.writes_unverified`.
- **inferred:** decoded from the panel's memory against the installation manual (INS176) and the Elite 24 layout in pialarm's Wintex captures. Read-only until checked.

Codes, tag and keyfob IDs and the UDL and GPRS passwords are fields of kind `secret`: answers and backups hold them, and apps hide them until asked. The Unique ID, a second code table and module PINs are ranges the map marks secret but no field covers: they're in backups, and the service never writes them. `gateway.protected` keeps chosen ranges out of all of it. [SECURITY.md](../SECURITY.md) says what that means for the gateway token.

**How fields get verified:** snapshot config memory (`POST /v1/raw/read`, all 32 KB), change settings at the keypad (installation manual INS176 for the keys), snapshot again, and diff. Every changed byte should be one you predicted. Then change them back and check memory returns to the first snapshot. On 2026-12-03 this confirmed, on an Elite 64 (V6.06.02):
- zone chime, areas, wiring, both attribute screens, and the 32-character zone text;
- keypad areas, options and speaker volume (stored one less than the keypad shows).

On 2026-12-05, with the engineer menu driven from the virtual keypad (each screen read back before the next key) and memory read straight after each save, it confirmed area A's entry 2, second entry, bell delay, bell duration, comms delay and part arm bell delay, and its arming mode. It also showed two earlier guesses were wrong: the arming mode is at 0x0D28 and the part arm bell delay at 0x1830 (once taken for arm suites, which aren't mapped now).

The same evening, all 38 system timers were walked and 34 of them changed and set back the same way (the four left alone are communications timers and the service interval). That added the three seismic timers and corrected eleven units.

Reading the keypad also confirmed that attribute and option screens are 8 flags (key *n* = bit *n*−1). On wireless (Ricochet) zones, the wiring byte has bit 7 set and holds the device mode. Only Ricochet "Hybrid" mode is still unconfirmed.

Each programming session also logs "Site Data Changed" in the mandatory log (moving its pointer at 0x1FC8), updates the Ricochet records near 0x5520, and adds log entries. Exclude those when diffing. Just after the engineer menu, the panel ignores UDL until the engineer logs off at the keypad.

The map is served at `/v1/schema`, and texecom-dashboard builds its forms from it. Besides the fields themselves, the schema says what each option means (`option_help`), which setting names an option (`option_names`: area A's text for option A), and which setting elsewhere decides whether a field is used at all (`used_if`: an area's bell times only with System config 05 at Area bell time), and which setting of the same item does (`used_when`: an area's exit delay only when it arms by Timed exit or Deferred). What the panel's numbers mean for the service's own checks (the zone types that stop an arm, the user options a code needs) is in the map's `Rules`, not the API.

Which panels have a map is in the README's [Which panels](../README.md#which-panels). On a panel with none, the config endpoints answer `501`.

## Code layout

```
cmd/texecom-service   the service
cmd/fake-panel        the simulator, standalone
cmd/memwatch          prints changing bytes in the panel's memory, for mapping
internal/connect      Connect protocol: frames, messages, replies, tables
internal/udl          UDL protocol: frames, reads, writes
internal/link         the bridge connection: shared-line parser, prioritised sender
internal/esphomeapi   the encrypted transport: ESPHome serial_proxy over the native API
internal/panel        the Connect session (session.go), state (state.go), Home Assistant (mqtt.go),
                      and what the gateway asks of it (gateway.go)
internal/mqttclient   MQTT (Eclipse Paho), optionally over TLS (mqtt.tls)
internal/codeguard    wrong-code counting and lockouts, for the app's codes and ALARM_CODE
internal/panelmem     UDL login, heartbeats, cached reads, writes
internal/memmap       the memory map, and field encoding
internal/api          the gateway HTTP API
internal/history      the event log archive, config snapshots and zone activity (data_dir)
internal/fakepanel    the simulated panel
```
