# Roadmap: toward a panel-agnostic service others can run

This service began as the path from one lab's Premier Elite 64 to Home Assistant and a web
dashboard. The aim now is to make it useful to **other people in the Home Assistant / Texecom
community**, who have different panels, different firmware and no part of the lab's setup. That
means the parts that are implicitly pinned to *this* panel have to become choices the service makes
from what the panel tells it.

This doc is the plan for that. The lab's task-by-task history lives in the private
`lab:docs/alarm-roadmap`; this file is the community-facing version and stays in the public repo.
Field-level truth is in [`memory-map.md`](memory-map.md); the wire protocol is in
[`connect-protocol.md`](connect-protocol.md).

## Where it is today

- One memory map, `memmap.Elite64`, checked on **Elite 64 firmware V6.06.02**. `memmap.For(model)`
  returns it only when the panel reports exactly `"Elite 64"`, and ignores the firmware version
  entirely. Any other model, or an unverified version, gets no map.
- ~87 settings fields across ~30 sections, each marked `verified` (writable) or `inferred`
  (read-only). Live state, events, the stored log, diagnostics, the virtual keypad, outputs,
  timers, the clock and system tests all work.
- Connection is local only, over the Connect gateway. Snapshots already record both the model and
  the firmware string, so the data model is ready for version-awareness even though the code isn't.

## The four workstreams

