# texecom-service

Talks to a Texecom Premier Elite alarm panel through an ESP32 serial bridge on one of its COM ports, and:

- **Home Assistant over MQTT:** an alarm panel per area, a sensor per zone (with tamper and fault), panel power and conditions, the panel's event log, and (with `gateway.clock`) a Set panel clock button. Discovery is automatic.
- **The panel gateway:** an HTTP API for [texecom-dashboard](https://github.com/danielroy96/texecom-dashboard). It serves live state and events, the panel's stored event log, and its settings as typed, documented fields that can be read and (when turned on) changed safely.
- **History the panel doesn't keep:** every event-log entry, kept after the panel has overwritten it, and snapshots of the panel's settings with a readable "what changed" between any two (see [History](#history-data_dir)).

Written in Go: one static binary in a distroless image. The bridge is an ESP32 running ESPHome on one of the panel's COM ports: [texecom-esp32](https://github.com/danielroy96/texecom-esp32) has the config, the wiring and the panel settings it needs.

### Which panels

| Panel | Firmware | Live state, Home Assistant | Settings |
|---|---|---|---|
| Premier Elite 64 | V6.06 | Yes | Verified on a real panel: read and change |
| Premier Elite 64 | other versions | Yes | Read-only: the map wasn't checked on that firmware (`"match": "compatible"`) |
| Premier Elite 24, 48, 88, 168 | V6.06 | Yes | Placed from Wintex's own tables (`derived`): read, and changed only with `gateway.writes_unverified` |
| Premier Elite 640 | V6.06 | Yes | As the 24-168, with fewer settings placed so far |
| Any other Premier Elite | | Should work: Connect is the same | None yet (`501`) |

If you run it on a panel other than an Elite 64, a snapshot diff after changing a setting at the keypad (see "How fields get verified" below) is the most useful thing to send back.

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

- UDL reads take up to 248 bytes at a time; we use 240.
- Config memory is 32 KB and repeats above 0x8000.
- A UDL login can add a "Download Start" entry to the panel's log, though not every time: 3 of 7 test logins did, and the first live one from the gateway didn't. Why isn't known.

## The memory map (`internal/memmap`)

The panel's settings are raw bytes in config memory. The memory map says where each one lives and what it means: zones, areas and their options, users, keypads, expanders, wireless devices, outputs, system timers, config and options, text, communications, and the three logs (system, mandatory and alarm). [docs/memory-map.md](docs/memory-map.md) covers every region of memory, mapped or not, with the evidence for each. Each field has a type, its allowed values, help text, the manual's name for it (`ref`, such as "System config 37"), a section, and a status:

- **verified:** checked against the real panel, by matching what Connect reports or changing it at the keypad and diffing memory.
- **derived:** placed on another model from Wintex's tables of where each model keeps its settings (`internal/memmap/derived.go`), cross-checked against Wintex's default images but not against a real panel of that model. Written only with `gateway.writes_unverified`.
- **inferred:** decoded from the panel's memory against the installation manual (INS176) and the Elite 24 layout in pialarm's Wintex captures. Read-only until checked.

Secrets never leave the service: codes, tag IDs and keyfob IDs decode to "is one set", and the UDL password, the Unique ID, a second code table and module PINs are protected ranges in the map itself.

**How fields get verified:** snapshot config memory (`POST /v1/raw/read`, all 32 KB), change settings at the keypad (installation manual INS176 for the keys), snapshot again, and diff. Every changed byte should be one you predicted. Then change them back and check memory returns to the first snapshot. On 2026-12-03 this confirmed, on the lab's Elite 64:
- zone chime, areas, wiring, both attribute screens, and the 32-character zone text;
- keypad areas, options and speaker volume (stored one less than the keypad shows).

On 2026-12-05, with the engineer menu driven from the virtual keypad (each screen read back before the next key) and memory read straight after each save, it confirmed area A's entry 2, second entry, bell delay, bell duration, comms delay and part arm bell delay, and its arming mode. It also showed two earlier guesses were wrong: the arming mode is at 0x0D28 and the part arm bell delay at 0x1830 (once taken for arm suites, which aren't mapped now).

The same evening, all 38 system timers were walked and 34 of them changed and set back the same way (the four left alone are communications timers and the service interval). That added the three seismic timers and corrected eleven units.

Reading the keypad also confirmed that attribute and option screens are 8 flags (key *n* = bit *n*−1). On wireless (Ricochet) zones, the wiring byte has bit 7 set and holds the device mode. Only Ricochet "Hybrid" mode is still unconfirmed.

Each programming session also logs "Site Data Changed" in the mandatory log (moving its pointer at 0x1FC8), updates the Ricochet records near 0x5520, and adds log entries. Exclude those when diffing. Just after the engineer menu, the panel ignores UDL until the engineer logs off at the keypad.

The map is served at `/v1/schema`, and texecom-dashboard builds its forms from it. Besides the fields themselves, the schema says what each option means (`option_help`), which setting names an option (`option_names`: area A's text for option A), and which setting elsewhere decides whether a field is used at all (`used_if`: an area's bell times only with System config 05 at Area bell time). What the panel's numbers mean for the service's own checks (the zone types that stop an arm, the user options a code needs) is in the map's `Rules`, not the API.

Which panels have a map is in [Which panels](#which-panels). On a panel with none, the config endpoints answer `501`.

## The gateway API (`internal/api`)

It starts only when `GATEWAY_TOKEN` is set. Every request except `/healthz` needs `Authorization: Bearer <GATEWAY_TOKEN>`.

Anything that changes the panel or presses its keys takes one action lock, so two never interleave. A request that finds it held waits up to 5 seconds, then gets `409` `busy` with `"busy_with"` naming what's running (a keypress or keypad message doesn't wait at all).

| Request | Returns |
|---|---|
| `GET /healthz` | `{"ok": true, "link": true}` |
| `GET /v1/panel` | Model, firmware, link and UDL status, the memory map in use, whether writes are on |
| `GET /v1/state` | Areas, zones (with live state), users' names, power, conditions |
| `GET /v1/events` | Server-sent events: `zone`, `area`, `user`, `log`, `power` |
| `GET /v1/schema` | Resources and fields: kinds, options, ranges, help, status, `writable`, `option_help`, `option_names`, `used_if`; and `"match"`: `exact`, or `compatible` (another firmware: nothing is writable) |
| `GET /v1/config/{resource}` | Every item, decoded: `{"items": [{"number": 9, "values": {"name": "Front Door", "type": 1, …}}]}` |
| `GET /v1/config/{resource}/{n}` | One item. Add `?fresh=1` to skip the 1-minute cache |
| `PATCH /v1/config/{resource}/{n}` | `{"values": {"name": "Hall door"}, "expect": {"name": "Front Door"}, "by": "<who>"}` → the item as it now reads, with `"changed"`. With `data_dir`, each write is journalled (old and new bytes) before it's sent, and refused if it can't be |
| `GET /v1/writes` | The write journal, newest first: `{"id", "time", "resource", "number", "fields", "address", "old", "new", "by"}` (bytes as hex), so any write can be undone exactly |
| `POST /v1/writes/undo-group` | `{"group": "...", "by": "<who>"}` undoes every write a restore made (its `"group"`), newest first, with the same checks as a single undo. It stops at the first that can't be undone (`"stopped_at"`, with what it had undone) |
| `POST /v1/writes/{id}/undo` | `{"by": "<who>"}` puts that write's old bytes back, with a PATCH's checks (writes on, every area disarmed, the fields still writable), and only if the panel still holds exactly what it sent (`409` `changed_since` otherwise; `409` `not_sent` for a write that failed). The undo is journalled, with `undo_of` |
| `GET /v1/log?log=system` | One of the panel's logs (`system`, `mandatory`, `alarm`: the schema lists them), newest first. With `data_dir` it's served from the archive (`"archive": true`), a page at a time: `?limit=` (default 200), `?cursor=` (the last page's `next`), `?from=`/`?to=` (panel time, `YYYY-MM-DD` or `YYYY-MM-DD HH:MM:SS`, inclusive), `?fresh=1` to read the panel first. Each entry says whether the panel still holds it (`on_panel`), and the reply says when the log was last read (`read_at`). Without `data_dir`, it's read from the panel each time; the alarm log has no pointer, so `"ordered": false` |
| `GET /v1/snapshots` | Config snapshots, newest first: `{"id", "taken", "reason", "panel", "firmware"}` |
| `POST /v1/snapshots` | Read the whole of config memory now (about a minute on the real panel) and keep it if anything changed: `{"snapshot", "new"}` |
| `GET /v1/snapshots/{a}/diff/{b}` | What changed from `a` to `b`, through the memory map: `"changes"` (resource, number, item name, field, old, new) and `"unmapped"` (changed bytes no field covers, as hex: leads for mapping more) |
| `GET /v1/snapshots/{id}/wintex` | The snapshot as a Wintex account: a zip of `Snapshot<id>.cif`, `.tdf` and a note. No secrets are in it, so sending the whole account from Wintex would clear the codes ([docs/wintex-files.md](docs/wintex-files.md)) |
| `POST /v1/backups/compare` | A Wintex `.def` or `.tdf`, or an account zip (`.cif` and `.tdf`), as the body (`?name=` its file name), or `?snapshot=N`, compared with the latest snapshot plus the app's own writes since (from the journal), with each plan item's `expect` taken from the panel now. `409` `snapshot_due` while a change made at a keypad hasn't been snapshotted yet (a minute or so). Returns `"changes"` (old is the panel's, new the file's), `"plan"` (the writable ones, per item, as PATCH bodies with their risks), `"held"` (the rest, and why) and `"unmapped"`. A file for another model or firmware major is refused (422) |
| `POST /v1/backups/restore` | `{"plan": [...], "confirm_risk": bool, "by"}`: put back the items of a compare's plan, as PATCHes would be (writable fields, every area unset before each item, expect checked, each write journalled). All of it is checked before any is written; it stops at the first item that fails (`"stopped_at"`, `"done"`, and the `"group"` to undo what it did). Its writes share a journal `"group"`, returned on success, for `POST /v1/writes/undo-group`; send that `"group"` back with the next part of a long plan to keep the whole restore one group |
| `GET /v1/alerts` | What the keypad's SYSTEM ALERTS would show: per area `alarm`, `reset_required` and `resettable`; `alarms` since the last "Reset After Alarm" (from the alarm log, only while one is needed); `arm_failed` (the last arming attempt, if it failed; needs `data_dir`); faults and tampers; `system`, the panel's system flags that are set (`flag`, `name` as the system output type, `kind`: `fault`, `attention` such as Service Required, or `status`), with Connect's `system_flags` and all 72 `area_flags` raw |
| `POST /v1/areas/{n}/reset` | Reset an area after an alarm, with Connect's reset. Off unless `gateway.reset: true`; only for an area in alarm but not set, as a code at a keypad resets (`409` `not_resettable` otherwise). **Never for an engineer reset**: Reset Required, which the panel sets only for an engineer or anti-code reset, gets `409` `engineer_reset`, because the panel's own reset doesn't check it (docs/connect-protocol.md). Disarms skip the reset for those areas too. `409` `refused` only if the panel NAKs it |
| `POST /v1/areas/{n}/arm` | `{"mode": "full"\|"part1"\|"part2"\|"part3", "by": "<who>"}` sets an area with Connect's arm (6). Off unless `gateway.control: true`. Refused with `409` and a `code`: `not_unset`, `reset_required`, `zones_open` (with the `zones` that would be included: open intruder zones, leaving out entry/exit and Access zones and, for a part arm, that part's omitted zones) or `refused` (the panel said no). Returns the area's `exit_seconds` and any `open_exit_route` zones |
| `POST /v1/areas/{n}/disarm` | `{"code": "1234", "by": "<who>"}` unsets an area with Connect's disarm (8), after a reset if the panel wants one. Off unless `gateway.control: true`. The code must be a panel user's (see below). `403` `wrong_code` (with `tries_left`); wrong codes lock codes out (see **Wrong codes** below: `403` `locked_out` on the code that starts it, then `429`, each with `retry_after`); `409` `not_set` if it's already unset |
| `POST /v1/zones/{n}/omit` | `{"code": "1234", "by": "<who>"}` omits a zone with Connect's Bypass Zone (4). Off unless `gateway.control: true`. Checked first, before anything is sent: `409` `not_omittable` (no Omittable attribute), `not_unset` (an area of the zone is set), `already_omitted`; `403` `wrong_code` unless the code is a panel user's with Omitting and the zone's areas (the same lockout as disarming). Then the zone's state is read back: `409` `not_confirmed` (with each area's `state`) if the panel doesn't report it omitted within 5 s, `409` `refused` if the panel NAKs |
| `POST /v1/zones/{n}/reinstate` | The same, for a zone that's omitted, with Unbypass Zone (5) |
| `GET /v1/chime` | `{"mapped": true, "areas": {"1": true}}`: whether chime is on per area, from Connect area flag 39 (Chime Enabled; found in the firmware, alarm roadmap 10). `"mapped"` is always true now |
| `POST /v1/areas/{n}/chime` | `{"on": true}` presses Chime on the virtual keypad (no code) if the area's chime isn't already that, then reads it back (`409` `not_confirmed` if it didn't change). Off unless `gateway.chime: true`; `423` unless every area is unset |
| `GET /v1/outputs` | Each output in the settings (`function`, `group`), where its state arrives (Connect output `location` and `bit`, inferred) and whether it's `on`: each of the panel's ten own locations is read with Connect's Get Outputs (20) when the session starts, then follows the panel's output messages (`null` only for a location never read or reported); each location's `source` says which (`read` or `message`); the raw `locations` reported, including ones no setting covers (custom outputs, network devices). Output changes also come on `/v1/events` as `output` events and in `/v1/state` as `outputs`. `pc_outputs`: PC control outputs 1–8, read fresh with Connect's command 18, each with `on`, its PC output `text` (1–4) and the `outputs` set to follow it (`pc_error` if they couldn't be read); `pc_control` says whether they can be switched |
| `POST /v1/timers/{n}` | `{"on": true, "by": "…"}`: turns control timer n (1–4) on or off, as Wintex's timer control does: a UDL write of the timers' byte in live memory (0x394D, the only live address the service ever writes), then read back. The timer still changes at its next scheduled time. Refused for a timer that arms or disarms an area (`time_arming`); `GET /v1/outputs` gives `control_timers` (each timer's state, the outputs of its type, the areas it arms and disarms, the users it locks out) and `timers_error`. Needs `gateway.control` |
| `POST /v1/outputs/pc/{n}` | `{"on": true, "by": "…"}`: turns PC control output n (1–8) on or off with Connect's command 19, that bit only, and reads it back (`refused`, `not_confirmed`). Needs `gateway.control`. Only outputs an installer set to the PC control type follow it |
| `POST /v1/keypad/message` | `{"text": "Line one\nLine two"}`: two lines of up to 16 printable ASCII characters (one line over 16 wraps), sent with Connect's Set LCD Display (14) as 32 characters (the panel takes exactly 32). Off unless `gateway.keypad: true`; `423` unless every area is unset; `409` `refused` if the panel NAKs it. Returns the virtual keypad's `screen` as read straight afterwards. The keypads show it in place of the banner and time while unset or fully set, until someone enters a code at a keypad. `{"clear": true}` clears it (32 zero bytes), whatever the areas' state |
| `GET /v1/diagnostics/devices` | Every reading Connect's Get System Power gives (decoded, and the raw reply), the keypads and expanders with their settings and live `status` (slot, network and device, fitted, present, confirmed, `missing` = the panel's LOST fault, tamper, comms error count; keypads their output; expanders their outputs, volts when reported, aux input and PSU), every fitted, present or confirmed slot as `network`, and recent device tampers and trouble from the archive. `"status_mapped"` says whether the live status could be read (`status_error` if not) |
| `GET /v1/diagnostics/zones` | Each zone's live state, its activations and when it was last active or in tamper (counted from live events, `zone-activity.json`), and its last alarm (archive) |
| `GET /v1/diagnostics/wireless` | The learned Ricochet devices with the receiver's raw report for each (0x54D0, 9 bytes a zone, not decoded), and each wireless zone's live radio state from the panel's RAM (`radio`: type, signal per hop as the keypad shows it, repeaters, time since its last message, low battery and tamper flags; `signal` = the weakest hop), and each wireless zone's mode, last activity, supervision fault and low battery (from the archive's newest entry for it), and radio jamming. `"signal_mapped": false` |
| `GET /v1/clock` | The panel's clock (Connect command 23), and `drift_seconds` against the server (positive: the panel is ahead), in `panel_time_zone` |
| `POST /v1/clock` | Set the panel's clock to the server's time, on a whole second (Connect command 24), then read it back. Off unless `gateway.clock: true`; `423` unless every area is unset |
| `GET /v1/display/screens` | The keypads whose screens can be shown: the virtual keypad (`app`, whose keys `POST /v1/keypad` presses), then the wired keypads the memory map knows (`keypad1`…, read-only), named by `gateway.keypad_names` |
| `GET /v1/display?screen=app` | What that keypad shows: `{"lines": [two 16-character lines], "raw": "<32 bytes hex>", "source": "connect", "leds": {...}}`. The virtual keypad comes over Connect (Get LCD Display); a wired keypad from live memory over UDL. `leds`, the keypad's lights (`raw`, `mains_off`, `armed`, `ready`, `attention`, `omitted`), is read from live memory over UDL in the background, so it's left out until a read has worked lately (and while the panel isn't taking UDL) |
| `GET /v1/display/stream?screen=app` | Server-sent `display` events as that screen changes. The panel is only read, once a second, while someone's watching; for 3 s after a keypress, back to back |
| `POST /v1/keypad` | `{"key": "1"}` presses a key (`0`–`9`, `yes`, `no`, `menu`, `part`, `omit`, `area`, `chime`, `reset`, `up`, `down`) with Connect's Send Key Press. `"via": "udl"` uses UDL `K` instead (Wintex's way). Off unless `gateway.keypad: true`. `409` `busy` while another action is under way (a test's key sequence, a write, a code check), rather than pressing into the middle of it |
| `GET /v1/tests` | The panel's own tests (alarm roadmap 16): `enabled` (`gateway.tests`); the `tests` (`bell`, `strobe`, `speaker`, `panel_outputs`, `digi_outputs`, less those in `gateway.tests_not_fitted`, and none where the memory map doesn't know where the panel shows them: label, help, `outside`, `loud`, default and most seconds, for an output test its `outputs` with what each is programmed to do); the `running` run; recent `runs` (newest first; `tests.jsonl` with `data_dir`); and `soak`: the zones with the On test attribute (each `failed` from its zone state), the soak test time in `days`, each area's On Test, Test Fail and Walk Test flags, and recent soak test and walk test `events` from the archive |
| `POST /v1/tests/{test}/start` | `{"seconds": 30, "by": "<who>"}`, with `"outputs": [1, 2]` for an output test. Off unless `gateway.tests`. No code: the panel's test command needs none, and the dashboard's sign-in is the check. Checked first: `404` for a test in `gateway.tests_not_fitted`, `409` `running`, `423` `not_unset` unless every area is unset. The test runs with the panel's own UDL test command `T` (firmware 0xEBE28, not used by Wintex; `udl.TestRequest`), and must show running (area 1's Bell SAB, Strobe or Internal Alarm flag, or the output test's bit in RAM 0x38F7), or it's stopped again (`409` `not_started`). Its seconds run from then. The run is kept on disk until it stops: a service that restarts mid-test stops it when it comes back (result `interrupted`). The walk test isn't offered: the panel has no command for it (the dashboard's Walk test page does it from zone events). Returns the `run` |
| `POST /v1/tests/stop` | `{"by": "<who>"}` stops the running test. A run also stops by itself when its time is up, or when an area stops being unset. It stops with `T 0`, which clears the bell, strobe and speaker flags in every area and the output tests, then writes the advisory volume back to the speaker's live volume (RAM 0x3907: in the V6.06.03 firmware the speaker test sets it to its argument, the advisory volume, and the panel keeps it until an area is unset; on the lab's V6.06.02 panel it didn't change); the panel never stops a test by itself, and the stop isn't sent while an area is in alarm (it would silence that alarm too). `"ok": false` (`stop_failed`) when it didn't stop: check the panel |
| `POST /v1/users/{n}/code` | `{"code": "123456", "authority": "1234", "by": "<who>"}` sets user *n*'s code; `"code": ""` clears it (all the keypad's Delete User does). 4 to 6 digits, laid out as the keypad lays them out. Write only (alarm roadmap 18): the code is never returned, logged or journalled. Off unless `gateway.codes` and `gateway.writes`. `403` `protected_user` for the engineer and master (keypad only); `423` unless every area is unset; `403` `wrong_code` unless `authority` is a panel user's code with Setup Users (user config) and all of the user's areas (the same lockout as disarming); `409` `in_use` if the code is another user's, or either is the start of the other. Returns `"changed"` (false when the panel already holds that code, with `"same_layout"`: whether its bytes are the ones the app would write) and `"set"`. Journalled as a `"secret": true` write with no bytes, which can't be undone (`409` `secret`) |
| `POST /v1/raw/read` | `{"region": "config" \| "live", "address": 0, "length": 32768}` → hex, secrets zeroed (in live memory, the code-entry slots where typed digits can show). For mapping new fields; `cmd/memwatch` watches ranges with it |

**Safety rails:**

- **Secrets never leave the service.** User codes decode only to "is one set". Raw reads zero the codes and the `gateway.protected` ranges (the UDL password), and list what they zeroed.
- **Writes are off** until `gateway.writes: true`. When on, they only go to verified fields, with values the schema allows.
- **Every write is checked before and after.** It's refused with `423` unless every area is disarmed. With `expect`, it's refused with `409` (plus the current values) unless the panel still holds them. Afterwards each change is read back.
- **The config cache clears itself** after a write, or when the panel logs programming at the keypad or a site data change.
- **A refused UDL login pauses UDL for 10 minutes,** so a wrong password can't lock UDL out.
- **When the panel ignores UDL logins,** everything that needs UDL answers `503` with `"code": "udl_busy"` and `"retry_after"` (seconds) at once for the next 15 s, instead of each request waiting on another login. The panel does this for about a minute after a key is pressed at any keypad (virtual ones too), while an engineer is in the menu, and just after the service reconnects. Being set doesn't stop UDL. `GET /v1/panel` gives `udl.busy_until`.
- **Wrong codes lock codes out, and it's reported.** The app's codes (unset, omit, tests, setting codes) and Home Assistant's `ALARM_CODE` each have a guard (`internal/codeguard`): three wrong codes in a row lock that source out for 90 s, and each lockout after that doubles (3 min, 6 min ... up to an hour) until a right code is given. Checks go one at a time, so requests sent together can't each get a guess in first. With `data_dir` the count survives a restart (`codeguard-app.json`, `codeguard-home_assistant.json`). Every lockout publishes a `code_lockout` event to Home Assistant (the **Code lockout** event entity, `event.alarm_code_lockout`, for an automation to notify someone) and a `security` event on `GET /v1/events`.
- **One action at a time.** Anything that changes the panel or drives its virtual keypad (writes, codes, arming, omits, chime, resets, the clock, tests, keypresses) holds one lock, so a keypress can't land in the middle of a test's key sequence, and two tests can't start at once.
- **Error codes** (the `"code"` in an error's body) are listed in `internal/api/errors.go`; the dashboard keeps a message for each (`app/utils/errors.ts`). Errors the service doesn't recognise answer `500` and are logged as errors: they're bugs, not a busy panel.
- **Keypresses log in to UDL first.** For about a minute after a key (while a code might be part-typed), the panel ignores new UDL logins but keeps one that's already up. So the service logs in before pressing (not when someone merely opens the keypad screen: a login can add a log entry). Keys are never logged, and there are no fire, PA or medical keys.

- **Setting and unsetting have their own switch** (`gateway.control`), off by default. Connect's disarm takes no code (Connect logs in with the UDL password), so the service checks one itself, against the panel's own user codes: read over UDL, kept only in the memory cache (6 hours, cleared when the panel logs a code change or programming) and never logged or sent out. A code is accepted when its user isn't the engineer (user 0), has "Disarming" in user options 1, has the area, and isn't a duress code (the app can't raise duress, so it doesn't disarm with one). Users' areas and options are still inferred fields: a mistake there refuses a good code rather than accepting a bad one. Each set and unset is logged with who asked (`by`, the app's signed-in user) and, for an unset, whose code; Home Assistant's "last changed by" shows that user.
- **Omitting uses Connect's Bypass Zone and Unbypass Zone (4, 5), checked at both ends.** Found in the panel firmware ([docs/connect-protocol.md](docs/connect-protocol.md)). Before anything is sent: the zone must have the Omittable attribute, its areas must be unset (the panel's handler doesn't check this), and the code must be a panel user's with Omitting and those areas. The panel ACKs either way, so only the panel then reporting the zone omitted (Connect's zone state) counts as done. Tried on the real panel from the app (omit and reinstate) by 2026-12-11.
- **Chime and keypad messages** are only sent while every area is unset. Chime presses the Chime key (no code) and reads the result back; messages need `gateway.keypad`.
- **Codes have their own switch** (`gateway.codes`) and their own path: the memory map's code field is a secret that PATCH can't write. A new code is checked against every other user's (equal, or the start of one) and needs the code of a user who could set it at the keypad. Codes are 4 to 6 digits, laid out as the keypad lays them out (`memmap.EncodeCode`): the last four digits in the first two bytes, then any digits before them right-aligned behind the `D` filler in the third (`1234` is `12 34 DD`, `51234` is `12 34 D5`, `561234` is `12 34 56`). Found by probing test codes set at the keypad, 2026-12-07 (the probe endpoints have since been removed: they could tell whether a guess was any user's code). A code the panel already holds is never rewritten. Only "code changed for user *n*" and who did it are recorded.
- **Panel tests have their own switch** (`gateway.tests`), off by default. They use the panel's own test command (UDL `T`), which sets what the keypad's System Tests sets, with no code and no keys; it never sends the sub-codes that signal the alarm receiving centre (Redcare outputs) or drive the processor's ports (factory tests). Tried on the lab panel on 2026-12-15 (strobe and speaker).
- **Some Connect commands are never sent.** The link refuses the numbers the firmware uses to reboot the panel, prepare a firmware upgrade, drive outputs directly, change or delete users, and talk to Texecom's comms modules (`connect.Forbidden`; see docs/connect-protocol.md), so no bug or crafted request can send one.
- **The system log is read over Connect** (Get Log Pointer and Get Log Events, 15 and 16), so archiving it needs no UDL login and works while UDL is busy. If Connect fails it's read over UDL. The mandatory and alarm logs have no Connect command and are read over UDL.
- **Resets and the clock have their own switches** (`gateway.reset`, `gateway.clock`), off by default, and are logged. A reset only goes to an area that's unset and wants one. The clock is set to the server's time, never one the client sends, and only while every area is unset. With `gateway.clock` on, Home Assistant also gets a **Set panel clock** button (`button.alarm_set_clock`, MQTT `texecom/clock/set`) that does the same, for an automation to keep the clock right; the result is in the service's log. Turned off, the button is removed from Home Assistant.

Not built yet: switching PC Control outputs (their place in the Elite 64's live memory isn't known), and the follow-up commands Wintex sends after some writes (`U 01` after zone changes, a "Site Data Changed" log entry). On 2026-12-06 the panel showed UDL writes at once without them: a zone's text at the keypad's Zone Setup, and area A's exit delay on its Timers screen, even when written while an engineer was in the menu. Whether a zone *type* change takes effect without `U 01`, and whether a new exit delay is used when arming, is still to be checked at home.

## History (`data_dir`)

With `data_dir` set (`/data` in the image: mount a volume there), the service keeps:

- **`log.jsonl`, the event log archive.** Every event Connect pushes is appended as it happens. On start (once UDL answers), and daily, all three logs are read from the panel and merged in. Entries match on (log, panel time, code, parameter, areas), counted, so an event the panel logs twice in a second is kept twice, and a restart neither loses nor repeats anything. A UDL login can add a "Download Start" to the panel's log, so that's about one a day.
- **`snapshots/`, config snapshots.** All 32 KB of config memory, with every secret (the memory map's secret fields, its protected ranges and `gateway.protected`) and the logs zeroed, taken on start, daily, and 20 s after the panel logs "Site Data Changed" or "Installer Programming End". One is only kept when it differs from the last. The reads run at low priority, so arming never waits on them.

- **`writes.jsonl`, the write journal.** Every write to config memory, with the bytes before and after and who asked, synced to disk before the write is sent. A line after it records how it went (`"result": "sent"` or `"failed"`, with `"error"`), so a write that never reached the panel isn't shown as made.

- **`tests.jsonl`, panel test runs** from the app: which test, who asked, whose code, when it started and ended, how it ended, and what each keypad screen showed on the way (never the keys).

- **`codeguard-*.json`, wrong-code counts,** so a restart doesn't reset a lockout.

- **`zone-activity.json`, zone activations.** Counted from Connect's live zone events: how many times each zone has gone active, and when it was last active or in tamper, since `since`. Written every 30 s when it's changed. Without `data_dir` the counts start again with the service.

Neither holds a secret, but the snapshots are the panel's whole configuration: keep them on the VM, never in Git. A clock set before a power cut back to 2000-01-01 could, in theory, make two different events look the same; the archive would then keep only one of them.

## Develop

```bash
mise install                 # Go, pinned
go test -race ./...          # against the simulated panel; no hardware needed
go vet ./...
```

**The fake panel** (`internal/fakepanel`, `cmd/fake-panel`) simulates an Elite 64 speaking Connect and UDL on one TCP port. Its memory is shaped like the lab panel's, with made-up codes. The tests use it, and you can run the whole service against it:

```bash
go run ./cmd/fake-panel -listen 127.0.0.1:10001 -password devpw -activity 10s
cp config.example.yml config.yml   # set bridge.host 127.0.0.1, mqtt.host to a broker (or leave it: MQTT just retries)
CONFIG=config.yml UDL_PASSWORD=devpw MQTT_PASSWORD=x GATEWAY_TOKEN=dev go run ./cmd/texecom-service
curl -H 'Authorization: Bearer dev' localhost:8710/v1/config/zones/9
```

`-activity` toggles a motion sensor (and digi output 1) so the event stream and the outputs have something to show. The simulated virtual keypad knows a little: Chime toggles area 1's chime (area flag 39, as on the real panel), a user code then Omit, a zone number and Yes omits or reinstates an Omittable zone (the service uses Connect's Bypass Zone instead, which the simulator also answers), a code then Yes full sets, a code then Menu asks "Arming Menu ?" then (Menu again) "User Menu ?", whose System Tests (4) and Walk Test (5) run the tests the gateway starts (the walk test raises the Walk Test area flag), and Set LCD Display shows its 32 characters until a key is pressed or 10 s pass. All of that is the expected behaviour, not the real panel's, which is still to be checked. `-exit-delay` is how long arming takes (30 s; 0 arms at once), and arming takes full or part arms. `-mem file.bin` loads a 32 KB memory image instead of the fixture. `-clock-drift 5m` starts its clock five minutes fast (`-tz` sets its zone), and `-after-alarm` starts with area A waiting for a reset after an alarm on zone 9, for the dashboard's system alerts.

**Mapping the panel's memory** (alarm roadmap 05-07): `cmd/memwatch` reads ranges through the gateway every couple of seconds and prints each byte that changes, after learning for a minute which ones change by themselves (the clock, the keypad screen). Do one thing at a time at the panel and type a note (Enter) to mark it:

```bash
ssh -L 8710:127.0.0.1:8710 you@your-server   # if the service runs on another machine
GATEWAY_TOKEN=… go run ./cmd/memwatch -range live:0x1600-0x1700 -range config:0x5518-0x5640
```

It only reads, so secrets come back zeroed. Every read goes over the panel's 19200-baud line, so watch a few hundred bytes, not all of it.

To run a development copy against the real panel, stop the deployed service first: the bridge only has room for one client. Over `esphome_api` that needs the bridge's API key.

**Never commit panel dumps.** Config memory holds the user codes and the UDL password in plain text.

## Deploy

A push to `main` runs the checks (gofmt, vet, `go test -race`) and, only once they pass, builds `ghcr.io/danielroy96/texecom-service:main` (and `:sha-<commit>`) on GitHub's runners (`.github/workflows/ci.yml`). Pin a `:sha-` tag to stay on a version. (The author's lab redeploys `:main` with Komodo.)

Environment: `CONFIG` (default `/config/config.yml`), `LOG_LEVEL=DEBUG`. Secrets, from the environment only: `UDL_PASSWORD`, `MQTT_PASSWORD`, `ALARM_CODE` (disarming from HA; unset, it's refused), `GATEWAY_TOKEN` (unset, there's no gateway; use at least 32 random characters, `openssl rand -hex 32`, or the service warns), `ESPHOME_API_KEY` (the bridge's API key, base64; needed for the `esphome_api` transport).

## Layout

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

## Credits

The Connect command numbers, zone types and log event names follow Joseph Heenan and Charly Anderson's decoder ([mpredfearn/texecom-connect](https://github.com/mpredfearn/texecom-connect), Apache-2.0). The area flags and fault tables follow [metaljay/ha-texecom](https://github.com/metaljay/ha-texecom) (MIT). Log event names past 122, and the words the keypad puts after them, come from the panel firmware's own text tables (docs/memory-map.md, "Firmware"), checked against this panel's event log at the keypad. The UDL framing and the Elite 24 layout follow [pialarm](https://github.com/RoganDawes/pialarm) and [pytexalarm](https://github.com/shuckc/pytexalarm). The code here is our own.

## Licence

MIT (see [LICENSE](LICENSE)). Security reports: [SECURITY.md](SECURITY.md). Contributing, including how to check a setting on your own panel: [CONTRIBUTING.md](CONTRIBUTING.md).
