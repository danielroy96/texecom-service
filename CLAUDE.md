# CLAUDE.md

Context for Claude (and humans) working in this repo. The docs folder is the full reference
(`docs/api.md` has every endpoint and safety rail); this file is what you need before changing
anything. Personal notes for one machine go in `CLAUDE.local.md` (git-ignored).

## What this is

A Go service that talks to a Texecom Premier Elite alarm panel through an ESP32 serial bridge on
one of the panel's COM ports. It serves Home Assistant over MQTT and an HTTP gateway API that
[texecom-dashboard](https://github.com/danielroy96/texecom-dashboard) is built on. One static
binary, distroless image, no CGO.

**This code drives real, live alarms.** The test panel is an Elite 64 on firmware V6.06.02.
A bug here can set off the bell, lock a user out, or change how the alarm behaves. Work against
the simulated panel first, every time.

## Layout

| Package | Job |
|---|---|
| `cmd/texecom-service` | Wires everything together (`main.go`) |
| `cmd/fake-panel`, `internal/fakepanel` | A simulated Elite 64 (Connect and UDL) for development and tests |
| `cmd/memwatch` | Watches config or live memory ranges through the gateway, for mapping |
| `internal/esphomeapi` | Just enough of ESPHome's native API (Noise, serial proxy) to get a `net.Conn` |
| `internal/link` | **The one goroutine that owns the wire.** Connect and UDL requests, one at a time, by priority |
| `internal/connect`, `internal/udl` | The two protocols' frames and tables. `connect.Forbidden` lists commands never sent |
| `internal/panel` | Live state from Connect, the Home Assistant side (MQTT discovery, commands) |
| `internal/panelmem` | UDL login, the config/live memory cache, the "UDL busy" handling |
| `internal/memmap` | **The memory map**: every setting's address, type, options, help, status and risk. Served at `/v1/schema`; the dashboard's forms come from it |
| `internal/api` | The gateway API. `errors.go` lists every error `code` |
| `internal/codeguard` | Wrong-code counting and lockouts, shared by the app and Home Assistant |
| `internal/history` | Data dir: log archive, config snapshots, write journal, test runs, zone activity |
| `internal/wintex` | Wintex `.tdf`/`.def`/`.cif` files, for backup, restore and the defaults diff |
| `internal/display` | Keypad screens and LEDs |

## Commands

```bash
go test -race ./...          # what CI runs, with go vet and a gofmt check
gofmt -l .                   # must print nothing
go vet ./...
```

Run the stack locally against the fake panel: see the `local-stack` skill. Port 8710 is the
service's default, so on a machine that also reaches a real service it may be a tunnel to a live
alarm: use other ports.

## Rules

- **Never push without asking.** A push to `main` publishes the `:main` image that people run
  their alarms on. Commit when asked; push only when the maintainer says so.
- **Secrets are in answers and backups, and nowhere else.** User codes, tag and keyfob IDs, the UDL
  password, the Unique ID and module PINs are in API answers, snapshots, the journal and Wintex
  exports, so a backup is complete. They're marked (`kind: secret`, `"secret": true`) for apps to
  hide until asked. Never in logs, Git or test fixtures. Never log a keypress (digits are someone's
  code). `gateway.protected` ranges are never read out at all.
- **Zeros aren't a cleared code.** A secret that's all zeros in a backup means it was made without
  secrets (`memmap.MissingSecrets`). Comparing or restoring must skip it, or it would clear every
  code on the panel.
- **Never send a forbidden Connect command** (`connect.Forbidden`, `docs/connect-protocol.md`): the
  reboot, firmware-upgrade and comms-module commands, direct output and bell control, user changes.
  The link refuses them; don't weaken that.
- **Every write is guarded:** `gateway.writes` on, only `Writable()` fields, every area unset,
  `expect` checked, journalled before sending, read back after. New write paths go through
  `applyItem`/`sendWrite` and hold `actionMu`; don't add another way in.
- **Anything that changes the panel or presses keys holds `actionMu`**, so actions never interleave.
- **Code checks go through `codeguard`** (`guardedCode`), never a bare compare.
- **The fake panel learns a behaviour, with a test, before it's tried on the real panel.**
- **A new error `code`** in `internal/api/errors.go` needs a message in the dashboard's
  `app/utils/errors.ts` (a dashboard test checks this when both repos are checked out side by side).
- **A new endpoint** needs: the handler and its route in `api.go`'s `Handler`, the package comment
  in `api.go`, the API table in `docs/api.md`, and the dashboard's route table (`server/utils/gateway.ts`)
  if the app uses it.

## The memory map

Each field has a status, and the status decides whether it can be written:

- `verified`: checked on the test panel (changed at the keypad and memory diffed, or matched to
  what Connect reports). Writable.
- `derived`: placed on another model (Elite 12/24/48/88/168/640) from Wintex's own tables, never
  checked on that panel. Writable, so others can test it, and marked as unverified in the schema.
- `inferred`: decoded but not checked. Read-only.

A field with a `Risk` (it could cut remote access, lock out the engineer, raise a tamper, start
dialling) is written only with `confirm_risk`. Every field needs `Help` in plain words, and a `Ref`
(the manual's name and number, such as "System config 37") wherever the manual numbers it.
**Evidence for every address goes in `docs/memory-map.md`.** See the `map-a-setting` skill.

Panel numbers are 1-based as the keypad shows them (zone 1, area A = 1), except users (user 0 is
the engineer). Config addresses are UDL addresses. Firmware addresses (0xB7B26...) are V6.06.03 LS1
in Ghidra, one patch on from the test panel.

## Docs that move together

When behaviour changes, update whichever of these it touches, in the same commit:

- `docs/api.md`: endpoints and safety rails; `docs/configuration.md`: config switches and env
- `config.example.yml`: every `gateway.*` switch, with what it does now
- `docs/memory-map.md`: every address and the evidence for it
- `docs/connect-protocol.md`: Connect commands, what's tried on the panel and what's never sent
- `docs/wintex-files.md`, `docs/history.md`, `docs/architecture.md`
- The dashboard's docs and `app/utils/errors.ts`, if the app's behaviour changes

## Writing style

Comments, docs, log lines and API error messages are plain English: short sentences, everyday
words, the panel's own names for things (as the keypad and the installation manual INS176 use
them). Say what something does and why, not how clever it is. Error messages are read by people
at home, so no config file paths or internal names in them unless they're for the installer.
