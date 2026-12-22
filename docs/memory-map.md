# Premier Elite 64 memory map

Everything the panel stores in its 32 KB of config memory (UDL `O`/`I`, mirrored at 0x8000),
worked out on a Premier Elite 64-W, firmware V6.06.02, on 2026-12-03. The code is
`internal/memmap/elite64*.go`; this page is the evidence behind it, and what's still missing.

Live state (arm state, zone state, power, the clock) isn't in config memory: the service reads
it over Connect. See the end of this page.

## How sure each entry is

| Mark | Meaning |
| --- | --- |
| **verified** | Checked on this panel: changed at the keypad and diffed, or matched against Connect. Can be written (when `gateway.writes` is on). |
| **verified, risky** | Verified, but a change could do something hard to see or undo (cut remote access, lock the engineer out, raise a tamper, start dialling). Once the no-touch settings, held read-only; since 2026-12-13 they're writable only when the write confirms the risk (the field's `Risk`, the API's `confirm_risk`, a tick box in the app). Most were read at the keypad and matched rather than changed. |
| **verified, read-only** | Verified but not something to set: the type last chosen at the keypad (0x5AE4), the output type text (the type's parts are written instead) and the Ricochet device type. The app can't write them (`ReadOnly`). |
| **decoded** | Address and layout certain, and the values decode consistently with the manual (INS176) and this panel's settings, without a change to prove it. Shown read-only in the dashboard. |
| **firmware** | Read from the code that edits it in the panel firmware (its keypad menu), and consistent with this panel's bytes, but not changed at the keypad to prove it. Shown read-only in the dashboard. |
| **located** | We know which menu the bytes belong to, but not each field. Not in the dashboard. |
| **unknown** | Holds data; meaning not known. |

**Secret** bytes are codes, IDs and passwords: in the gateway's answers and in backups, for apps to
hide until asked. The map's `Protected` ranges are the ones no field covers, which the service
never writes.

Where the Elite 24's layout helped: pytexalarm's Wintex captures show which addresses each
Wintex screen reads. The global region (0x0C00–0x2000) and the user tables sit at the same
addresses on the Elite 64; the per-zone tables and zone text don't.

## Zones (64)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x000 | 1 × 64 | Zone type | verified |
| 0x050 | 1 × 64 | Chime (off, chime 1–3) in bits 0–1; bit 2 Remote test; bits 3–7 a Custom Alarm zone's attributes (" I B M C W": internal, bell/strobe, monitor 24 hr, enable comms, warning required) | verified (remote test 2026-12-06; custom attributes 2026-12-15, flag 5 = bit 7 on zone 12) |
| 0x0A0 | 1 × 64 | Areas (bitmask A–D) | verified |
| 0x0F0 | 1 × 64 | Wiring (low nibble), bit 7 = Ricochet; on wireless zones the low five bits are the device mode | verified (device mode 2026-12-14) |
| 0x140 | 2 × 64 | Attributes 1 and 2 | verified |
| 0x6090 | 32 × 64 | Zone text (two 16-character lines) | verified |
| 0x1E0 | 1 × 80 | Zone group (0 none, 1–4) | verified (2026-12-06) |
| 0x230 | 16 × 8 | PC output text (4 used on the 64) | verified (2026-12-06) |
| 0x2B0–0x5E7 | | All FF: perhaps seismic settings | located |
| 0x5BAC | 1 × 64 | Seismic attributes of a Custom Alarm zone, bits 4–7 (" S R T D": seismic zone, reference, twin, "Deb."); copied with a zone only when its type is 19 | verified 2026-12-15 (flag 4 = bit 7 on zone 12; all 00 here) |
| 0x768 | | Per-zone table, all zeros | located |

## Areas (4; tables sized for 16)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x16A0 | 16 × 16 | Area text | verified |
| 0x0C48, 0x0C68 | 2 × 16 | Exit delay, entry 1 delay (s) | verified |
| 0x0C88, 0x0CA8 | 2 × 16 | Entry 2 delay, second entry delay (s) | verified (2026-12-05) |
| 0x0CC8, 0x0CE8 | 2 × 16 | Bell delay, bell duration (min, as the keypad says): area A 10, the rest 15, with System config 05 on Area bell time | verified (2026-12-05) |
| 0x0D08 | 2 × 16 | Comms delay (s) | verified (2026-12-05) |
| 0x0D28 | 1 × 16 | Arming mode, 0-based in the manual's order: 0 = Entry/Exit (four set, the rest FF) | verified (2026-12-05) |
| 0x1830 | 2 × 16 | Part arm bell delay (s; four set, the rest FF) | verified (2026-12-05) |
| 0x0D38 | 2 × 4 | Arm suite areas: an area mask per suite (all 00, as the keypad shows). Once taken for an area Confirm PA timer, which doesn't exist: it's System timers 34. Suite 1 with area A wrote `01 00` | verified 2026-12-14 |
| 0x0E28, 0x0E38 | 1 × 16 each | Time Arm Areas: the control timers (bit n − 1 = timer n) that arm (0x0E28) and disarm (0x0E38) each area. 00 for A–D, FF beyond. Area D: arm by timer 3 wrote 0x0E2B `04`, disarm by timer 4 0x0E3B `08` | verified 2026-12-14 |
| 0x0DD8 | 2 × 42 | Area options 00–39 (and two more): an area mask each, area A = bit 0. Remote arm/disarm, panel speaker and bell output for every area; panel, bell and aux tampers for A | verified (2026-12-05), except 00, 03–07, 22, 26, 34. The firmware's Connect arm and disarm commands use 03 (0x0DDE) and 04 (0x0DE0) as the areas they may act on |
| 0x05E8 | 16 × 4 | Arm suite text (blank) | verified (2026-12-06) |
| 0x0DC8 | 1 × 4 | Suite arm modes, the areas' arming mode order (all 2, Timed Exit) | verified (2026-12-06) |
| 0x0C00–0x0C1B, 0x1850 | | 0x1850 is `0800` for each suite; not suite areas (those are at 0x0D38) | unknown |

**Area Options, checked at the keypad, 2026-12-05.** Area Programming → Area Options (item 5)
shows one option a screen, the label on line 1 and its areas on line 2 ("A..D"); Down steps to the
next option in number order (Yes stays put). A read-only walk matched all 40 to the map. No opens
the areas (">A***<"), a digit toggles that area, Yes saves at once. Area D (no zones, no keypads)
was toggled on 31 options and each read back at 0x0DD8 + 2n (bit 3: `0800`, `0900`, `0700`); a
snapshot diff showed only those 31 changes, all area D. All were set back and the snapshot after
logging off matched the one before. Not touched, so still inferred: 00 auto part arm, 03 remote
arm, 04 remote disarm, 05–07 the tampers, 22 auto arm, 26 UDL keypad, 34 2-wire smoke.

**Checked at the keypad, 2026-12-05**. The engineer menu was driven from the
virtual keypad, one key at a time with the screen read after each. Area A's values were changed
in Area Programming → Timers and Arming Modes, and memory was read straight after each save
(UDL reads keep working while the engineer is in the menu, and a save writes memory at once):

| Keypad (area A) | Changed | Bytes |
| --- | --- | --- |
| Entry 2 delay, Second(s) | 45 → 47 | 0x0C88 `2d00` → `2f00` |
| 2nd Entry dly, Second(s) | 30 → 33 | 0x0CA8 `1e00` → `2100` |
| Bell delay, Minute(s) | 0 → 3 | 0x0CC8 `0000` → `0300` |
| Bell duration, Minute(s) | 10 → 13 | 0x0CE8 `0a00` → `0d00` |
| Coms delay, Second(s) | 0 → 5 | 0x0D08 `0000` → `0500` |
| Part Bell dly, Second(s) | 0 → 6, then 300 | 0x1830 `0000` → `0600` → `2c01` (not 0x0D28, which didn't move) |
| Arm by: Entry/Exit → Timed Exit | 0 → 2 | 0x0D28 `00` → `02` (not 0x0DC8, which stayed `02`) |

A full snapshot diff after the timers showed only those fields and no unmapped bytes. Everything
was then set back at the keypad, and a snapshot after the engineer logged off had the same hash
as the one before. Two earlier guesses were wrong: 0x0D28 (taken for part arm bell delay) is the
arming mode, and 0x1830 (taken for arm suite areas) is the part arm bell delay. So the map had no
arm suites resource until they were found (at 0x0D38, 2026-12-11; checked at the keypad 2026-12-14). The keypad lists the area timers Exit, Entry 1, Entry 2,
2nd Entry, Bell delay, Bell duration, Coms delay, Part bell delay, then wraps: no Confirm PA timer.

## Users (50)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x4000 | 8 × 50 | Name | verified |
| 0x4190 | 3 × 50 | Code. Test codes of 4, 5 and 6 digits (each with a 0) set at the keypad on 2026-12-07 and read with `/v1/codes/probe` (which never returns a digit): the **last four digits** are the first two bytes, a digit a nibble (0 as 0), and any digits before them are the third byte, **right-aligned behind the `D` filler**: `1234` is `12 34 DD`, `51234` is `12 34 D5`, `561234` is `12 34 56` (the probe's digit places: `1 2 3 4 D D`, `2 3 4 5 D 1`, `3 4 5 6 1 2`). Nothing else in config memory changed (snapshots identical), and no other copy of a code turned up. Delete User at the keypad only clears the code | verified, **secret** |
| 0x4226 | 4 × 50 | Proximity tag ID, `FF FF FF FF` when there's none: set for users 2–4, who carry tags. Until 2026-12-07 this was read as the keyfob ID. The firmware keeps it in the user record with the code (see Firmware), and its delete routine clears the code and the tag together. Whether the keypad's Delete User also clears the tag isn't known: snapshots skip secrets | verified (firmware, and the tags in use), **secret** (`tag`) |
| 0x5320 | 4 × 50 | Ricochet keyfob ID, `FF FF FF FF` when there's none: blank for every user (no keyfob learned). Only the radio code writes it, next to the radio device IDs at 0x51EA, and the radio receive code matches bytes 2–3 of each entry | firmware, **secret** (`keyfob`) |
| 0x42EE | 2 × 50 | Areas | verified (2026-12-05), read-only |
| 0x4352 | 2 × 50 | Options 1 (A D O R a d Y F) and Options 2 (U E D V S R C O) | verified (2026-12-05), read-only |
| 0x43B6 | 1 × 50 | User config (C Z T S U E A N) | verified (2026-12-05), read-only |
| 0x43E8 | 1 × 50 | Locked by timer: control timers 1–4 (bits 0–3), then T and C (by the manual's order). User 4 has C | verified (2026-12-06), read-only |
| 0x18B0 | 2 × 50 | Door control: the doors the user's code opens, bit (network − 1) × 8 + (device − 1) for the keypad or expander the code is entered at (the door code at 0xFA7EA checks it). All 00. Part of the user record (restored and copied with it). The keypad's "Door Ctl" page shows only once the user has Door strike; door 1 on user 5 wrote 0x18BA `01` | verified 2026-12-14 |
| 0x5E49 | 3 × 8 | A second code table, all unprogrammed (`FF EE DD`): probably the banned-code list. Read from 0x5E4A each entry shows as `EE DD FF`, so the entries start a byte earlier than first thought; the protected range now starts at 0x5E49 | located, **secret** |
| 0x5AE4 | 1 × 50 | The user type last chosen at the keypad: `FF` for users 0 and 1, `02` Manager, `03` Standard, `00` never chosen (user 4, set up as Standard). Saving a type writes it along with that type's options and config | verified, read-only (2026-12-05; `type_chosen`) |

**Setup Users, checked at the keypad, 2026-12-05**, on user 5 (no code, no
name). Setup Users opens on the first free user ("User005:"); Yes shows "Enter User Code", and
Yes with nothing typed moves on without setting a code. Areas: a digit toggles an area straight
away, Yes saves (0x42F8 `0100` → `0300`). Then the type, then Options 1: No opens the flags, a
digit toggles one, Yes saves (0x435C `87` → `8f`, Eng. Reset). Options 2 and Config only appear
once the options no longer match a preset (the type then reads Custom): Options 2 Door Strike
(0x435D `81` → `91`), Config System Tests (0x43BB `23` → `2b`, written only on leaving the screen).
Setting the type back to Standard wrote that preset (`87 81 23`), as the dashboard's type rule
expects, and also wrote 0x5AE9 `00` → `03` (the table above), which the keypad can't put back to
"never chosen". So the final snapshot differs from the first by that one byte only. The fields
stayed read-only until users were made writable (2026-12-06).

The panel doesn't store a user type: it stores options 1, 2 and config, which each type sets.
Engineer, Master, Manager and Standard all match the manual's table on this panel, so the
dashboard works the type out from them (Prevent Unset reads as Master; they're identical).

## Keypads (4 usable; tables sized for 16)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x0FA0 | 2 × 16 | Areas | verified |
| 0x0FE0 | 2 × 16 | Options | verified |
| 0x1000 | 1 × 16 | Speaker volume (stored − 1) | verified |
| 0x0FC0 | 2 × 16 | Zone mapping: zone 1 and zone 2 (0 = not mapped) | verified (2026-12-05) |
| 0x1010 | 1 × 16 | Sounder options F A F S E X C K (all on) | verified (2026-12-05) |

**Keypad Setup, checked at the keypad, 2026-12-05**. Keypad Setup opens on
keypad 1 ("RKP*1,1") and Yes steps through Areas, Mapping, Options, Volume and Sounds, then wraps.
On keypad 1: Mapping "Z1- 000, Z2- 000" set to 063 and 064 wrote 0x0FC0 `3f` and 0x0FC1 `40`, but
only once Z2 was confirmed (Yes on Z1 moves the cursor to Z2 without saving). Digits there don't
shift like a timer's: a number past 64 shows `080`, and one more 0 gives `000`. Sounds: No opens
the flags (line 1 names the one under the cursor), keys 4 and 7 turned Service and Chime off, and
Yes wrote 0x1010 `ff` → `b7`. A snapshot diff showed only those three fields; both were set back,
and the snapshot after logging off matched the one before.

INS176-15 §5.4 describes the keypad alarm keys and the effect of each option. A mapped
input uses a system zone number. The same number cannot also be used for a physical
input elsewhere. Remapping does not move the previous zone programming. The schema
links each choice to its zone text and uses the model's zone count where the mapping
field is available. The Elite 640 still omits these fields.

## Expanders (3)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x0E50 | 16 × 16 | Location text | verified (2026-12-06) |
| 0x0F50 | 2 × 16 | Areas | verified (2026-12-06) |
| 0x0F70 | 1 × 16 | Auxiliary input (0 = Not used, the manual's default) | verified, read at the keypad (2026-12-06), risk confirmation required for changes |
| 0x0F80 | 1 × 16 | Sounder options: 7 tones, all on | verified (2026-12-06) |
| 0x0F90 | 1 × 16 | Speaker volume (stored − 1: 3 reads as 4, the manual's default) | verified (2026-12-06) |
| 0x0990 | 22 | Device types and versions on the network (`C2 S3 Y2…`) | unknown |
| 0x1A80 | 240 | More expander settings | located |

The selected auxiliary input guidance follows INS176-15 §5.5, including the two line
fault polarities and the different scopes of Global omit key and Local omit key.

## Wireless (Ricochet)

Decoded from the V6.06 firmware on 2026-12-09 and checked against this panel's four devices
(a contact on zone 9, PIRs on 10–12). The Ricochet receiver is the wireless expander on the
network: it talks to the panel over the network bus (the panel's handler is 0x0DEB52, which
stores what it reports at 0x0DE18A), and the panel keeps a slot per wireless-capable zone.
**Every Ricochet table is indexed by zone − 9**, so device slot *n* (from 1) is zone *n* + 8; the
tables have room for 64 slots (zones 9–72), and the Elite 64 uses 56. Learning order doesn't
matter: an earlier note here said the IDs were "in learning order", which only looked true
because the devices sit on zones 9–12.

### Config memory

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x51EA | 3 × 64 | Device ID, by zone − 9 (`FF FF FF` empty). The panel sends it to the receiver with the type byte below | decoded (firmware) |
| 0x06E8 | 1 × 64 | Device type, by zone − 9 (`FF` empty: the panel's delete, 0x0DE95C, sets it, and wasn't seen to clear the ID above, so this says whether a device is learned). High nibble = type, in the order of the keypad's Ricochet diagnostics names: 0 Mstrs, 1 PIR, 2 Cntct, 3 Shock, 4 Sfty, 5 Sndrs, 6 PA, 7 Input, 8 Bldg, 9 EPIR, 10 Beam, 11–12 `?????`, 13 I/O, 14–15 Devel. The whole byte is the model, as Texecom's Ricochet Monitor 2.20 lists them (its `devices.txt`; the names are in `internal/memmap/ricochet.go`): `21` Premier Elite Micro Contact-W, `12` Capture P15-W or Q20-W here, both matching the labels on the devices (2026-12-21). The live record's first byte is a copy | decoded (firmware; `21` contact, `12` PIRs here) |
| 0x54D0 | 9 × 64 | What the receiver last reported about each device, by **zone − 1** (so zone 9 is 0x5518; zones 1–8 unused). Byte 0 = how many bytes follow (4 here), then the bytes. Written only by the receiver's report (0x0DE2BD), which raises byte 0 if a longer report comes; nothing in the panel reads them back, so their meaning is the receiver's. They change on their own (`Volatile`). This panel, zones 9–12: byte 1 was 21, 20, 22, 24 on 2026-12-03 and 19, 20, 21, 23 on 2026-12-21, so probably the temperature in °C (the manual says some devices report one); not checked against a thermometer. Byte 2 was `A7 A0 A3 A0`, then `A7 A4 A2 A1`: perhaps the battery, but its scale isn't known. Ricochet Monitor 2.20 doesn't help: the device record it gets from the receiver (type, ID, mode, route, signal, poll time, status, data, zone text) has no battery level or temperature, only the power fault bit. Bytes 3–4 vary. Served raw by `/v1/diagnostics/wireless`, with byte 1 as `temperature_c` | byte 1 inferred; the rest not decoded |
| 0x5710 | 9 × 64 | A second per-zone table of the same shape, cleared with the first; blank here and nothing else in the firmware uses it | unknown |
| 0x54C8 | 1 × 8 | A byte per wireless expander, sent to it when it starts (`17` for this one). Probably the "Configure Radio" setting: the receiver reports the same byte back (byte 4 of its record, below), where the low six bits are the network number and the top two the band | located; the bits inferred |
| 0x0F0 | 1 × 64 | Zone wiring: bit 7 = Ricochet, low five bits = device mode (Exp O/P 8 is 17, `91` on zone 12). The firmware's mode names, in order: Always Awake, Hybrid, Auto, then output options for Ricochet output modules (Exp O/P 1-2, 3-4, 5-6, 7-8, 1-3, 4-6, Device Specific, Exp O/P 1…8) | verified 2026-12-14 (0, 1, 2 and 17 saved at the keypad; the rest by the firmware's order) |

### Live memory (RAM)

The panel's UDL `R` live reads of these two tables come back **2 bytes higher** than the firmware's
RAM addresses (the firmware's 0x2222 is UDL live 0x2224), while 0x04CC (below) reads at its own
address. Checked 2026-12-09 by matching both tables' contents to the four devices.

The firmware read is V6.06.03 and the panel runs V6.06.02, and some variables moved between them: see
"Live memory by firmware" (under Live state).

| RAM address (UDL live) | Size | What | Status |
| --- | --- | --- | --- |
| 0x2222 (0x2224) | 7 × 64 | A live record per device, by zone − 9; byte 0 `FF` = no device | decoded (firmware, checked) |
| 0x261A (0x261C) | 11 × 128 | A pool of last-message records; a device's record says which slot is its own | decoded (firmware, checked) |
| 0x2C6E (0x2C70) | 1 × 8 | Which receiver has each block of eight wireless zones (from zone 9), as an index into the panel's expander records; `FF` none. `00 00 00 00 FF…` here: one receiver with 32 zones | decoded (firmware 0x0DC5D2, checked) |
| 0x23EA (0x23EC) | 0x23 × 16 | A record per receiver, by the index in the table above; layout below | decoded (firmware; read once here, 2026-12-21) |
| 0x04CC, 0x04D0, 0x04D4 | 4 each | Far pointers to the diagnostics screen's default texts in flash: `->???->???->XP`, ` ??>> ??>> ??@XP` and the status letters `     AAAS  PD TT` | checked |

Live record (0x2222 + 7 × (zone − 9)), as the keypad's Ricochet diagnostics (0x0E1C18) show it:

| Byte | What |
| --- | --- |
| 0 | Device type (as 0x06E8). `FF` = no device |
| 1–2 | Little-endian word. Low nibble: the mode the device last reported; next nibble: the mode the panel expects (the panel resends the device's settings when they differ); the higher bits are the panel's bookkeeping for that. The receiver's report sets the first (0x0DE1F3); 0x0DCEBE compares the two and queues the settings again when the second isn't 0 and they differ. The panel sends the first to Ricochet Monitor as the device's mode (0x0E2501), which reads bits 0–1 as unknown, asleep, awake or auto and bit 3 as walk test, except on models that list outputs of their own there (a siren, a relay) or no modes. `22 02` contact (awake), `33 03` PIRs (auto). The names are Monitor's, not compared with a device |
| 3–4 | Status flags, shown as `Status: ` and 16 letters, bit 15 first: uppercase when set. Byte 3 bits 0–2 = `AAA` (alarm inputs); byte 4 bit 7 = `S`, bit 4 = `P` power fault (low battery: the keyfob screen shows the same bit as "Low Bat"), bit 3 = `D` device fault, bits 0–1 = `TT` front and rear tamper. Ricochet Monitor gives bits 0, 1, 3 and 4 those names for any device that doesn't list its own; on Optex beams (types `A0`–`A4`) bit 3 is the detector's battery and bit 4 the radio module's, and bit 2 is a dirty smoke head (`40`), a masked detector (`93`) or a beam weakened by the weather (DQ: `A0`, `A2`). It also names each bit of byte 3 by model: `30` is contact and shock, `20` contact and two inputs, `40` smoke, heat, freeze and test, and some shock models (`2F`, `3E`, `3F`) use bits above the keypad's three. These are the same two bytes: the panel's reply to Ricochet Monitor (0x0E2496) copies byte 4 as the status and byte 3 as the data, unchanged. All the models are in `ricochetModels`; only `21` and `12` could be checked here. `S` isn't known. All clear here |
| 5 | Time since the device's last message, in 15-second steps: shown as "Msg ### mins ago" ((value + 3) / 4 minutes); 0xF0–0xFE ">1hr since msg"; `FF` "No msg recvd yet". It counted up 2 between reads 30 s apart |
| 6 | Its slot in the message pool, `FF` none |

Message record (0x261A + 11 × slot):

| Byte | What |
| --- | --- |
| 0–1 | Little-endian word: bits 0–8 = device (zone − 9); bit 9 = route and signal below are valid; bit 10 = bytes 7–10 are valid |
| 2–3 | The repeaters the message came through (Ricochet devices relay for each other): each nonzero byte is a device on the same expander, shown as its zone: number + 8 × the receiver's first block + 8 (0x0E15E6; the blocks are at 0x2C6E below). `00 00` = straight to the receiver, as all four here |
| 4–6 | Signal of each hop (byte 6 = the last hop, into the receiver), signed. The keypad shows each as a percentage: (value + 62) × 100 / 90, kept within 0–100 (the constants are at 0x0A0754). This panel: contact 14 (84%), PIRs −7 (61%), 68 and 74 (100%) |
| 7–10 | The other devices in range, little-endian: bit n − 1 = device n on the same receiver. They could relay for this one if its own path fails. `0E`, `0D`, `0B`, `07` here (devices 1–4), on 2026-12-09 and again on 2026-12-21: each has the other three. Ricochet Monitor gets the same list for each device from the receiver (its `security` record) and calls it signal security; its help says the receiver takes about 20 minutes to gather it. The diagnostics screen doesn't show it |

Receiver record (0x23EA + 0x23 × index). The names come from what the panel tells Ricochet Monitor
(0x0E2B7E) and what it logs from the receiver's status (0x0DD9A8). Not compared with the keypad or
the receiver's label yet.

| Byte | What |
| --- | --- |
| 0 | Which expander it is, from 0. It also sets its zones: the first is 8 × this + 9. `00` here |
| 1–2 | How many zones it has, then how many the panel gives it. `20 20` (32) here |
| 3 | The receiver's number among the receivers, from 0 |
| 4 | Radio: bits 0–5 = network number, bits 6–7 = band (0 = 868, 1 = 433, 2 = 866 MHz, the order of Ricochet Monitor's own table). `17` here: network 23, 868 MHz |
| 5 | Bit 7 = tamper (logged as Expander Tamper), bit 1 = radio jamming (logged as Radio Jamming). `00` here |
| 6 | Bit 0 = another receiver on the panel has the same byte 4, so they'd clash |
| 0x1D | The panel's bookkeeping while it sets the receiver up |
| 0x1E–0x20 | Firmware version. `03 01 0F` (3.1.15) here |

**Ricochet Monitor through the panel:** UDL command `r` (0x72, handled at 0x0EC1D6) carries
Monitor's own messages to the panel, which answers them from the tables above (0x0E2B7E). That is
how Wintex connects it, over the normal UDL link. The service doesn't send `r`: what it would give
us is already read from RAM, and which of its messages change something hasn't been worked out.

The keypad screen (engineer menu, Ricochet Diag) steps through zones 9–72 and shows, per device:
its type, then pages for the route (`->zone->zone->XP`), the signal of each hop, the status
letters, and the time since its last message. A second mode does the same for keyfobs by user:
last button (Logon, Disarm, Partarm, Fullarm, Panic, Aux1–3) and battery (bit 4).

## Outputs

4-byte records: output type, output group (0 not used, 1 system, 2 area, 3 zone…), areas,
attributes (U I L 1 2 3 C R), except the digi channels, which keep attributes in tables of their own. Type numbers follow the manual's lists; the digi channels read as
a textbook alarm-receiving-centre set (Fire, PA, Alarm, Armed, Fault present, Confirmed, Abort).

Every output is writable since 2026-12-13. The type byte means something different
per group, so the app has a picker per group on the same byte, shown for that group only, and the
service refuses a group change that leaves the type outside the new group's list: system and area
types index the manual's lists (verified); zone group n, control timer n, PC control n and door
control are stored as n − 1 (the output editor 0xD0B32, the output evaluator 0xE6667, the door
bits of 0x18B0: network n device d is (n − 1) × 8 + d − 1), from the firmware, so check one at the
keypad the first time it's used (0x18B0's door 1 is bit 0, checked 2026-12-14). User code entered (group 4) has no picker: its numbering isn't
known.

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x11B0 | 4 × 2 | Panel outputs (Bell SAB, Entry/Exit Mode): type, group, areas | verified, writable since 2026-12-13 (read 2026-12-06) |
| 0x1470 | 1 × 2 | Panel outputs' attributes | verified, writable since 2026-12-13 (by the pattern; not changed at the keypad) |
| 0x11D0 | 4 × 8 | Digi outputs: type, group, areas | verified, writable since 2026-12-13 (2026-12-06) |
| 0x1478 | 1 × 8 | Digi outputs' attributes (output 3 Inverted) | verified, writable since 2026-12-13 (2026-12-06) |
| 0x13F0 | 4 × 4 | Keypad outputs: type, group, areas | verified, writable since 2026-12-13 (2026-12-06) |
| 0x1500 | 1 × 4 | Keypad outputs' attributes | verified, writable since 2026-12-13 (2026-12-06) |
| 0x1430 | 4 × 8 | Digi channels 1–8: type, group, areas (the fourth byte isn't attributes, and isn't known) | addresses checked (2026-12-05) |
| 0x1510 | 1 × 8 | Digi channels 1–8: attributes | addresses checked (2026-12-05) |
| 0x5A00 | 4 × 8 | Digi channels 9–16: type, group, areas (9 Tamper Alarm, 10 Mains Power Off, 11–16 not used) | addresses checked (2026-12-05) |
| 0x5A20 | 1 × 8 | Digi channels 9–16: attributes | addresses checked (2026-12-05) |
| 0x1450, 0x1518 | 4 × 8, 1 × 8 | "Pin" outputs (the firmware's only name for them) and their attributes: 8 set to the factory's Fire, PA and so on, so probably a communicator's input pins | firmware (2026-12-11) |
| 0x11F0, 0x1480 | 4 × 64, 1 × 64 | Expander outputs, 8 a device (the first three set to the factory's), and their attributes | firmware (2026-12-11) |
| 0x1980, 0x19A0, 0x0B40, 0x0B60 | 4 × 8 each | Custom outputs 1–4: up to 8 output types each ("CUS 1,# O/P"); attributes at 0x19C0, 0x19C8, 0x0B80, 0x0B88. Custom output 1's first record is `02 0a`: group 10 isn't one of the keypad's | firmware (2026-12-11) |
| 0x1B20, 0x1B40 | 4 × 8, 1 × 8 | X-10 outputs and their attributes (all blank) | firmware (2026-12-11) |

**The firmware's output editor** (System Outputs, 0xD09B4) handles every bank alike, from three
tables in flash indexed by the menu item: counts at 0xA028C, record addresses at 0xA030C and
attribute addresses at 0xA0324 (2 panel, 8 digi, 16 digi channels, 8 pins, 4 keypad, 64 expander, 8
× 4 custom, 8 X-10; digi channels 9–16 come from 0xA033A, 0x5A00). It reads and writes a record's
areas as two bytes (+2), so each record's fourth byte is areas 13–16. Zone group outputs aren't a
bank: they're any output set to group 3 (Zone), type = the zone group.

**The rest, checked at the keypad, 2026-12-06**, the panel disarmed and
everything set back (the snapshot after logging off matched the one before):

- **Expander 1** (Expander Setup, "EXP.*1,1"; Yes steps Areas, Text, Aux I/P, Volume, Sounds):
  area D (0x0F50 `0100` → `0900`), location text "a" (0x0E50 `20` → `61`; No opens the text
  editor, a digit types, Reset deletes, Yes saves), volume 4 → 5 (0x0F90 `03` → `04`), chime tone
  off (0x0F80 `7f` → `3f`). Aux input read only ("Not Used").
- **Outputs** (nothing is wired to the digi or keypad outputs): digi output 1 and keypad output 1
  each had area D turned off (0x11D2, 0x13F2: `0f` → `07`) and Pulse 1 turned on, which landed at
  0x1478 and 0x1500, not in the records; the bytes around them (`00 00` at 0x1470, `00 00 02 …` at
  0x1478) read as tables of attributes for the panel and digi outputs. Panel outputs read only
  ("Bell SAB", "Entry/Exit Mode").
- **Text**: System Text (Global Options 5) lists Reset, Anti-code, Service, Location, Banner, Part
  arm banner and Printer header; "a" in the printer header wrote 0x11A0. Custom O/P Text (after
  item 9): outputs 1 and 2 wrote 0x1F80 and 0x1F90.
- **Read only**: zone 9's screens (Entry/Exit 1, attributes, area A, "Front Door", Chime 1,
  Remote Test Off, Mode: Always Awake) all matched; the area accounts (UDL/Digi Options 6, which
  opens on "Monitor Mode", not the manual's "Reset Digi") all blank, as decoded. The fields that
  were walked but left alone on 2026-12-05 (9 area options, 4 system timers, 30 system config
  options, clock adjustment, modem level) are now **verified, read-only** (since 2026-12-13,
  **verified, risky**: writable once the risk is confirmed).
- **Not done**: Area Arm Suites (Area Programming 2) shows "Suite01 ArmArea" and areas, but its
  editing (">*...<", where a digit didn't toggle an area) wasn't worked out; Menu left it unsaved.
  Suites were left unmapped then; they're mapped since (0x0D38, see the table). Ricochet Hybrid device mode, wireless device IDs (only shown in
  the learn and delete menu), the SMS numbers, the area Confirm PA timer (no keypad screen) and the
  user type (derived) stay as they were. (2026-12-11: suite areas came from the firmware, at
  0x0D38, which also showed the area Confirm PA timer doesn't exist. 2026-12-14: suite areas and
  the device modes checked at the keypad, under Communications.)

**System Config and System Options, checked at the keypad, 2026-12-05**.
Global Options → System Config (item 1) shows "Configuration NN" and the current choice in words;
Down steps to the next option. A read-only walk of all 59 showed the map's two labels were the wrong
way round for most options whose bit is set: option 10 read "User + Engineer" (a user code is needed
before the engineer code, as it is), not "Engineer code alone", and 02 "Clock is 24hour", not
12-hour. On these screens **No flips the option and writes it at once** (Yes moves on), so No was
only pressed after the screen matched the exact option and text. 29 options were flipped and set
back, each changing only its own bit of 0x1070–0x1077, which gave the keypad's text for both
states; 24 had their labels swapped and 14 and 15 were relabelled from the keypad's words ("Hide/View
Act. Faults", "Hide/View Exit Errors"). Left alone, so still inferred, with labels following the one
state seen: bell type, summer time, comms delay, NVM, engineer access, code tampers and their
response, engineer areas, short circuit, R/R input, user code outputs, test calls, battery test,
confirmed report, AV outputs, clock source, EN 50131, grade, keyfob PA and its sound, PSU battery,
lost expander (its label stays as it was: "Exp Loss Tamp" doesn't settle it), keyfob battery,
keyfob arming and its second step, wrong codes, PD 6662, aux input, battery replacement, remote
arming. System Options (item 2): one value a screen, Down to the next; No starts editing, digits
shift in, Yes saves at once. Advisory and chime volume (stored − 1), re-arms, anti-code resets,
multiple knocks and quick count each moved their byte of 0x1078–0x107E; the clock adjustment and
modem level were skipped. Speaker Tones (item 8): a flag screen whose change landed at 0x0C47
(`ff` → `bf` with tone 7 off), not 0x1A71. Snapshot diffs showed nothing else; everything was set
back and the snapshot after logging off matched the one before.

The configuration descriptions follow INS176-15 §5.3. Options 40 and 49 depend on keyfob PA
(38) and two-step keyfob arming (48) respectively. The clock adjustment is a signed correction
in seconds at midnight. Clock synchronisation by another system is installation-specific.
The Global Options text menus are on pp. 76–77. Location text is edited under System Text
and displayed in Engineer Utilities. Custom output messages 1 and 2 are silent, while 3 and
4 include an audible warning.

**Digi channels, checked at the keypad, 2026-12-05**. System Outputs →
Digi Channels (item 2) lists 16 channels, Down stepping through them; 1–8 matched the records at
0x1430, but 9 showed Tamper Alarm and 10 Mains Power Off, which the records at 0x1450 don't hold.
Yes on a channel opens its attributes (No opens the flags, a digit toggles, Yes saves, Yes again
leaves); No on the type picks the group ("> Area type"), then Yes gives "Area:11<ABCD": digits type
the type number (two digits, shifting), Yes moves the cursor to the areas, a digit toggles one, Yes
saves. Channel 1: type 11 → 14 and area D off wrote 0x1430 `0b020f00` → `0e020700`; Pulse 1 wrote
0x1510 `00` → `08`. Channel 9: area D off wrote 0x5A02 `0f` → `07`; Pulse 1 wrote 0x5A20 (after
leaving the attributes screen). Snapshot diffs showed nothing else; all were set back and the
snapshot after logging off matched the one before. The output fields stay inferred: they also
cover the panel, digi and keypad outputs, which weren't changed (panel output 1 is the bell).

**The remaining settings, checked at the keypad, 2026-12-06 evening**. The
engineer menu was driven from the virtual keypad as before, the panel unset, each change on
something unused and set back straight away, and the snapshot after logging off had the same hash
as the one before (38 and 46).

- **Suite Arm Modes** (Area Programming 4): one screen a suite, Down to the next (four). Suite 4 set
  to Entry/Exit, Exit Terminator and back to Timed Exit wrote 0x0DCB `00`, `01`, `02`; the list
  goes on to Instant and Deferred. **Suite Arm Text** (3): "a" on suite 4 wrote 0x0618.
- **Area Arm Suites** (2): every suite shows `....`. No opens `>*...<`; Down and Up move a cursor
  (the area under it lowercase, line 1 its area text); a digit moves the cursor to that area; Part
  and Chime leave without saving; Yes saves and leaves. No, 4, Yes changed nothing in memory. So
  which areas a suite arms is still unmapped.
- **Holiday Dates** (Global Options 7): 24 dates shown `dd/mm/yy`, Up and Down to step, No to edit
  (digits shift in from the right), Yes to save. Dates 1, 8, 9, 23 and 24 were set and cleared:
  0x17F0, 0x17FE, 0x5A2E, 0x5A4A and 0x5A4C, two banks as with the digi channels.
- **Control Timers** (Global Options 4): four timers, Down to the next; Yes steps a on, a on days,
  a off, a off days, then b. Times: No, four digits, Yes. Days: No, a digit toggles a day (shown
  `Su Mo Tu We Th Fr Sa HO`), Yes. Every field of timer 4 and timer 1's a-on time was set and cleared.
- **PC Output Text** (Global Options 9): four outputs; "a" on output 4 wrote 0x260.
- **Monitor Hardware** (Global Options 3): `P A O B A L B`, all on. Not changed (no-touch).
- **Zone Setup**, zone 40 (unused; zones wrap at 40 here): after Wiring come Group (`00`, No then
  digits) and Learn. Remote Test: No flips it at once; On wrote bit 2 of the chime byte (0x077
  `00` → `04`), so the chime field is now bits 0–1 only. Group 1 wrote 0x207. No DD 243 screen per
  zone: DD 243 is system config 28.
- **Setup Users**, user 5 (no code): after Options 1 comes "Locked by timer" with six flags; timer
  4 wrote 0x43ED `00` → `08`. Door Control only appears for users with Door Strike, which wasn't
  given.

## Global options

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x1020 | 2 × 32 | System timers 00–31 in the manual's order (keypad lock 90 s, soak test 14 days…) | verified (2026-12-05), except 14 ATS fault, 19 service interval and 20 test call |
| 0x1B50 | 2 × 6 | System timers 32–37: supervision 120 min, poll IP, confirmed PA 8 h, seismic timers 1–3 | verified (2026-12-05), except 33 poll IP |
| 0x1070 | 8 | System config 00–58, one bit each (option n: byte n/8, bit n%8). Which choice is the clear bit varies; the map's labels follow the keypad (01 Bell is an SAB, 02 24-hour clock, 03 Auto BST, 05 Area bell time, 09 NVM unlocked, 10 User + Engineer) | verified (2026-12-05) for 29 options |
| 0x1078 | 8 | System options 0–7: volumes (stored − 1), re-arms, anti-code resets, multiple knocks, clock adjustment (50 = none), quick count, modem level | verified (2026-12-05) but clock adjustment and modem level |
| 0x0C47 | 1 | Panel speaker tones (all seven on; bit 7 also set) | verified (2026-12-05) |
| 0x1100–0x11AF | | System text: reset, anti-code and service messages, location text, banners | verified |
| 0x11A0 | 16 | Printer header | verified (2026-12-06) |
| 0x1800 | 16 × 3 | Part arm text | verified |
| 0x1F80 | 16 × 4 | Custom output text | verified (2026-12-06: 1 and 2 changed) |
| 0x1080 | 16 × 4 | Control timers: a on, a off (hhmm as a 16-bit number), a on days, a off days, b on, b off, b on days, b off days (bit 0 Sunday … bit 6 Saturday, bit 7 Holidays), 4 bytes not seen to change. 0x10C0–0x10FF zero: room for 8 | verified (2026-12-06) |
| 0x17F0, 0x5A2E | 2 × 8, 2 × 16 | Holiday dates 1–8 and 9–24: (year − 2000) << 9 \| month << 5 \| day, little-endian; 0 unset | verified (2026-12-06) |
| 0x1A71 | 1 | Monitor Hardware (Global Options 4, editor 0xC49DC): bits 0–6 = " P A O B A L B", ATS path faults, power failure, power outputs/charger, bell tamper, aux tamper/fault, panel lid tamper, battery faults; `7f`, all monitored. ATS path faults off wrote `7e` | verified 2026-12-14 |
| 0x1698 | 4 | All FF | unknown |
| | | Language and country code | not found yet |

**System timers, checked at the keypad, 2026-12-05**. Global Options → System
Timers lists 38 timers in number order (00 Exit Settle Time … 34 Conf PA Timer, then Seismic
Timer 1–3), Yes moving to the next. First a walk with Yes only: every value on screen matched the
map. Then each timer except four was raised (+3, or 0 → 3), and memory read straight after each
save showed the new value, little-endian, at 0x1020 + 2n (0x1B50 + 2(n − 32) from timer 32), for
all 34. A full snapshot diff then showed those 31 mapped fields and three unmapped bytes (0x1B56,
0x1B58, 0x1B5A: the seismic timers, now mapped) and nothing else. All were set back, and the
snapshot after logging off had the same hash as the one before. Not changed, so still inferred:
14 ATS fault delay, 19 service interval, 20 test call every, 33 poll IP every (communications, and
a service interval could set a service date).

The keypad's units corrected the map's guesses: pulse period 3, ATS fault delay, warning delay,
fire bell delay and poll IP are in minutes; battery test time and the min. and max. random times
in seconds; the confirmed PA timer in hours; the service interval in weeks; zone response in
steps of 8 ms (shown "x8mSec").

## Communications

Mapped from the UDL/Digi Options menu's editors in the firmware (2026-12-11), then checked at the
keypad on 2026-12-14 (below the table): everything outside the ARCs was changed
and set back except the UDL options, com ports and encrypted ports, which were only read (the app's
own UDL login and the bridge depend on them). Status "firmware" means read from the code that edits
it and not yet changed at the keypad; the app shows it read-only.
The test panel isn't monitored: every ARC holds the factory values (protocol Disabled, 3 attempts,
reporting and restoring all of channels 1–8, open/close on channel 4, areas A–D, reports `77`), the
same in all five, which is how the layout was checked.

**ARCs** (Program Digi, 0xC7F9E; `arcs` in the app). Five ARCs: 1–3 in one block, 4–5 in another.
Every row below is **verified** (2026-12-15, on ARC 1 and ARC 4; ARCs 2, 3 and 5 by the strides); the
protocol and the two numbers are **verified, risky**.

| What | ARCs 1–3 | ARCs 4–5 | Size |
| --- | --- | --- | --- |
| Primary number | 0x1520 + 24n | 0x5C65 + 24(n−3) | 24 |
| Secondary number | 0x17A0 + 24n | 0x5CB7 + 24(n−3) | 24 |
| Account number | 0x1568 + 8n | 0x5C95 + 8(n−3) | 6 |
| Client ID ("Client ID:") | 0x0D58 + 6n | (same, contiguous) | 6 |
| Protocol: 0 Disabled, 1 Fast Format, 2 Contact ID, 3 SIA Level II, 4 EasyCom pager, 5 SMS messaging, 6 Speech module, 7 Texecom Connect, 8 SIA DC-09 | 0x1582 + n | 0x5CA5 + (n−3) | 1 |
| Dialling attempts | 0x1585 + n | 0x5CA7 + (n−3) | 1 |
| Reporting channels 1–8, restoring 1–8, open/close on | 0x1588, 0x158B, 0x158E (+ n) | 0x5CA9, 0x5CAB, 0x5CAD (+ n−3) | 1 each |
| Report areas | 0x1592 + 2n | 0x5CAF + 2(n−3) | 2 |
| Config 1, " A S R G V F I T" (use area accounts, SIA I/UCP, Radio-Pad, GSM, activate AV, GSM first, connect via IP, send SIA text) | 0x1598 + n | 0x5CB3 + (n−3) | 1 |
| Reports, " P A O B M T C R" (priority alarms, normal alarms, open/close, (un)omits, maintenance, tamper alarms, test calls, restores) | 0x159B + n | 0x5CB5 + (n−3) | 1 |
| Reporting channels 9–16, restoring 9–16 | 0x5A28, 0x5A2B (+ n) | 0x5CE9, 0x5CEB (+ n−3) | 1 each |
| Config 2, " 1 2 3 P A" (use com port 1, 2, 3, add push message, log acks) | 0x5AE1 + n | 0x5CE7 + (n−3) | 1 |

**The rest of the menu:**

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x1580 | 1 | Digi Options, " E P 3 B U A": digi enabled, pulse dialling, pulse after 3, blind dialling, use MSN/pre-dial, dial all numbers. `21` here. Blind dialling on wrote `29` | verified, risky (starts dialling once an ARC is set up) |
| 0x1680 | 24 | MSN/Pre-Dial No. | verified |
| 0x15A0 | 6 × 16 (stride 8) | Area Accounts (" Area @ Account:"), `areas.account`. 0x0D58, once taken for these, is the ARCs' client IDs | verified (areas A and B) |
| 0x1620 | 24 × 3 | UDL call-back numbers ("Call Back No. $:") | verified |
| 0x1668 | 16 | UDL password. The protected range was 0x1668–0x167F until 2026-12-11; the firmware's editor copies 16 bytes, so it's now 0x1668–0x1677 and the UDL options and com port modules after it are shown. Padded with spaces, as other text is: Wintex pads the account's UDL password to 16 and writes it here (0x55A6D2), and its V6 defaults hold 16 spaces | verified (firmware, and the login), **secret** (`udl_password`) |
| 0x1678 | 1 | UDL Options, " A M D L A K": DL attended, manual call-back, call defeat on, armed DL limited, any area armed, online RKP = off. The keypad's " * M D * * *" matched `06`; not changed | verified, risky (can stop UDL answering) |
| 0x1679, 0x167A | 1 each | Rings required (5), UDL dial attempts (3) | verified |
| 0x167B, 0x167C, 0x167D, 0x5A4E, 0x167E | 1 each | Com Port Setup: what's fitted to the onboard digicom, com ports 1, 2 and 3, and the expansion port. Ports: the list at text 0x5398 (0 Nothing fitted, 1 Com300, 2 Com2400, 3 ComISDN, 4 ComIP, 5 Modem unit, 6 Radio-Pad, 7 GSM, 8 Crestron, 9 SIP, 10 RadioPlus, 11 Inovonics, 12 Emizon/WebWayOne, 13 X-10, 14 IRIS IP, 15 SmartCom, 16 Texecom SPT; the onboard digicom offers the first 5 and then IRIS IP as 5; this panel's list stops at SmartCom, the firmware adding Texecom SPT only when RAM 0x3830 is 'c'). Expansion port: 0 Nothing fitted, AV module, iD module, X10 module, Premier OP8, Memory module, Speech module | verified, risky 2026-12-15 (com port 1, the bridge's, by the address rule) |
| 0x0A60/0x0A70, 0x5A4F/0x5A6F, 0x5A5F/0x5A7F | 16 each | Two strings per com port 1, 2, 3, blanked when its module changes. 0x0A90 and 0x5A8F, 0x5A97 hold `10001` (a ComIP port) | located |
| 0x159E | 1 | DualCom Inside setting (the screen talks to the module live) | located |
| 0x1A30, 0x1A40 | 16 each | SMS Centre Pri. and Sec.: the text message service centre, not where texts go (once taken for "SMS numbers") | verified |
| 0x1A50 | 16 | Modem setup string | verified |
| 0x1591 | 1 | Modem speed: 0 2400, 1 4800, 2 9600, 3 19200, 4 38400 (the keypad's list) | verified |
| 0x19D0 + 32n, 0x19E0 + 32n, 0x1A61 + 2n | 16, 16, 2 | Radio-Pad ARC 1–3 primary and secondary numbers and prefix (Setup Radio-Pad, 0xC92C8; table at 0xA02D6) | verified |
| 0x1A60 | 1 | Radio-Pad attempts | verified |
| 0x1AD0 + 24n | 24 × 3 | AV module numbers 1–3 (Setup AV Module, 0xC909E) | verified |
| 0x1B18, 0x1B19 | 1, 2 | AV dial attempts (3) and re-dial delay (30 minutes, two bytes low first) | verified |
| 0x52C0, 0x52E0 | 32 each | GPRS access point name and user name (Setup GPRS Data, 0xC97FC) | verified |
| 0x5300 | 32 | GPRS password | firmware, **secret** (`gprs_password`) |
| 0x5CF4 | 32 | Encryption key (Setup Modules, Encryption Key?, 0xD41FC). Also taken for the Unique ID and radio keys | **secret** |
| 0x5D14 | 1 | Encrypted ports: com ports 1–3 (bits 0–2). The keypad names flag 1 "Com Port 1"; `00`, none encrypted. COM3 on wrote `04` (2026-12-15) | verified, risky |
| 0x7090–0x7537 | | ComIP / ComWiFi / 4G and DualCom: an IP address and port, APNs, account. Wintex's PE64_V6 default image lays out: 0x7090 a destination `IP:port` (default `172.16.10.10:9000`, ~20 bytes, byte 0x33 at 0x70AE); 0x7240 an APN (`apn5.com`); 0x72C4/0x72CC the Module PINs below (defaults `999999`, `4321`); 0x74B8 a second APN (`apn6.com`); then a CSL DualCom block — 0x74F8 host (`csldual.com`), 0x7518 GPRS user/APN (`dualcomgprs19`), 0x7528 account/chip (`QO680677`). Field widths unconfirmed; the names are from the defaults and Wintex's `gbSmartComIP`/`lbAccountRef` forms, not the firmware | located; defaults from Wintex (2026-12-13) |
| 0x72C4 | 16 | Module PINs | **secret** |

**Reporting codes** have no keypad screen (Wintex only). Each zone type and each other event holds
an **index** into one of two code tables, not the code itself. Placed from Wintex's report-code
editor (its form setup at 0x67CD23 for panel type 0x13; its "Report Codes.txt" export at
0x67ED80), and checked against Wintex's Elite 64 V6 default image (2026-12-13): every zone type's
codes, and 106 of the first 109 events', decode to the defaults Wintex itself lists for them.

| Address | Size | What |
| --- | --- | --- |
| 0x1D50, then 0x5D1D | 2 × 141, then 2 × 3 | Contact ID code table: three digits in two bytes, A for 0 (`01 1A` = 110). Index 0 is 000, not reported |
| 0x1E6C, then 0x5D81 | 2 × 128, then 2 × 12 | SIA code table, two letters (`FA`, `BA`...). Index 0 is `**`, not reported |
| 0x1B80 + t | 22 × 1 | Contact ID code (index) per zone type t, sent for alarm and restore (Contact ID's qualifier tells them apart) |
| 0x1C00 + t | 22 × 1 | Contact ID code per zone type for bypass and unbypass |
| 0x1C20 + 2t | 22 × 2 | SIA alarm, restore code per zone type |
| 0x1D20 + 2t | 22 × 2 | SIA bypass, unbypass code per zone type |
| 0x1B96 + e, then 0x5950 + (e − 103) | 103 + 14 | Contact ID code per event e (Keypad Medical, Keypad Fire... in Wintex's order) |
| 0x1C4C + 2e, then 0x5982 + 2(e − 103) | 103 × 2 + 14 × 2 | SIA code, restore code per event |
| 0x0B90, then 0x605E | 1 × 139, then 1 × 12 | Each event's report class 0–7, the Reports bits above (priority alarm ... restores) |
| 0x5FFA | 2 × 12 | More Contact ID codes (`07 51`...) |

Wintex names up to 117 events depending on firmware level (lists of 101, 103, 108, 109 and 117).
The V6 default image programs 109 (to ACK Received) and leaves the rest of the second tables 0xFF;
the test Elite 64 (V6.06.02) programs all 117. **Verified 2026-12-15** by reading 0x1B80-0x1F6B,
0x5950-0x599D and 0x5D1D-0x5D98 from it: both code tables are the defaults byte for byte, every zone
type and event holds its default code at the address above (Recipe Trigger has no SIA code, as
Wintex's list has it), and the gaps between tables (0x1BFD, 0x1C16, 0x1D1A, 0x1D4C) are 0xFF. Served
as `zone_reports` and `event_reports`, writable behind a risk to confirm: a wrong report code sends
the alarm receiving centre the wrong alarm. The code
tables themselves aren't served; the options are their default contents.
On the other models the code tables and the last 14 events move: see Firmware, "Other models'
firmware".

The menu's items, from text entry 0x4830, and their editors: Reset Digi?, Start Test Call (0xD3796),
MSN/Pre-Dial No., Program Digi (0xC7F9E), Connect App (0xD4658, reads the ARC settings to find the
Connect one), Digi Options (0xC8FC4), UDL Options (0xC78A4), Area Accounts (0xC7E90), Setup Modules
(0xC993C: Setup Radio-Pad, AV Module, IP Data, GPRS Data, Encrypted Ports, Encryption Key, SMS Centre
Pri./Sec., Modem Setup Stg., Modem Speed, Pad Serial No., Pad NUA, from text 0x519A), Com Port Setup
(0xC64E0), DualCom Inside (0xC5D88), Monitor Mode.

**Checked at the keypad, 2026-12-14**, every area unset, each change set back
and read back over UDL (the scratch evidence is in the session notes):

- Text fields: "1" typed and blanked again on call-back numbers 1–3, MSN/pre-dial, area accounts A
  and B (0x15A0, 0x15A8: stride 8), Radio-Pad ARC 1–3 primary, secondary and prefix, AV numbers
  1–3, GPRS access point name and user name, and the modem setup string ("." in its ABC mode). The
  SMS centres hold factory numbers: their first digit went 0 → 1 → 0. The GPRS editor's first key
  after No only shows the mode (123 → CLR → ABC), so "1" there takes two presses.
- Numbers: rings 5 → 56 → 5, UDL dial attempts 3 → 4 → 3, Radio-Pad and AV attempts 3 → 4 → 3, AV
  re-dial delay 30 → 300 → 30 (`2c 01`; the keypad says "Minute(s)").
- Digi options: blind dialling on, `21` → `29` → `21`. Modem speed: 4800 saved `01`, 2400 `00`.
- Only read, never changed (the app's UDL login and the bridge depend on them): UDL options
  (" * M D * * *" = `06`), encrypted ports (`00`), and the com ports (all "Nothing Fitted" = `00`).
  All-zero bytes don't tell the values apart, so the com and encrypted ports stayed "firmware" until
  the next day (below).
- Elsewhere: Time Arm Areas, Monitor Hardware, Door Ctl, Area Arm Suites and the Ricochet device
  mode, each with its row above. In Area Arm Suites only area A was seen to toggle (2 and 4 showed
  no change on the editor's screen); why isn't known.
- Not done: Custom alarm and seismic attributes (they need a zone set to Custom alarm, which can
  raise one). The ARCs followed the next day.

**ARCs, checked at the keypad, 2026-12-15**, baseline snapshot #61, every area
unset. Program Digi opens on "ARC 1 Protocol:"; Up and Down on that page change ARC (Up from 1 goes
to 5), Yes steps through the ARC's pages and back round to the protocol, and in the protocol list a
digit picks a protocol. The pages depend on the protocol: Contact ID and SIA DC-09 show the two
numbers, account, dialling attempts, report areas, reports, Config 1 and Config 2 (SIA DC-09 adds
Client ID); Fast Format swaps report areas and reports for Reporting 1..8, Restoring 1..8,
Open/Close on, Reporting 9..16 and Restoring 9..16. While Disabled only the protocol shows.

The schema uses `used_when` to describe those protocol choices and Fast Format channels.
Disabled slots keep their stored values. INS176-15 pp. 94–95 covers Program Digi, including
the EasyCom protocol options and the Texecom Connect account exception. The keypad characters
for Digi and UDL above follow the V6 menu order, with their meanings from pp. 95 and 98.
System config 24 selects the test call interval (System timers 20) or control timer 4.
These hints leave the stored values and write checks unchanged.

On ARC 1 and ARC 4 the protocol was set to Fast Format (`01`), Contact ID (`02`) and SIA DC-09
(`08`), and back to Disabled (`00`). With it set: "1" typed into each number, the account and the
client ID and blanked again; attempts 3 → 4 → 3; channel 8 off and on in each reporting and
restoring page (`ff` → `7f`), open/close gaining channel 1 (`08` → `09`); report areas without D
(`0f` → `07`); reports with (un)omits (`77` → `7f`); Config 1's Use area accounts (`01`) and
Config 2's Log acks (`10`). The keypad's names for every Config 1 and 2 flag match the table. ARC
4's client ID is 0x0D6A, so all five share one table at 0x0D58. Each ARC's bytes read back as they
started, and the snapshot after logging off was identical to #61. Nothing was fitted to dial out
(the onboard digicom and every com port read "Nothing Fitted"), and no fault was raised.

**Com ports, encrypted ports, Custom alarm and seismic, checked at the keypad, 2026-12-15**,
baseline snapshot #63, every area unset. Com port 1 carries the bridge, so it and
its encryption flag weren't touched.

- Com Port Setup: Crestron on com ports 2 and 3 wrote 0x167D and 0x5A4E `08`, Speech module on the
  expansion port 0x167E `06`, IRIS IP on the onboard digicom 0x167B `05`; each set back to Nothing
  fitted. Only the module byte changes (the editor, 0xC64E0, rewrites the port strings only when IRIS
  is chosen for com ports 1–3).
- Encrypted Ports: the cursor names "Com Port 1/2/3"; COM3 on wrote 0x5D14 `04`, and off `00`.
- Zone 12 (the wireless bathroom PIR, secure) made Custom (`13`): its screens become "Respon1"
  (INTERNAL, BELL/STROBE, MONITOR 24Hr, ENABLE COMS, WARNING REQ.) and "Respon2" (Seismic Zone,
  Ref., Twin and Deb. Seismic Att). Warning required wrote 0x005B `80`, Deb. seismic 0x5BB7 `80`,
  both cleared. Monitor 24 hr was never turned on. Choosing a type at the keypad resets attributes 1
  and 2 to the type's defaults (Custom `00 00`, Guard `01 20`), so after going back to Guard
  attributes 1 needed flags 3–5 again (`1d`). The app's type write changes only the type byte.
- The snapshot after logging off (#65) matched #63.
- **Side effect: two system flags stayed on.** With IRIS on the onboard digicom the panel logged a
  telephone line fault (restored 12 s later), No ATS Path (restored at logoff) and "Communication
  Port", which set system flag 39, Com 2 Fault; Crestron on com port 3 set flag 57, Com 3 Power On.
  Arming isn't affected (every area stayed ready); the keypad shows "System Alerts!". What clears
  them (firmware, every write to the flag bits, 2026-12-15):
  - Com n Fault (flags 38–40, RAM 0x16B2 bits 6–8): 0xDA618 counts missed replies, sets the flag
    after 5 and clears it on a good reply. 0xF5B84, which applies the com port settings (at
    startup, after a code is entered, and via 0xEB4F6 after a UDL frame on COM1–3), compares each
    port's module in config (0x167C, 0x167D, 0x5A4E) with the one running (RAM 0x305F, 0x3296,
    0x34CD) and, when they differ, clears that port's fault and restarts it. 0xC7652 clears all
    three after a code is entered, but only while RAM 0x3B23 is 1 (SmartCom/modem paths). So a
    change of the port's module clears it: setting com port 2 to Crestron and back to Nothing
    fitted from the app (19:09, two journalled writes) cleared Com 2 Fault, and no Com 2 Power On
    was left behind.
  - Com n Power On (flags 55–57, RAM 0x16B4 bits 7–9): cleared only at 0xD7AF9, in the port's
    module task (0xD755A), when a module there is working; 0xF5B84 doesn't touch it. So Com 3
    Power On needs a power cycle (or a working module on com port 3). The flags aren't saved:
    0xBD0CA writes their RAM address to config 0x1FE0 (Logs and housekeeping), it doesn't restore them.
  - Connect 0xE0 isn't a way out: it restarts into the firmware loader (`connect-protocol.md`).

## Logs and housekeeping

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x1FFE / 0x2000 | 8 × 500 | System log and its pointer (next slot) | verified |
| 0x1FC8 / 0x2FA0 | 8 × 500 | Mandatory log (EN 50131 events: arming, tampers, mains, code and setting changes) and its pointer | decoded |
| 0x3F40 | 8 × 20 | Alarm log: zone, panel and expander tampers and alarms (the log routine writes entries of group 1, 3 and 11 here). Its pointer is the **byte at 0x1FDC**, the next slot to write (found in the firmware; on the panel 0x0F, and slot 14 holds the newest entry) | decoded |
| 0x1FC6–0x1FDF | | Panel serial number (BCD) and bytes Wintex reads first | located |
| 0x1FE0–0x1FFD | 2 × 15 | **Where the panel keeps its live state**: RAM addresses, low byte first, that the firmware writes at every start (0xBD0CA on), so a UDL reader can find them on any version. In order: system flags, area flags, clock, control timers, PC control outputs, panel outputs, digi outputs, digi channels, then 0x1C14, 0x1122 (zones' live words), the value at 0x1062, 0x0C08 (keypad frame), 0x10E4, 0x0F20 and 0x101A (panel message). 0x21BE goes to 0x1A72 the same way. Read on the test panel 2026-12-22: `ae 16 70 15 0a 38 4f 39 50 39 51 39 52 39 8c 16 14 1c 22 11 00 00 08 0c e4 10 20 0f 1a 10` | firmware, read on the panel |
| 0x5FD9 | 16 | Same bytes as pytexalarm's Elite 24: firmware data | unknown |
| 0x7800–0x7FEF | 2,032 | A byte ring of variable-length records: the firmware's routine at 0xB2482 appends from a RAM buffer, write pointer at 0x7FF0 (word), the other word at 0x7FF2 probably the read pointer; the defaults clear it to FF. One writer, called from the main loop, adds an `O` marker about every 18 hours, and this panel's ring is full of them (`FF FF 21 FD 54 4F` repeated): an internal diagnostic trace, nothing a user sets | firmware |
| 0x169E, 0x169F | 1 each | Firmware upgrade markers: Connect command 0xE1 writes `55` to 0x169E, and 0xE2 mode 5 turns it to `AA` (this panel has `AA`); 0xE0 writes `55` to 0x169F and reboots (see `connect-protocol.md`) | firmware |
| 0x1A67–0x1A6C | 2 × 3 | Connect event-message flags for serial ports 0–2, written by Connect command 37 | firmware |
| 0x7FFE | 1 | `AA` marker | unknown |

## Live state (not config memory)

| What | Source | Status |
| --- | --- | --- |
| Area state, zone state, alarms, tampers, faults, power, panel model and firmware | Connect | shown in the dashboard and HA |
| System flags | Connect 10: RAM 0x16AE–0x16B5, 64 flags, flag n in byte n/8, bit n%8, in the order of the system output types (`connect.SystemFlags`; Firmware, below) | firmware (2026-12-13); the test panel's quiet reading (2026-12-05) decodes as System Open, UDL Call Active and Com 1 Power On; `GET /v1/alerts` (`system`) |
| Virtual keypad screen (what Connect's Get LCD Display returns; UDL `K` and Connect keypresses drive it) | UDL `R` 0x0C0A, a copy at 0x0CA7 after 8 code-entry slots at 0x0C9F (`-` = empty) | checked on the Elite 64, 2026-12-04 |
| Wired keypad screen (the test panel's one keypad) | UDL `R` 0x0EAF | checked on the Elite 64, 2026-12-04: showed "Alarm Engineer / Working On Site." while the virtual keypad was in the engineer menu |
| Clock | Connect Get/Set Date Time (23, 24: day, month, year − 2000, hour, minute, second), used by `/v1/clock`. Wintex writes it over UDL at 0x3069 on the Elite 24 | both work on the test Elite 64 (2026-12-05): 23's layout matches, and 24 set the clock from 32 s slow to on time; the panel logs "Date Changed" and "Time Changed" |
| Code-entry slots, 0x0C9F–0x0CA6, and the same in each keypad session (0x0D21, 0x0DA3, 0x0E25) and the wired keypads' block (0x0EA7) | UDL `R`: digits being typed may show there, so raw reads zero them (`LiveProtected`) | the first located 2026-12-04; the rest from the firmware 2026-12-17 |
| Wireless signal, battery and last message | RAM 0x2222 and 0x261A (above; UDL live 2 bytes higher) | decoded from the firmware 2026-12-09, not read by the service yet |
| Network device status (keypads and expanders) | Live 0x0F00–0x0FED, 0x168E, 0x1696 and config 0x1FCA, from the keypad's View RKP Status (firmware 0xD31CC) and View Exp. Status (0xD2D04). Slot s = network s/8+1, device s%8+1. 0x0F00+s / 0x0F10+s keypad / expander fitted (0 = "NOT FITTED"; `32` on the test panel's); 0x0F20+s / 0x0F30+s error counts; 0x0F42 / 0x0F44 keypads / expanders present (bit s; Confirm Devices, 0xD292C, copies them to config 0x1FCA / 0x1FCC, and confirmed but not present is the "RKP n,n LOST" / "EXP n,n LOST" fault); 0x0F48 / 0x0F4E tampers (bit s); 0x168E keypad outputs (bit s); expanders: 0x1696+s outputs (bit n−1), 0x0F5A+s volts (FF = not reported; raw × 5/256 × 4, or × 0.019140625 × 4.3 when bit s of 0x0FBC is clear, firmware 0xF37CA), 0x0F6A+s aux input (< 80 = low), 0x0FBE+s PSU (bit 7 fitted, bits 0–4 the screen's "A12FT", meanings unconfirmed), 0x0FCE+s PSU volts, 0x0FDE+s PSU current (raw × 5/256 × 64.649 × 10 mA). The test panel's (2026-12-11): keypad 1 and expander 1 fitted, present and confirmed, the expander with 4 errors, no volts and its aux input low | firmware, read live (2026-12-11); `GET /v1/diagnostics/devices` |
| Activation counts | Not in the panel's memory as far as the firmware shows; the service counts zone activity from live events | — |
| PC control outputs | Live 0x3950 (firmware 0x394E), bit n−1 = PC output n (1–8); an output of type PC control n follows it. Switched with Connect's 18 and 19, the keypad's PC output menu (firmware 0xD04B8) and SMS commands (docs/connect-protocol.md) | firmware; the address from the panel's own table, and read `00` with Connect's 18 also answering all off (2026-12-22); `GET /v1/outputs`, `POST /v1/outputs/pc/{n}` |
| Control timers' state | Live 0x394F (firmware 0x394D; `memmap.LiveControlFor`), bit n−1 = control timer n (1–4). The timer engine (firmware 0xF07CC) sets a bit at the timer's on time and clears it at the off time, raising rising and falling edges (0x3833, 0x3834) against its last copy (0x3832), so a change made from outside counts too. Outputs of type Control timer n follow it (output evaluator 0xE6667), users locked by timer n can't use their code while it's on (0xC1201, config 0x43E8), and Time Arm Areas (0x0E28, 0x0E38) arm and disarm on its edges. The keypad's timer menu (0xD25C0) toggles the bits; a UDL live write to it is reported as a timer change (0xEBB28), which is how Wintex switches them. Read 2026-12-22: `00`, as with no schedules set. (Until then this said live 0x394D, which read `0b`: that's another variable, below) | verified 2026-12-22 (the panel's own table, and a schedule switching timer 3); `GET /v1/outputs`, `POST /v1/timers/{n}` |
| Keypad LEDs | UDL `R` 0x0C2B, one byte. The virtual keypad's frame is 0x0C08–0x0C2C: its screen at 0x0C0A, then the speaker's sound mask (0x0C2A, a copy of 0x392D), the lights (0x0C2B) and the key Connect last pressed (0x0C2C, command 12). The keypad routine (firmware 0xE6F76) builds each wired keypad's lights from its areas and writes them to 0x0C2B too, so with one keypad fitted they're that keypad's. Bit 0 mains off (RAM 0x38D7: mains low for about a second; the keypad's own copy carries its output, 0x168E, instead); bit 1 armed (area flag 21; with RAM 0x17FE bit 7 a copy of bit 0); bit 2 ready (area flag 16), flashing while an area can only be force armed (flag 25); bit 4 attention: on for reset required (flag 36), flashing for service required or confirm devices (system flags 8 and 7) or a failed soak test (area flag 43); bit 5 zones omitted (flag 34, or RAM 0x1610). Flashing follows the seconds counter (RAM 0x380A bit 0). While RAM 0x3831 is zero only bit 0 is kept (and bit 1 with 0x1058 bit 2 and 0x17FE bit 7): the panel hiding its indications until a code is entered, probably (what sets 0x3831 isn't decoded). Seen on the panel (2026-12-13): unset, every zone clear, the byte had ready off and the hall keypad's ready light was off too | firmware (2026-12-13), read on the panel; `GET /v1/display` (`leds`) |
| Panel message | RAM 0x101A, 32 bytes: the message Connect 14, Wintex and SMS write. The keypads' idle screens show it while its first byte isn't zero and their areas are unset or fully set; a code at a keypad zeroes it. No timeout | firmware (2026-12-13); `POST /v1/keypad/message` |
| Reset Required | RAM 0x15B8 (area flag 36): set only by the engineer reset area options, so an engineer or anti-code reset is due. Connect's reset (9) clears it all the same, so the service never sends one while it's set | firmware (2026-12-13) |

### Live memory by firmware

The firmware addresses in this file are V6.06.03's. The test panel runs V6.06.02, which keeps
everything from somewhere between 0x21BE and 0x2222 up to at least 0x395E **2 bytes higher**; below
that nothing moved. So an address in that range goes by the exact firmware, never the V6.06 series
(`memmap.LiveStateFor`, `memmap.LiveControlFor`), and live memory is written only where the address
was confirmed on a panel with that firmware.

Checked on the test panel, 2026-12-22, by reading, then at the keypad:

| What | Firmware (V6.06.03) | Live (V6.06.02) | How it's known |
| --- | --- | --- | --- |
| Area flags, system flags, virtual keypad screen | 0x1570, 0x16AE, 0x0C0A | the same | equal to Connect's replies, 12 of 12; the first two are in the panel's own table (config 0x1FE0) |
| Clock | 0x3808 | 0x380A | equal to Connect's, 12 of 12; the panel's own table |
| Control timers | 0x394D | 0x394F | the panel's own table; at the keypad, below |
| PC control, panel and digi outputs | 0x394E, 0x394F, 0x3950 | 0x3950, 0x3951, 0x3952 | the panel's own table |
| Output tests running | 0x38F7 | 0x38F9 | both sides are 2 higher, close by: the counter at 0x38F4 (0xBDB65, runs up to 0x14) is at 0x38F6, seen at 0, 3, 9, 15 and 20, and the three text characters at 0x38FB are at 0x38FD (`32 20 20`). At the keypad, below |
| Speaker's live volume | 0x3907 | 0x3909 | reads 5, the advisory volume (config 0x1078); the byte before it reads `c6`, which only 0x3906 is ever set to (`86` with bit 6, 0xEF203 and 0xEF4D0); and the pulse width (0x3929, live 0x392B) is `14`, the volume table's entry for 5; at the keypad, below |
| Connect's reply buffer | 0x395E | 0x3960 | holds the last reply |

Then seen to change, from the engineer menu, with 0x3907 and 0x38F7 (the old addresses) not moving:

- *Volume*: saving Advisory Volume (Global Options, System Options) as 4 took 0x3909 from `05` to `03`
  with config 0x1078; saving 6 again put both back.
- *Tests*: on the digi outputs page of Test Outputs (Engineer Utils, System Tests), key 0, which starts
  the test with every digi output off, set 0x38F9 to `01` and took 0x3952 from `04` (output 3, as the
  page showed) to `00`. Leaving the page put both back. Bit 1 (panel outputs) wasn't tried: panel output
  1 is the bell. Test Outputs opens on the bell, where Yes rings it.
- *Timers*: timer 3 (nothing uses it) was given a schedule, on at 18:12 and off at 18:14. 0x394F went to
  `04` and back to `00` on those minutes, with the engine's copy and its rising and falling edges
  (firmware 0x3832-0x3834) at 0x3834, 0x3835 and 0x3836. The schedule was then cleared. Meanwhile
  0x394D was seen counting up to `0b`.

Not tried: switching a timer or running a test through the service at these addresses.

Until 2026-12-22 the service used the firmware's addresses for the timers, tests and volume here, so:

- It showed timers 1, 2 and 4 on. Live 0x394D is the firmware's 0x394B, a counter that drives a
  processor pin (0xB964E) and rests at `0b`.
- An output test could never be seen running, so it would have been stopped as not started.
- Each speaker test's stop wrote the advisory volume, 5, to live 0x3907. That's the firmware's 0x3905,
  the walk test's chime mode (0 to 2, shown on its screen after a `*`): it read 0 before the first
  one, on 2026-12-15. Every walk test starts by setting it to 1 (0xC3F42, the only place that starts
  one), and nothing reads it outside a walk test (0xD26F0, 0xEE058), so the 5 does nothing.

## Firmware

Texecom ships the panel firmware inside its Premier Elite Flasher (`sof-0009-3.0.19.0.exe`,
"Premier Elite Flasher 3.0.19.0 (V6.06 Elite firmware)", in `Premier-Elite-6_06_03-Firmware.exe.zip`
on texe.com, 2026-02). It's an Inno Setup installer (`innoextract` unpacks it) holding one file per
model and language set, e.g. `p64_V6_06_03_LS1_BL_V0_1.mot`: Motorola S-records (S2, 24-bit
addresses), **not encrypted**, covering 0x010000–0x0FFFFF with the bootloader. The fixed vector
table at 0xFFFDC and a reset vector of 0x010000 make it a Renesas **M16C/60-series** CPU. Looked
at read-only on 2026-12-07 (V6.06.03 LS1, one patch on from this panel's V6.06.02 LS1); no firmware
is kept in this repo.

**Wintex defaults.** Texecom's Wintex (8.2.1.15, from texe.com's public download/media API;
`innoextract` unpacks the Inno Setup installer) ships 929 `.def` panel-default files under
`app/Defaults/`. Each is a **0x24-byte header then a 0x8000 image of the panel's config/NVM** — the
same address space as this table, so **panel address = file offset − 0x24** (verified: the raw UDL
snapshots the service stores carry the image at offset 0 with no header, and both put "Evening Arm"
at 0x1800, "Call Engineer…" at 0x1100). It is config space only, not the firmware ROM: the com-port
module-name text table at firmware 0x5398 is all-FF here. The Elite 64 files are `PE64_V4/V5/V6_ENG.def`
(V6 matches this panel's V6.06.x); the V5→V6 default delta is only cosmetic — blank ARC client IDs
at 0x0D58 and the second SIA-code block at 0x5D8D. Its defaults confirm several verified rows (user
names 0x4000 `Engineer`/`Master`, part-arm text 0x1800, Radio-Pad ARC numbers 0x19D0) and, because
the alignment is exact, the service can diff a live NVM read against the default image to flag every
non-default setting — a quick way to pin an unknown field by seeing which default bytes a known
keypad change moves. No `.def` is kept in this repo.

**Other models.** This table is the Elite 64's. The other Premier Elites move whole tables (the 24
and 48 have 48-slot zone tables, the 88 and 168 rebuild the user tables for 200 users from
0x4000), so their addresses aren't this table's: they come from Wintex's per-model address setup
(Wintex.exe 0x537F5C) and are listed in `internal/memmap/derived.go`; the Elite 640, which moves
every block, in `derived640.go`. Each was then checked against its own firmware (below).

**Other models' firmware (2026-12-17).** The Flasher holds V6.06.03 for every model
(`p12`/`p24`/`p48`/`p64`/`p88`/`p168`/`p640_V6_06_03_LS1_BL_V0_1.mot`), all loaded in Ghidra as the
Elite 64's is. The 12 to 168 are the Elite 64's code built per model: the same functions, shifted
by a constant near the EEPROM routines (12 −0x196, 24 −0x2B4, 48 −0x36, 88 +0xD8, 168 +0xB4), and
the same five accessors (the 24's: 0xB75E8 fill, 0xB763A and 0xB768E reads, 0xB778E read, 0xB7872
write). The 640 is a different build: application 0x40000–0xDC000, two 128 KB EEPROMs as one
256 KB space, the address a 32-bit stack argument (accessors 0x7F3B2 fill, 0x7F418, 0x7F482,
0x7F638, 0x7F68A write).

Method: list every EEPROM call's constant address in each image (`EepromMapM16C`, 2,376–2,423
calls) and align the call sequence with the Elite 64's; each matched pair gives a 64 address's
address on that model. For the 12 to 168 the alignment pairs every call (380 distinct addresses,
none ambiguous); for the 640, pairing its 11 factory-default routines with the 64's (0xA41BA and
copies) gave 99 field placements. Compared with the derived maps:

- **Every Wintex placement agrees** (224 on the 24/48, 222 on the 88/168, 99 on the 640), the 640's
  three corrections to Wintex's records included (0x5A28 → 0xAF81, 0x5AE1 → 0xB03B, 0x1077 →
  0x8317, 0xC47 → 0x8318: the 64's FUN_0D3B4E and the 640's FUN_0A45D0 are the same code).
- **Where Wintex disagreed with itself**, the firmware settles it: suite text (0x5E8), the ARC client
  IDs (0xD58), the system-config bytes 0x1070–0x107F, 0xC47 and custom output 1's text (0x1F80)
  stay at the 64's addresses on the 12 to 168, although Wintex's relocation table moves those
  ranges; on the 640 they're where `derived640.go` has them. They're now writable (`derived`).
- **A bug, fixed**: the 88 and 168 keep custom outputs 3 and 4 (the 64's 0x0B40–0x0B8F, records and
  attributes) at 0x37B0–0x37FF. The output bank table (0xA030C on both, attributes at +0x18) says
  so, and the default images agree (0x0B40 is 0xFF there; 0x37B0 holds the 64's 0x0B40 defaults).
- **Placed for the first time**: the PC output texts (0x120 on the 12/24/48, 0x3F0 on the 88/168,
  0x9DC2 on the 640; Wintex reads 0x120 on pytexalarm's real Elite 24) and the report codes. The
  zone types' tables and the first 103 events stay at the 64's addresses on the 12 to 168; the
  last 14 events move with their tables: Contact ID 0x6149 and SIA 0x617B on the 12/24/48, 0x5D1D
  and 0x5D4F on the 88/168. The 640's are 0xAB35 (Contact ID; bypass 0xABB5), 0xABCD (SIA; bypass
  0xACC9) and 0xE30E/0xE340. Each model's code tables hold the 64's codes, so the index options
  carry over; every index matches the model's Wintex V6 defaults.
- **Logs** (the log routine, the 64's 0xF02C2; the length is set in `main`): the 12 has a 250-entry
  system log (0x2000), the 24 and 48 the 64's 500. The 88 and 168 move them: system log 0x8000
  (1,000 and 2,000 entries), mandatory 0x5F40 (500), alarm 0x3500 (32). The 168 keeps each
  entry's second area byte (areas 9–16, the high byte of the log routine's area argument; a LOG
  message's ninth byte) in tables of its own, a byte a slot: 0x3600 (alarm), 0x6EE0 (mandatory),
  0xBE80 (system). The service reads them with the log (`memmap.Log.HighAreas`). Pointers are the
  64's on all of them.
- **The Elite 640's logs** (its log routine 0xC9ABE; the factory reset clears them at 0x66A0B)
  are in the second EEPROM with **16-byte records**: event, group, a two-byte parameter (its zone
  and user numbers pass 255), the 64's packed time, then a 64-bit area mask. System log 0x20000,
  5,000 entries (`main` sets the last slot, 0x1387; 10,000 with a log memory fitted, as on the 64),
  pointer 0xEFFE; alarm log 0x33880, 32 entries, a one-byte pointer at 0xEFDC; mandatory log
  0x33A80, 500 entries, pointer 0xE98E. Areas 54–64 are past what a JSON number carries exactly,
  so the API's `areas` for those is approximate in a browser (the dashboard doesn't show log
  areas).
- **Connect's log commands on other models.** Get Log Pointer (15) and Get Log Events (16) read
  the system log on every model, as on the 64 (its handler at 0xF94AE; the 640's at 0xD5D7D). Each
  entry is read by one routine (the 64's FUN_0E411E, 8 bytes; the 168's FUN_0E431C, which adds the
  area byte from 0xBE80: 9 bytes; the 640's FUN_0B7ED6, 16 bytes), so an answer is count × that
  size. The service reads the system log over Connect at each model's size
  (`memmap.Log.EntrySize`), and the fake panel answers the same way.
- **Live memory moves on every model**, so the 64's RAM addresses were wrong on the 24 and 48,
  which used them (a timer write would have landed in the wrong RAM). Found by matching the code
  around each 64 address in the other images. These are V6.06.03's; the timers and tests are used on
  that exact firmware only, and never written, as no panel has confirmed them ("Live memory by
  firmware", above):

  | Model | Screen | Lights | Timer control | Tests running, volume |
  | --- | --- | --- | --- | --- |
  | Elite 64 | 0x0C0A | 0x0C2B | 0x394D | 0x38F7, 0x3907 |
  | Elite 12 | 0x0B64 | 0x0B85 | 0x308F | 0x3039, 0x3049 |
  | Elite 24 | 0x0B7C | 0x0B9D | 0x3338 | 0x32DF, 0x32EF |
  | Elite 48 | 0x0BEA | 0x0C0B | 0x3645 | 0x35EF, 0x35FF |
  | Elite 88 | 0x0CDE | 0x0CFF | 0x3DA8 | 0x3D47, 0x3D57 |
  | Elite 168 | 0x0EA6 | 0x0EC7 | 0x47E2 | 0x4784, 0x4794 |

  Timer and test bytes match at five or more places each; the screen and lights at one each, the
  lights 0x21 past the screen on every model as on the 64. Not found, so dropped on derived models:
  the wired-device block, the Ricochet tables and the wired keypads' screens. The 640's live
  memory isn't placed, apart from where typed codes show.
- **Typed codes** show in each keypad session's 8 code-entry bytes (`LiveProtected`; the code-entry
  routine, the 64's 0xCB13E, reads them at +0x2B). The sessions are an array (the 64's at 0x0C74,
  0x82 bytes each) followed by the wired keypads' block, which `main` points the session pointer
  at (the 64's 0x0EFE → 0x0E7C, whose screen copy is the wired keypad's 0x0EAF). The service hid
  only the first session's slots, also on the Elite 64; now it hides every session's and the
  wired block's:

  | Model | Sessions (base, count) | Wired block | Code-entry bytes |
  | --- | --- | --- | --- |
  | Elite 64 | 0x0C74, 4 | 0x0E7C | 0x0C9F, 0x0D21, 0x0DA3, 0x0E25, 0x0EA7 (+8 each) |
  | Elite 12 | 0x0BCE, 2 | 0x0CD2 | base + n × 0x82 + 0x2B |
  | Elite 24 | 0x0BE6, 4 | 0x0DEE | base + n × 0x82 + 0x2B |
  | Elite 48 | 0x0C54, 4 | 0x0E5C | base + n × 0x82 + 0x2B |
  | Elite 88 | 0x0D48, 8 | 0x1158 | base + n × 0x82 + 0x2B |
  | Elite 168 | 0x0F52, 8 | 0x1362 | base + n × 0x82 + 0x2B |
  | Elite 640 | 0x2454, 8 (0xA0 each) | 0x2954 | base + n × 0xA0 + 0x49 |

  Bases match the 64's 0x0C74 at 11–25 places in each image; counts are each firmware's session
  loops, confirmed by the wired block sitting straight after them (`main` stores its address).
  The 640's come from its session-address routine (0x8A942: 0x2454 + n × 0xA0) and its copy of
  the code-entry routine (0x9969A, offsets +0x49).
- **Still open**: the 640's outputs (each output's record grows unevenly), door access on the 640
  (8 bytes a user), the 640's keypad zones and its other live memory.

**The Elite 12** is the Elite 24's firmware with smaller capacities: its EEPROM calls give the same
addresses but for four capacity constants (first wireless zone 5, not 9; expander offsets), so it
takes the 24's layout. Capacities from Wintex's case for it (panel type 0x12) and Texecom's
specification: 12 zones (4 wired, 8 wireless), 2 areas, 2 suites, 8 users, 2 keypads, 1 expander,
8 wireless devices. Connect names it "Elite 12" (the firmware's model string).

What it gave so far:

- **Log event text**, 18-byte entries from CPU address 0x0876ED (0x776ED into the image, which starts at 0x010000): the
  zone types, then from entry 24 one per event code (entry *n* is code *n* − 23) to code 138, then
  QUICKPART1–3, REMOTPART1–3 and TIME PART1–3 for codes 204–212. `#` marks where the keypad fills in
  a number, `~` an area. Matches the keypad's View Event Log for every code checked (100, 113, 114,
  115, 128, 207). `connect.LogEvents` takes codes 123–138 and 210–212 from it.
- **Group words**, 17-byte entries from 0x088305: what the keypad puts after the event's text for
  the entry's group (`connect.LogGroupWords`): 5 Disarmed, 6 Armed, 9 Alarm, 10 Restore, 21 Changed
  and so on. Past 14 they differ from the group names published with the Connect protocol.
- **Text**: each language is a block 0x7216 bytes long from 0x8218E (it starts `__HDR_STRT_ENG__`;
  French follows). The code takes the block's base from small per-module getters (`0x8218E +
  language × 0x7216`, the language byte at RAM 0x3801) and adds a fixed offset. Keypad prompts sit in
  17-byte entries from 0x82E88 ("Add TAG to User?" is entry 75).

**Disassembly (2026-12-07).** Ghidra 12.2 has an M16C/60 processor module and decompiles the image;
GNU binutils' `m32c-elf-objdump -m m16c` decodes too little of it to be useful. Load the image as a
raw binary at 0x10000 with language `M16C/60:LE:16:default`. Ghidra then finds only the reset path,
so seed it: the fixed vectors, every `LDINTB` table (the bootloader's at 0x12000, the application's
at 0xFFD00) and every NC30 `ENTER` prologue (`7C F2`). That gives about 2,300 functions. Set SB to 0x400
(both start-ups load it). The decompiler doesn't model NC30's register arguments (R1, R2), so read
calls in the listing. What it showed:

- **Layout**: bootloader 0x10000–0x11233, the application 0x80000–0xFE2AF (start-up at 0xFFC52,
  `main` at 0xBCECA). The 0x80000 block is data (language text, tables).
- **Config memory is an external serial EEPROM** on port 6 (0x3EC/0x3EE). The routines that read and
  write it take the UDL address in R1: 0xB7B26 writes (it splits at 32-byte pages), 0xB789C fills
  (address, length, value), and 0xB7A42, 0xB78EE and 0xB7942 read. About 2,400 calls pass a constant
  address, which gives a map of every table the firmware uses, most of them still unmapped here
  (0x441A 6 × 200, 0x48CA 5 × 175, 0x4C35 5 × 250, 0x5117, 0x5170, 0x54D0 and 0x5710 0x240 each,
  0x5E61 13 × 25, 0x7000 3 × n).
- **Factory defaults**: eleven near-identical routines (0xA41BA and on) fill every table with its
  blank value. Their (address, length, value) calls give each table's size.
- **The user record** (0xBBC50 sets pointers to it, 0xBBA54 writes a whole one): name 0x4000 + 8n,
  code 0x4190 + 3n, areas 0x42EE + 2n, config 0x43B6 + n, time lock 0x43E8 + n, 0x18B0 + 2n, tag
  0x4226 + 4n, options 0x4352 + 2n. It matches the map above. 0xCAF4C deletes users flagged in a RAM
  bitmap: it writes the blank code (`FF EE DD`) and an all-FF tag, then logs event 84 ("Access Code
  Changed/Deleted") with group 19 (Deleted). Radio keyfobs (0x5320 + 4n) aren't in the record: only
  the radio code touches them.
- **Tables for a bigger panel**: many tables are sized for more items than the Elite 64 has, which
  is why unmapped bytes hold values: area timers have 16 areas (exit time 0x0C48 + 2n, and so on; this
  panel uses A–D, the rest are factory defaults), zone tables 80 zones (0x00E0 and 0x0130 are zones 65–80
  of the area and wiring tables, 0x6890–0x6A8F their names), expanders 16 (names to 0x0F4F, then
  per-expander bytes at 0x0F56, 0x0F83, 0x0F93…).
- **Per-event table** at 0x0B90 + event code (codes 204–212 at 0x5F92 + code): the log routine reads
  it for every event and the reporting module writes it. Mostly `05`. Not decoded.
- **Modes and recipes**: rule records at 0x4C35 (5 × 250), 0x03F4 (5 × 100), 0x48CA (5 × 175),
  0x441A (6 × 200), headers at 0x5E61 (13 × 25), and 0x5117, 0x5167 and 0x5170. The code at
  0xE5C86–0xE62CE reads them; 0xE600C picks one of 10 modes (RAM 0x2F35) and logs event 126 "Mode"
  with its number. Rules are typed by their first byte (0–9, 0x91, 0xE0/0xE1/0xEE, FF for none).
  All blank on this panel, so the feature isn't in use. How it's set up isn't known.
- **Blank and not placed**: 0x5400 (4 × 50, FF): nothing in the firmware reads it by a fixed
  address.
- **The keypad menus (2026-12-11)**, which give the remaining settings without touching the panel.
  Each menu is a state function that shows its title (`JSR 0xC240C; ADD.W #title,R0`) and item n's
  name (`JSR 0xC23DA; ADD.W #first,R0`, entries 17 bytes apart in the language block), then on Yes
  jumps through a `JMPI.W` table of 16-bit offsets from the `JMPI` itself; each case stores the
  item's editor in the state (`MOV.W #lo,0x2[A0]; MOV.W #bank,0x4[A0]`, bytes `75 C8 02 lo hi 75
  C8 04 bank 00`). The main engineer menu is 0xC1F96 (items from text 0x4599: Zone Setup 0xCEB9E,
  Area Programming 0xC4C76, Global Options 0xC4B00, Keypad Setup 0xD1540, Expander Setup 0xD0E1E,
  System Outputs 0xC493A, UDL/Digi Options 0xC59EE, Setup Users 0xCA140, Engineer Utils 0xC5680,
  Part Arm Zones 0xC34DA). The editors read and write config through 0xB78EE (byte), 0xB790A
  (write byte), 0xBBFAA and 0xBBFDE (2 bytes), 0xB7942/0xB7920 and the others above, with the UDL
  address in R1, so an editor's addresses are the constants it adds to R1. `~/ghidra_scripts`
  has the helpers (`RangeM16C.java` lists an address range; `menus.py` decodes a menu's items and
  editors from the image). Part Arm Zones edits the zone attributes at 0x140 (the Part n omit bits),
  so "Alter Part Arms" needs nothing new.
- **The speaker and keypad sounds (2026-12-11).** The dashboard's keypad plays
  them by running this logic itself (`app/utils/sounds.ts` there). Dan says the hall keypad plays
  the same sounds as the panel speaker, roughly in step.
  - *Clock and timers.* The CPU's SFRs are laid out like an M16C/64-65's: timers at 0x0320 (TABSR) to
    0x033D, count-source selects at 0x01D0. f1 is 24 MHz: the app's baud table at 0x81008 gives
    19200 for BRG 77 on f1, and the dialler's FSK tone comes out at 1070 Hz. TA2 (reload 23999,
    vector 23, 0xBC5C4) is a 1 ms tick. TA0 counts f/64 (TACS0 = 0x0B) to 37500 (vector 21,
    0xBC030): a 100 ms tick that paces the main loop's timed work (flag RAM 0x38D0 bit 0).
  - *The engine.* Inside the 1 ms interrupt, on every fourth run of it (RAM 0x392A counts them;
    `& 3 == 3` at 0xBC742), so every 4 ms, 0xBC7CD–0xBC98A plays the sound mask in RAM 0x392D on
    TA3, which runs as 8-bit PWM. The low byte is n (RAM 0x10E2) and sets the pitch:
    24 MHz / (255 × (n + 1)). The high byte is the pulse width out of 255, from RAM 0x3929: the
    volume. n = 0 means silence, and a mask of 0 stops TA3. RAM 0x392E is a 4 ms step counter and
    0x392B bit 0 means "one-shot started". The lowest set bit wins:

    Steps are 4 ms each (corrected 2026-12-12: the first reading took them as 1 ms, and the app's
    sounds played four times too fast):

    | Bit | Sound | Program |
    | --- | --- | --- |
    | 0 | Fire | n + 3 every 4 steps, from 0x5A back to 0x5A after 0xFF: a falling sweep, 1034 → 368 Hz, every 896 ms |
    | 1 | Alarm | n + 3 every 2 steps, 0x18 to 0x48: 3765 → 1289 Hz every 136 ms |
    | 2 | Fault | n swaps between 0x60 and 0xC0 (970 / 488 Hz) every 516 ms |
    | 3 | Accept | one-shot: 0x3C, then 0x2D at 80 ms and 0x22 at 160 ms (1543, 2046, 2689 Hz: a rising chirp), silent at 240, ends at 600 |
    | 4 | Error | one-shot: 0xFF (368 Hz) to 240 ms, ends at 600 |
    | 5 | Chime | one-shot: 0x48 (1289 Hz), then 0x5E (991 Hz) at 300 ms, ends at 1000 |
    | 6 | Entry | 0x94 (632 Hz) for 500 ms in every 1004; when RAM 0x3875 bit 0 is set, only 12 ms (a click) |
    | 7 | Exit | 0x94 (632 Hz) steady; 0x4B (1238 Hz) when 0x3875 bit 0 is set |

    The ends of accept and error clear their bits in 0x392D and in the request byte 0x392C. The
    end of chime clears only 0x392D.
  - *Volume.* The width comes from the table at 0xA0250: 1, 2, 3, 6, 10, 20, 30, 130 for levels 1–8.
    The panel speaker uses the level in RAM 0x3907 (the advisory volume; level 5 until that's read) and level 8 in alarms; chimes use the level in
    config 0x1079.
  - *Requests.* Each pass, the main loop sets the request byte 0x392C from the area flags (Connect
    11; flag n is the RAM word 0x1570 + 2n, a bit per area, in the order of `areaOutputTypes`):
    - bit 0 when flag 69 Fire Sounder is set (0xF4BD7), or on an Internal Alarm with flag 7 24Hr Gas
      and RAM 0x21C0;
    - bit 1 on flag 44 Internal Alarm;
    - bit 6 on flag 17 Entry;
    - bit 7 on flag 19 Exit, or flag 85;
    - bit 2 when an exiting area isn't flag 16 Ready (0xBF8B4).
  - *Per device.* 0xE6946 turns the requests into one device's mask, every 100 ms (0xBDE97 stores
    the panel speaker's in 0x392D). Device 0–3 is a keypad, 4–31 an expander and 0x20 the panel
    speaker.
    - Every bit is limited to the device's areas.
    - Sounder options gate bits 0–2 (Fire, Alarm, Fault) and bits 6, 7 and 5 (Entry 0x10, Exit 0x20,
      Chime 0x40). The options come from config 0x1010 + n for a keypad, 0x0F7C + n for an
      expander and 0x0C47 for the panel speaker.
    - Exit and fault are dropped for an area whose exit tone was silenced (RAM 0x10DC). Pressing
      Chime during exit toggles that (0xC0A1C).
    - Bit 3 (accept) and bit 4 (error) also come per keypad, from the toggles at 0x10D8 and 0x10DA
      (set by 0xF3322 and 0xF3330, at the keypad in use). The setting procedure's result
      (0xE0A42) sets the accept toggle (or error, if the set failed) for the keypad that started
      it: the chirp when a set or unset completes.
    - Bit 0x3875 is set for entry when RAM 0x163A is set: part set entry with 10 s or more left.
      It's set for exit when 0x1638 is set: 6 s or less of the exit timer left (RAM 0x1540 + 2 ×
      area, seconds, 0xBF2DE).
  - *Chime.* Chime on and off is flag 39 Chime Enabled (RAM 0x15BE), which the Chime key toggles
    (0xC0A22). The service reads chime from it (`GET /v1/chime`). Turning it on plays one chime burst; turning it off
    plays the accept tone. When a zone opens in an area with chime on (0xEF71C), flag 38 Chime Mimic
    takes the zone's areas. If no fire, alarm, fault, accept or error is asked for, a count (RAM
    0x3837) is set from the zone's chime setting: 2, 4 or 6 for Chime 1, 2 or 3. Every 900 ms on the
    100 ms tick (0xBDF01, RAM 0x3836) the count drops by one, and chime plays while it's odd. The
    chime one-shot lasts 1 s, longer than the 900 ms odd count, so each burst is one ding-dong
    (300 ms ding, then the dong until the count turns even). Chime 1, 2 or 3 is 1, 2 or 3
    ding-dongs, 1.8 s apart.
  - *Not the speaker.* TA4 and the D/A converter (interrupt 0xB76D6) are the dialler. They make
    DTMF from a 4 × 4 table of 8-bit waveforms at 0x8210E, mixed at 6944 samples a second, and
    FSK tones.

- **System flags (2026-12-13).** Connect's command 10 returns RAM 0x16AE–0x16B5: 64 panel-wide
  flags, a bit each (flag n in byte n/8, bit n%8). They're the system output types, in the
  manual's order (`connect.SystemFlags`): every change of one goes through 0xFB5F0 with the
  flag's number, which queues a Connect message of type 6 (the flag, then 1 or 0) for ports whose
  event messages include bit 6. Checked against the code that sets them: the mains check (0xF333E)
  logs AC Fail (47) and sets flag 1, Mains Power Off; the battery check (0xF4C49) logs Low Battery
  (48) and sets 10, Battery Fault; 13 System Open while no area is armed (area flag 21 clear,
  0xF4A03); 19 UDL Call Active while RAM 0x38B1 is set; 44 Coms Fault while any com port reports
  one (each logs Communication Port, 88); the custom output stages (RAM 0x3953–0x3955) set 22–37
  in order. 8 Service Required is the "service due" the keypad shows. The test panel's quiet reading,
  `00 20 08 00 00 00 80 00`, is 13 System Open, 19 UDL Call Active (the service's session) and 55
  Com 1 Power On.

What's set on this panel but not in the app (2026-12-07; every config byte that isn't blank, isn't in
a resource and isn't a secret, sorted by what the firmware does with it):

- Comms and reporting: ARC numbers and text (0x1520–0x17E8, 0x52C0), the per-event and reporting-code
  tables (0x0B90, 0x1B80–0x1F6C, 0x5950–0x599D, 0x5D1D, 0x5FFA, 0x605E), com ports and ComIP/WiFi/4G
  (0x0A60–0x0B3F, 0x5A4F–0x5AE0, 0x5C65–0x5CE6, 0x7090–0x7530). The panel isn't monitored, so they're
  probably factory values. (Since 2026-12-11 the ARCs and most of the comms settings are in the app,
  and the reporting tables' layout is known: Communications, above.)
- Outputs: the repeating 8-output blocks (0x11F0–0x12DA), digi channels 9–16 (0x1450), custom outputs
  (0x1980–0x19CF). (All in the app since 2026-12-11: expander, pin and custom outputs; above.)
- Devices: devices on the network (0x0998), expander settings
  (0x0F56–0x100F, 0x1A80).
- Suites: 0x1850 (`0800` per suite). (Suite areas turned out to be at 0x0D38.)
- Everything else that isn't blank is a default for an item this panel doesn't have (above), a log,
  or the diagnostic ring at 0x7800.