| # | Workstream | Why it matters for others | Depends on |
| --- | --- | --- | --- |
| 22 | **Model & firmware remapping** (this doc's keystone) | Nobody else has *this* panel on *this* version; without it the service only works for one person | — |
| 23 | **Finish the remaining settings** (reporting codes first) | Feature parity with Wintex for day-to-day programming | 22 (add fields in the version-aware shape) |
| 24 | **Config backup / restore / defaults** | Save, clone and reset a panel; the big Wintex-only workflow | 22 (a backup is only portable if stamped with model+version) |
| 25 | **Panel firmware awareness** (not flashing) | Tell people an update exists; never risk bricking a live alarm | 22 (needs the version parse) |

Recommended order: **22 → 23 → 24 → 25.** 22 is the foundation the rest build on; 25 is deliberately
last and deliberately narrow.

## 22 — Model & firmware remapping (the keystone)

**Problem.** `For(model)` is a single `if model == "Elite 64"`. Map selection must become a lookup
over a registry of maps, keyed by **model and firmware version**, that degrades gracefully when it
meets a panel it hasn't been verified against.

**What we now have to build it.** Wintex ships 929 `.def` files — factory-default images of config
memory for every Elite model (PE12…PE640) and version (V1…V16), byte-aligned to the panel
(`panel address = .def offset − 0x24`; see [`memory-map.md`](memory-map.md), "Wintex defaults").
Each `.def` gives **addresses, field widths and defaults** for a given (model, version). It does
**not** give field *meaning* — the enums, bit meanings and help text, which are hand-decoded from
the firmware and are specific to the Elite 64. So breadth (the `.def`) and depth (the firmware work)
come from different places and must be combined, not confused.

**Design.**

1. **Version type.** Parse the panel's identification string (`"Elite 64  ENG->SW V6.06.02LS1"`)
   into `{Major, Minor, Patch}` plus the language-set suffix (`LS1`). Comparable, so a map can
   declare the range it applies to.
2. **Registry.** Replace the single `Elite64` var with a registry of `*Map`, each declaring its
   model and the version range it was verified on. `For(model, firmware)` resolves to the best
   match and reports the **match quality**:
   - *exact* — model and version verified → full behaviour, verified fields writable.
   - *compatible* — same model, a near version the layout is believed to match → serve the map, but
     treat fields more cautiously (see below).
   - *none* — no map for this model → the service still runs (live state, events, log, keypad all
     come from Connect, not the map), but settings are unavailable with a clear reason.
3. **Per-version confidence.** A field's `verified` status currently means "checked on the lab
   panel". Generalise it so a field is writable only when verified **for the running version**.
   The simplest first cut: a map verified *exact* keeps today's behaviour; a *compatible* match
   serves fields read-only until re-verified. Later, fields can carry their own version ranges and a
   `.def` cross-check can confirm an address still holds across versions before trusting it.
4. **Thread the firmware through.** `info.Firmware` and `snapshot.Firmware` already exist; the seven
   `For(info.Model)` call sites become `For(info.Model, info.Firmware)`. Snapshot diffs already
   refuse across differing panels; extend that to differing versions.

**Done when:** a non–Elite-64 (or unverified-version) panel brings the service up with live
features working and settings clearly marked unavailable/read-only rather than wrong; the Elite 64
on V6.06.x behaves exactly as now; map selection is a registry a second model can be added to.

**Per-model capacities (INS176-15, System Overview).** The firmware doesn't store these as a
readable constant (the model descriptor is byte-identical across models), and the Wintex `.def`
defaults are model-family sample configs, not capacity data — so these come from the manual, which
also confirms the Elite 64's hand-built counts (4 areas, 50 users, 4 keypads):

| Model | Zones | Areas | Arm suites | Users | Event log | Keypads | Zone expanders | Output modules | Panel outputs |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Elite 24 | 24 | 2 | 2 | 25 | 500 | 4 | 2 | 1 | 1 |
| Elite 48 | 48 | 4 | 4 | 50 | 500 | 4 | 4 | 2 | 2 |
| Elite 64 | 64 | 4 | 4 | 50 | 500 | 4 | 3 | 2 | 2 |
| Elite 88 | 88 | 8 | 8 | 100 | 1000 | 8 | 8 | 4 | 5 |
| Elite 168 | 168 | 16 | 16 | 200 | 2000 | 16 | 16 | 8 | 5 |
| Elite 640 | 640 | 64 | 64 | 500 | 5000 | 64 | 64 | 64 | 5 |

PE24, PE48, PE88 and PE168 maps are built (`internal/memmap/derived.go`), derived from the Elite 64
with these counts and flagged unverified. Their addresses come from Wintex itself: one routine
(Wintex.exe `0x537F5C`) stores, per panel type, the capacities and the base of every table that
moves between models, so each moved field is found by its Elite 64 address in the Elite 64's case
and read off the other model's. A second routine (`0x529AC0`) relocates a few fixed ranges per
model. Each placement was checked against the Wintex V6 `.def` images (the physical config defaults)
and by a test that no two fields collide on any model.

What that showed, and fixed: the 32 KB Elite 24/48 are **not** the Elite 64's layout byte for byte —
their zone tables have 48 slots (zone areas `0x60`, wiring `0x90`, attributes `0xC0`), zone text is at
`0x5400` and zone groups at `0x708`. The 64 KB 88/168 rebuild the user tables from `0x4000` for 200
users (codes `0x4640`, areas `0x4960`, options `0x4AF0`, config `0x4C80`, time lock `0x4D48`, doors
`0x4E10` on the 168, tags `0x4FA0`), put zone text at `0x2000`, zone groups at `0xA00` and the
wireless device IDs at `0xC650`; the 168's zone area masks are two bytes and its wiring is at `0x540`.
The PC output texts (`0x230` on the 64) have no known place on the other models and are dropped;
suite text, ARC client IDs, three system-config flags, the speaker-tones byte and custom output
text 1 sit in ranges Wintex relocates on every older model alike, so they stay read-only. The
Ricochet receiver reports (`0x54D0` on the 64) aren't in Wintex's tables and are dropped.

PE640 is built too (`internal/memmap/derived640.go`). Wintex lays it out from the 168's layout:
the 640 case of the address setup gives it the 168's table bases, and its V6 relocation records
(169 of the 1013) move each block, after which tables grow to the 640's counts and every area
mask widens to 8 bytes (64 areas). Wintex V6 gives it **1,000 users** (500 before firmware V3) and
**16 arm suites**, not the manual's 500 and 64, and its table sizes agree. Three corners of the
records disagree with the 640's default image and follow the defaults instead (the 64's
0x5A28-0x5A4D block, ARC 1's config bytes, the 0x1077/0xC47 system bytes). Outputs (each output's
record grows unevenly), door access, the keypads' zone numbers and the PC output texts are dropped.

**Config memory is sized per model.** `memmap.Map.ConfigSize` (read with `ConfigBytes`) is 32 KB
on the Elite 24/48/64, 64 KB on the 88/168 and 256 KB on the 640, the sizes of Wintex's V6 default
images. The panel-memory cache grows to what's read (up to `udl.MaxConfigSize`, 256 KB),
snapshots cover the model's whole config memory, and the raw reader and `GET /v1/panel`'s
`config_size` follow the connected model. A fake Elite 640 test reads users, zone text, raw
memory and a snapshot above 32 KB. Whether the bigger panels' UDL really serves config memory as
one flat 3-byte address space, as the default images suggest, is still to be checked on one.

## 23 — Finish the remaining settings

