# texecom-service

**Connect a Texecom Premier Elite alarm panel to Home Assistant, and manage it from a modern web
app instead of Wintex.**

texecom-service talks to the panel through a small ESP32 bridge on one of its COM ports. It puts
the alarm into Home Assistant (arm, disarm, every zone, power and faults), and serves an API for
[texecom-dashboard](https://github.com/danielroy96/texecom-dashboard), a web app for the panel's
settings, users, keypad, tests and history.

![The dashboard, running against the simulated panel](docs/images/dashboard.png)

- **Home Assistant over MQTT:** an alarm panel per area, a sensor per zone (with tamper and fault, and
  low battery and supervision for a wireless device),
  panel power and conditions, and the panel's event log. Discovered automatically.
- **The panel's settings, safely:** zones, areas, users, keypads, outputs, timers and more, read
  and (when you turn it on) changed. Every change is journalled and can be undone.
- **History the panel doesn't keep:** every event-log entry, kept after the panel overwrites it,
  and snapshots of the settings with a readable "what changed" between any two.
- **Complete backups:** snapshots and Wintex exports include user codes, tags and the UDL password,
  so they can put a panel back as it was. Treat them, and the gateway token, like the codes
  themselves.

## How it fits together

```mermaid
flowchart LR
  panel["Texecom<br/>Premier Elite"] -- "COM port<br/>(serial)" --- bridge["ESP32 bridge<br/>(ESPHome)"]
  bridge -- "Wi-Fi<br/>(encrypted)" --- service["texecom-service"]
  service -- MQTT --> ha["Home Assistant"]
  service -- "HTTP API" --> dashboard["texecom-dashboard"]
```

| Repo | What |
|---|---|
| [texecom-esp32](https://github.com/danielroy96/texecom-esp32) | The bridge: parts, wiring, panel settings and the ESPHome config |
| **texecom-service** (this one) | The only connection to the panel; Home Assistant and the API |
| [texecom-dashboard](https://github.com/danielroy96/texecom-dashboard) | The web app |

## Which panels

| Panel | Firmware | Live state, Home Assistant | Settings |
|---|---|---|---|
| Premier Elite 64 | V6.06 | Yes | Checked on a real panel: read and change |
| Premier Elite 64 | other versions | Yes | Read only |
| Premier Elite 12, 24, 48, 88, 168, 640 | V6.06 | Yes | Placed from Wintex's own tables and checked against each model's firmware: read, and change only with `writes_unverified` |
| Any other Premier Elite | | Should work | Not yet |

Got a panel other than an Elite 64? A snapshot diff after changing one setting at the keypad is
the most useful thing you can send back: see [CONTRIBUTING.md](CONTRIBUTING.md).

## Run it

You need a panel with an ESP32 bridge on a COM port ([texecom-esp32](https://github.com/danielroy96/texecom-esp32)),
an MQTT broker (Home Assistant's Mosquitto add-on is fine), and somewhere to run a container.

1. Copy [config.example.yml](config.example.yml) to `config/config.yml`. Set `bridge.host` and
   `bridge.transport: esphome_api` (for texecom-esp32), and `mqtt.host`.
2. Run it, for example with Docker Compose:

   ```yaml
   services:
     texecom:
       image: ghcr.io/danielroy96/texecom-service:main
       restart: unless-stopped
       ports: ["8710:8710"]          # the API, for the dashboard
       volumes:
         - ./config:/config:ro
         - texecom-data:/data          # event log archive and snapshots
       environment:
         UDL_PASSWORD: ${UDL_PASSWORD}       # the panel's UDL password
         MQTT_PASSWORD: ${MQTT_PASSWORD}
         GATEWAY_TOKEN: ${GATEWAY_TOKEN}     # openssl rand -hex 32
         ESPHOME_API_KEY: ${ESPHOME_API_KEY} # the bridge's API encryption key
   volumes:
     texecom-data:
   ```

3. The alarm appears in Home Assistant under the MQTT integration. Add
   [texecom-dashboard](https://github.com/danielroy96/texecom-dashboard) to manage it from a browser.

Everything that changes the panel (settings, arming, the keypad, tests) is **off until you turn it
on** in the config. See [docs/configuration.md](docs/configuration.md).

> This is an independent project, not made or supported by Texecom. Your alarm is a safety
> system: take a snapshot (or a Wintex backup) before changing settings, and keep a way to
> reach the panel without this software.

## Documentation

- [Running and configuring](docs/configuration.md)
- [How it works](docs/architecture.md): the protocols, the bridge and the memory map
- [The gateway API](docs/api.md) and its safety rails
- [History](docs/history.md): the event log archive, snapshots and the write journal
- [Development](docs/development.md): tests, the simulated panel, mapping memory
- Reference: [the Elite 64 memory map](docs/memory-map.md), [the Connect protocol](docs/connect-protocol.md),
  [Wintex's account files](docs/wintex-files.md)

## Contributing

Issues and pull requests are welcome. Everything runs against a simulated panel, no hardware
needed:

```bash
mise install          # Go, pinned
go test -race ./...
```

[CONTRIBUTING.md](CONTRIBUTING.md) has the ground rules, and how to check a setting on your own
panel. Found a security problem? See [SECURITY.md](SECURITY.md).

## Credits

The Connect command numbers, zone types and log event names follow Joseph Heenan and Charly
Anderson's decoder ([mpredfearn/texecom-connect](https://github.com/mpredfearn/texecom-connect),
Apache-2.0). The area flags and fault tables follow [metaljay/ha-texecom](https://github.com/metaljay/ha-texecom)
(MIT). The UDL framing and the Elite 24 layout follow [pialarm](https://github.com/RoganDawes/pialarm)
and [pytexalarm](https://github.com/shuckc/pytexalarm). Later log event names come from the panel
firmware's own text tables. The code here is our own.

## Licence

[MIT](LICENSE).
