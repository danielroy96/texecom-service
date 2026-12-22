# Running and configuring texecom-service

## The image

CI builds `ghcr.io/danielroy96/texecom-service` from every push to `main`, once the checks pass:
`:main` follows the latest, and `:sha-<commit>` pins one version. It's one static Go binary on
distroless (no shell), running as an unprivileged user.

| Path | What |
|---|---|
| `/config/config.yml` | The settings: copy [config.example.yml](../config.example.yml). Mount it read-only. |
| `/data` | `data_dir`: the event log archive, config snapshots and the write journal ([history.md](history.md)). Mount a volume. |
| port 8710 | The gateway API, only when `GATEWAY_TOKEN` is set. |

## Environment

Secrets come from the environment only, never from the config file.

| Variable | |
|---|---|
| `UDL_PASSWORD` | The panel's UDL password (the one Wintex uses). Needed to read and change settings. |
| `MQTT_PASSWORD` | The MQTT broker password for `mqtt.username`. |
| `GATEWAY_TOKEN` | Turns the gateway API on; every request needs it as a bearer token. At least 32 random characters (`openssl rand -hex 32`), or the service warns. Unset: no gateway. With `gateway.home_assistant` set, changes also need a Home Assistant admin's own sign-in. |
| `ESPHOME_API_KEY` | The bridge's `api.encryption.key` (base64), for `bridge.transport: esphome_api`. |
| `ALARM_CODE` | A panel user code, for disarming from Home Assistant. Unset: Home Assistant can't disarm. |
| `CONFIG` | Where the config file is. Default `/config/config.yml`. |
| `LOG_LEVEL` | `DEBUG` for more detail. |

## The config file

[config.example.yml](../config.example.yml) explains every setting. The ones to change first:

- **`bridge`**: the ESP32 bridge's host, and the transport. Use `esphome_api` with
  [texecom-esp32](https://github.com/danielroy96/texecom-esp32): it's encrypted, and only a
  client with the key can take the panel's line. `tcp` is a raw serial bridge, in clear.
- **`mqtt`**: your broker. Home Assistant finds the alarm, zones and sensors by MQTT discovery.
- **`areas`** and **`zones`**: which areas get a Home Assistant alarm panel, and names, device
  classes or entity IDs for zones (zones in use appear by themselves, named from the panel).
- **`panel_time_zone`**: the zone the panel's clock runs in.

### The gateway switches

Everything that changes the panel is off until you turn it on, one switch at a time, under
`gateway:`:

| Switch | Lets the dashboard |
|---|---|
| `writes` | Change settings (every write journalled and undoable). Take a snapshot first. |
| `writes_unverified` | Also change settings placed from Wintex's tables but not checked on your model. Only to help check a model. |
| `control` | Set and unset areas, omit zones, switch PC control outputs and timers. Unsetting needs a panel user code. |
| `keypad` | Press keys on the virtual keypad and show keypad messages. |
| `reset` | Reset an area after an alarm, as a user would. |
| `clock` | Set the panel's clock (and gives Home Assistant a button for it). |
| `chime` | Turn chime on and off per area. |
| `tests` | Run the panel's own tests: bell, strobe, speaker, outputs. The bell is loud. |
| `codes` | Set or clear users' codes, and let a restore put back codes, tags and the UDL password. Needs `writes`. |

`home_assistant` makes every change need a person's own Home Assistant sign-in as well as the
gateway token ([api.md](api.md#whos-asking)): `url` is Home Assistant as the service reaches it
(`http://homeassistant.local:8123`), and `users` optionally names the only Home Assistant users
(by name or user ID) who may change the panel; empty, any admin may. Set it whenever the gateway
token sits on a machine you trust less than the alarm: without it, whoever has the token can
change the panel. Unset, the service warns at startup.

`protected` lists config address ranges that are never read out, kept in a backup or put back. It's
empty by default: codes and the UDL password are in the gateway's answers, snapshots and Wintex
exports, so a backup is complete. List their ranges (`config.example.yml` has the Elite 64's,
V6.06.02) to keep them in the service instead. It applies from then on: snapshots and journal
entries made before still hold them. A whole Wintex account exported without them would clear them
on the panel.

## Running more than one client

The panel's COM port has room for one client. To run a development copy against a real panel,
stop the deployed service first.