Additive, and built in the version-aware shape from 22 so it isn't re-pinned. Priority:

- **Per-event reporting codes** — the largest Wintex-only gap. **Mapped (2026-12-13):** each zone
  type's and each event's Contact ID and SIA codes are indexes into the panel's code tables, placed
  from Wintex's report-code editor and checked against its Elite 64 V6 default image (see
  [`memory-map.md`](memory-map.md), "Reporting codes"). **Verified on the lab panel 2026-12-15**
  and writable behind a risk to confirm, as `zone_reports` (22 zone types) and `event_reports` (117
  events). **Next:** place them on the derived models (Wintex sets other addresses for the 24/48,
  88/168 and 640, so they're dropped there for now).
- The smaller holdouts the dashboard still can't edit.

**Progress, 2026-12-13/14.** The no-touch settings (area options, system timers, system config,
clock adjustment, modem level, the expander's aux input) are writable, but only when the write
confirms their risk: a field's `risk`, the PATCH's `confirm_risk` (428 `confirm_risk` without it),
a tick box in the dashboard. Checked at the keypad by change and set-back: the UDL/Digi Options
menu outside the ARCs (digi options, MSN, call-backs, rings and attempts, area accounts, SMS
centres, modem setup and speed, Radio-Pad, AV module, GPRS), time arm areas, suite areas, door
control, monitor hardware and the Ricochet device mode (five bits, 18 modes). The ARCs followed on
2026-12-15 (ARC 1 and ARC 4, the protocol set briefly to Fast Format, Contact ID and SIA DC-09);
their protocol and numbers are risky. The com ports, encrypted ports and Custom alarm and seismic
attributes followed the same day (com port 1, the bridge's, by the address rule; every module choice
risky, since an unfitted module raises a latched com fault). What stays read-only is so by design:
codes, tags and keyfobs (secret), the user type (derived from the options), the Ricochet device ID
and type (set by learning) and the output type text.

## 24 — Config backup / restore / defaults

Staged by risk, because restore writes a whole live alarm panel:

1. **Defaults diff (safe, read-only).** Compare live config against the matching `.def` factory
   image and show what differs. Reuses 22's version resolution and the verified alignment; no writes.
   Also a field-discovery aid.
2. **Backup to file.** Serialise the config with a model+version header (snapshots already hold this).
3. **Restore / load-defaults-to-panel.** Writes the panel, so it needs guardrails: a dry-run diff
   first, the existing per-field journal/undo (lab task 12), refusal across mismatched model or
   version, and the alarm unset.

**Progress (2026-12-15).** All three, in Wintex's own formats ([wintex-files.md](wintex-files.md),
read from Wintex.exe): `internal/wintex` reads and writes `.tdf`/`.def` and `.cif`; the backup is a
snapshot exported as a Wintex account (no secrets); compare takes a `.def` (the defaults diff), a
`.tdf`, an account zip or a snapshot; restore puts back the items the user picks, through PATCH's
checks one item at a time. The dashboard's Backup and restore page drives it. Not yet tried: a
restore on the live panel, and opening an export in Wintex itself.

## 25 — Panel firmware awareness (not flashing)

**Scope: report, don't flash.** The Connect commands that touch firmware (`0xE0` reboot, `0xE1`
upgrade marker, `0xE2` comms-module mode) are all marked **never send** in
[`connect-protocol.md`](connect-protocol.md) and only *mark* an upgrade — they do not transfer
firmware. Real flashing is the Premier Elite Flasher driving the M16C bootloader with `.mot`
S-records over serial; reimplementing it risks bricking someone's live alarm and means two clients
on the panel. So:

- **In scope:** read the running version (Connect command 22, already parsed), check texe.com's
  public download API for the latest release per model (found in an earlier session), and surface
  *"an update is available"* with a link to the official flasher.
- **Out of scope (or last, behind everything):** performing the flash over the wire.

This is distinct from the dropped lab task 21 (a native ESPHome bridge), which was about not moving
alarm logic into the ESP firmware; it said nothing against panel-firmware *awareness*.

## Cross-cutting, before this is shared

- **Licensing / IP.** Wintex, the `.def` files and panel firmware are Texecom's. Don't bundle them
  in the repo. Fetch from the public API at runtime, or have users point at their own Wintex
  install. (Firmware and `.def`s are already kept out of the repo.)
- **Packaging.** Community use likely means a Home Assistant add-on or a clean Docker image with
  documented config, not the lab's bespoke gateway assumptions. Its own workstream once 22–24 land.
