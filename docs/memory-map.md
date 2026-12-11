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
| **verified, read-only** | Read at the keypad and matched, in a layout that neighbouring changed fields prove, but deliberately not changed (no-touch settings such as the bell type or engineer access), or changed but held back from the app (users' permissions, outputs). The app can't write them (`ReadOnly`). |
| **decoded** | Address and layout certain, and the values decode consistently with the manual (INS176) and this panel's settings, without a change to prove it. Shown read-only in the dashboard. |
| **firmware** | Read from the code that edits it in the panel firmware (its keypad menu), and consistent with this panel's bytes, but not changed at the keypad to prove it. Shown read-only in the dashboard. |
| **located** | We know which menu the bytes belong to, but not each field. Not in the dashboard. |
| **unknown** | Holds data; meaning not known. |

**Secret** bytes never leave the service: secret fields decode to "is one set", and the map's
own protected ranges are zeroed in raw reads.

Where the Elite 24's layout helped: pytexalarm's Wintex captures show which addresses each
Wintex screen reads. The global region (0x0C00–0x2000) and the user tables sit at the same
addresses on the Elite 64; the per-zone tables and zone text don't.

## Zones (64)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x000 | 1 × 64 | Zone type | verified |
| 0x050 | 1 × 64 | Chime (off, chime 1–3) in bits 0–1; bit 2 Remote test; bits 3–7 a Custom Alarm zone's attributes (" I B M C W": internal, bell/strobe, monitor 24 hr, enable comms, warning required) | verified (remote test 2026-12-06); custom attributes firmware (2026-12-11) |
| 0x0A0 | 1 × 64 | Areas (bitmask A–D) | verified |
| 0x0F0 | 1 × 64 | Wiring (low nibble), bit 7 = Ricochet; on wireless zones the low nibble is the device mode | verified (Hybrid mode decoded) |
| 0x140 | 2 × 64 | Attributes 1 and 2 | verified |
| 0x6090 | 32 × 64 | Zone text (two 16-character lines) | verified |
| 0x1E0 | 1 × 80 | Zone group (0 none, 1–4) | verified (2026-12-06) |
| 0x230 | 16 × 8 | PC output text (4 used on the 64) | verified (2026-12-06) |
| 0x2B0–0x5E7 | | All FF: perhaps seismic settings | located |
| 0x5BAC | 1 × 64 | Seismic attributes of a Custom Alarm zone, bits 4–7 (" S R T D": seismic zone, reference, twin, "Deb."); copied with a zone only when its type is 19 | firmware (2026-12-11; all 00 here) |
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
| 0x0D38 | 2 × 4 | Arm suite areas: an area mask per suite (all 00, as the keypad shows). Once taken for an area Confirm PA timer, which doesn't exist: it's System timers 34 | firmware (2026-12-11) |
| 0x0E28, 0x0E38 | 1 × 16 each | Time Arm Areas: the control timers (bit n − 1 = timer n) that arm (0x0E28) and disarm (0x0E38) each area. 00 for A–D, FF beyond | firmware (2026-12-11) |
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

**Checked at the keypad, 2026-12-05** (alarm roadmap 11). The engineer menu was driven from the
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
arming mode, and 0x1830 (taken for arm suite areas) is the part arm bell delay. So the map has no
arm suites resource until they're found. The keypad lists the area timers Exit, Entry 1, Entry 2,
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
| 0x18B0 | 2 × 50 | Door control: the doors the user's code opens, bit (network − 1) × 8 + (device − 1) for the keypad or expander the code is entered at (the door code at 0xFA7EA checks it). All 00. Part of the user record (restored and copied with it) | firmware (2026-12-11) |
| 0x5E49 | 3 × 8 | A second code table, all unprogrammed (`FF EE DD`): probably the banned-code list. Read from 0x5E4A each entry shows as `EE DD FF`, so the entries start a byte earlier than first thought; the protected range now starts at 0x5E49 | located, **secret** |
| 0x5AE4 | 1 × 50 | The user type last chosen at the keypad: `FF` for users 0 and 1, `02` Manager, `03` Standard, `00` never chosen (user 4, set up as Standard). Saving a type writes it along with that type's options and config | verified, read-only (2026-12-05; `type_chosen`) |

**Setup Users, checked at the keypad, 2026-12-05** (alarm roadmap 11), on user 5 (no code, no
name). Setup Users opens on the first free user ("User005:"); Yes shows "Enter User Code", and
Yes with nothing typed moves on without setting a code. Areas: a digit toggles an area straight
away, Yes saves (0x42F8 `0100` → `0300`). Then the type, then Options 1: No opens the flags, a
digit toggles one, Yes saves (0x435C `87` → `8f`, Eng. Reset). Options 2 and Config only appear
once the options no longer match a preset (the type then reads Custom): Options 2 Door Strike
(0x435D `81` → `91`), Config System Tests (0x43BB `23` → `2b`, written only on leaving the screen).
Setting the type back to Standard wrote that preset (`87 81 23`), as the dashboard's type rule
expects, and also wrote 0x5AE9 `00` → `03` (the table above), which the keypad can't put back to
"never chosen". So the final snapshot differs from the first by that one byte only. The fields
stay read-only: what a code can do changes only after alarm roadmap 18's decision.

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

**Keypad Setup, checked at the keypad, 2026-12-05** (alarm roadmap 11). Keypad Setup opens on
keypad 1 ("RKP*1,1") and Yes steps through Areas, Mapping, Options, Volume and Sounds, then wraps.
On keypad 1: Mapping "Z1- 000, Z2- 000" set to 063 and 064 wrote 0x0FC0 `3f` and 0x0FC1 `40`, but
only once Z2 was confirmed (Yes on Z1 moves the cursor to Z2 without saving). Digits there don't
shift like a timer's: a number past 64 shows `080`, and one more 0 gives `000`. Sounds: No opens
the flags (line 1 names the one under the cursor), keys 4 and 7 turned Service and Chime off, and
Yes wrote 0x1010 `ff` → `b7`. A snapshot diff showed only those three fields; both were set back,
and the snapshot after logging off matched the one before.

## Expanders (3)

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x0E50 | 16 × 16 | Location text | verified (2026-12-06) |
| 0x0F50 | 2 × 16 | Areas | verified (2026-12-06) |
| 0x0F70 | 1 × 16 | Auxiliary input (0 = Not used, the manual's default) | verified, read-only (2026-12-06) |
| 0x0F80 | 1 × 16 | Sounder options: 7 tones, all on | verified (2026-12-06) |
| 0x0F90 | 1 × 16 | Speaker volume (stored − 1: 3 reads as 4, the manual's default) | verified (2026-12-06) |
| 0x0990 | 22 | Device types and versions on the network (`C2 S3 Y2…`) | unknown |
| 0x1A80 | 240 | More expander settings | located |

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
| 0x06E8 | 1 × 64 | Device type, by zone − 9 (`FF` empty). High nibble = type, in the order of the keypad's Ricochet diagnostics names: 0 Mstrs, 1 PIR, 2 Cntct, 3 Shock, 4 Sfty, 5 Sndrs, 6 PA, 7 Input, 8 Bldg, 9 EPIR, 10 Beam, 11–12 `?????`, 13 I/O, 14–15 Devel. Low nibble not known (1 on the contact, 2 on the PIRs). The live record's first byte is a copy | decoded (firmware; `21` contact, `12` PIRs here) |
| 0x54D0 | 9 × 64 | What the receiver last reported about each device, by **zone − 1** (so zone 9 is 0x5518; zones 1–8 unused). Byte 0 = how many bytes follow (4 here), then the bytes. Written only by the receiver's report (0x0DE2BD), which raises byte 0 if a longer report comes; nothing in the panel reads them back, so their meaning is the receiver's. They change on their own (`Volatile`). This panel: byte 1 is 0x14–0x18 and steady per device (room temperature in °C?), byte 2 is 0xA1–0xA4 (battery?), bytes 3–4 vary. Served raw by `/v1/diagnostics/wireless` | located; bytes not decoded |
| 0x5710 | 9 × 64 | A second per-zone table of the same shape, cleared with the first; blank here and nothing else in the firmware uses it | unknown |
| 0x54C8 | 1 × 8 | A byte per wireless expander, sent to it when it starts (`17` for this one). Probably the "Configure Radio" setting | located |
| 0x0F0 | 1 × 64 | Zone wiring: bit 7 = Ricochet, low nibble = device mode. The firmware's mode names, in order: Always Awake, Hybrid, Auto, then output options for Ricochet output modules (Exp O/P 1-2, 3-4, 5-6, 7-8, 1-3, 4-6, Device Specific, Exp O/P 1…8) | mode names from the firmware; 0–2 checked |

### Live memory (RAM)

The panel's UDL `R` live reads of these two tables come back **2 bytes higher** than the firmware's
RAM addresses (the firmware's 0x2222 is UDL live 0x2224), while 0x04CC (below) reads at its own
address. Checked 2026-12-09 by matching both tables' contents to the four devices.

| RAM address (UDL live) | Size | What | Status |
| --- | --- | --- | --- |
| 0x2222 (0x2224) | 7 × 64 | A live record per device, by zone − 9; byte 0 `FF` = no device | decoded (firmware, checked) |
| 0x261A (0x261C) | 11 × 128 | A pool of last-message records; a device's record says which slot is its own | decoded (firmware, checked) |
| 0x04CC, 0x04D0, 0x04D4 | 4 each | Far pointers to the diagnostics screen's default texts in flash: `->???->???->XP`, ` ??>> ??>> ??@XP` and the status letters `     AAAS  PD TT` | checked |

Live record (0x2222 + 7 × (zone − 9)), as the keypad's Ricochet diagnostics (0x0E1C18) show it:

| Byte | What |
| --- | --- |
| 0 | Device type (as 0x06E8). `FF` = no device |
| 1–2 | Little-endian word. Low nibble: the mode the device last reported; next nibble: the mode the panel expects (the panel resends the device's settings when they differ); the higher bits are the panel's bookkeeping for that. `22 02` contact, `33 03` PIRs |
| 3–4 | Status flags, shown as `Status: ` and 16 letters, bit 15 first: uppercase when set. Byte 3 bits 0–2 = `AAA` (alarm inputs); byte 4 bit 7 = `S`, bit 4 = `P` (probably low battery: the keyfob screen shows the same bit as "Low Bat"), bit 3 = `D`, bits 0–1 = `TT` (tampers, probably). `S` and `D` aren't known. All clear here |
| 5 | Time since the device's last message, in 15-second steps: shown as "Msg ### mins ago" ((value + 3) / 4 minutes); 0xF0–0xFE ">1hr since msg"; `FF` "No msg recvd yet". It counted up 2 between reads 30 s apart |
| 6 | Its slot in the message pool, `FF` none |

Message record (0x261A + 11 × slot):

| Byte | What |
| --- | --- |
| 0–1 | Little-endian word: bits 0–8 = device (zone − 9); bit 9 = route and signal below are valid; bit 10 = bytes 7–10 are valid |
| 2–3 | The repeaters the message came through (Ricochet devices relay for each other): each nonzero byte is a device on the same expander, shown as its zone. `00 00` = straight to the receiver |
| 4–6 | Signal of each hop (byte 6 = the last hop, into the receiver), signed. The keypad shows each as a percentage: (value + 62) × 100 / 90, kept within 0–100 (the constants are at 0x0A0754). This panel: contact 14 (84%), PIRs −7 (61%), 68 and 74 (100%) |
| 7–10 | A 32-bit value from another report (0x0E, 0x0D, 0x0B, 0x07 here); the diagnostics screen doesn't show it | 

The keypad screen (engineer menu, Ricochet Diag) steps through zones 9–72 and shows, per device:
its type, then pages for the route (`->zone->zone->XP`), the signal of each hop, the status
letters, and the time since its last message. A second mode does the same for keyfobs by user:
last button (Logon, Disarm, Partarm, Fullarm, Panic, Aux1–3) and battery (bit 4).

## Outputs

4-byte records: output type, output group (0 not used, 1 system, 2 area, 3 zone…), areas,
attributes (U I L 1 2 3 C R), except the digi channels, which keep attributes in tables of their own. Type numbers follow the manual's lists; the digi channels read as
a textbook alarm-receiving-centre set (Fire, PA, Alarm, Armed, Fault present, Confirmed, Abort).

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x11B0 | 4 × 2 | Panel outputs (Bell SAB, Entry/Exit Mode): type, group, areas | verified, read-only (read 2026-12-06) |
| 0x1470 | 1 × 2 | Panel outputs' attributes | verified, read-only (by the pattern; not changed) |
| 0x11D0 | 4 × 8 | Digi outputs: type, group, areas | verified, read-only (2026-12-06) |
| 0x1478 | 1 × 8 | Digi outputs' attributes (output 3 Inverted) | verified, read-only (2026-12-06) |
| 0x13F0 | 4 × 4 | Keypad outputs: type, group, areas | verified, read-only (2026-12-06) |
| 0x1500 | 1 × 4 | Keypad outputs' attributes | verified, read-only (2026-12-06) |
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

**The rest, checked at the keypad, 2026-12-06** (alarm roadmap 11), the panel disarmed and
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
  options, clock adjustment, modem level) are now **verified, read-only**.
- **Not done**: Area Arm Suites (Area Programming 2) shows "Suite01 ArmArea" and areas, but its
  editing (">*...<", where a digit didn't toggle an area) wasn't worked out; Menu left it unsaved.
  Suites stay unmapped (roadmap 17). Ricochet Hybrid device mode, wireless device IDs (only shown in
  the learn and delete menu), the SMS numbers, the area Confirm PA timer (no keypad screen) and the
  user type (derived) stay as they were. (2026-12-11: suite areas came from the firmware, at
  0x0D38, which also showed the area Confirm PA timer doesn't exist.)

**System Config and System Options, checked at the keypad, 2026-12-05** (alarm roadmap 11).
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

**Digi channels, checked at the keypad, 2026-12-05** (alarm roadmap 11). System Outputs →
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

**The remaining settings, checked at the keypad, 2026-12-06 evening** (alarm roadmap 17). The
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
  given (alarm roadmap 18).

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
| 0x1A71 | 1 | Monitor Hardware (Global Options 4, editor 0xC49DC): bits 0–6 = " P A O B A L B", ATS path faults, power failure, power outputs/charger, bell tamper, aux tamper/fault, panel lid tamper, battery faults; `7f`, all monitored. On the no-touch list, so not changed | firmware (2026-12-11) |
| 0x1698 | 4 | All FF | unknown |
| | | Language and country code | not found yet |

**System timers, checked at the keypad, 2026-12-05** (alarm roadmap 11). Global Options → System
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

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x0D58 | 6 × 4 | Area account numbers | decoded (blank; the keypad shows all four blank too, which doesn't prove the address) |
| 0x1A30 | 16 × 2 | SMS numbers (both set) | decoded |
| 0x1668 | 24 | UDL password and UDL options | **secret** |
| 0x1520–0x16A0, 0x17A0, 0x19D0–0x1A2F | | ARC settings, phone numbers, comms text | located |
| 0x0A60, 0x0A90, 0x5A28–0x5ADF, 0x5C65–0x5CEF, 0x52C0 | | Com ports, ComIP ports (`10001`), second ARC, comms text | located |
| 0x5CF4 | 32 | Unique ID (Texecom Connect pairing) and radio keys | **secret** |
| 0x7090–0x7537 | | ComIP / ComWiFi / 4G and DualCom: an IP address and port, APNs, account | located |
| 0x72C4 | 16 | Module PINs | **secret** |
| 0x1B80–0x1F6C, 0x5D81, 0x5FFA | | Reporting code tables (Contact ID and SIA codes per event) | decoded as tables, not shown |

**Which UDL/Digi Options screen edits what** (the menu's editors in the firmware, 2026-12-11; each
field still to decode): Program Digi (0xC7F9E) 0x0D58 (area accounts), 0x5C65+, 0x5C95+, 0x5CA2+;
Digi Options (0xC8FC4) 0x1580; Connect App (0xD4658) 0x1580, 0x1582+, 0x1598+, 0x5CA2+, 0x5CB0+,
0x5CE4+; Setup Modules (0xC993C) 0x1591; Com Port Setup (0xC64E0) 0x0A60, 0x0A70, 0x5A4E, 0x5A4F,
0x5A5F; DualCom Inside (0xC5D88) 0x159E; UDL Options (0xC78A4) 0x1620+, 0x1668–0x167A (secret).
The menu's items, from text entry 0x4830: Reset Digi?, Start Test Call, MSN/Pre-Dial No., Program
Digi, Connect App, Digi Options, UDL Options, Area Accounts, Setup Modules, Com Port Setup, DualCom
Inside, Monitor Mode.

## Logs and housekeeping

| Address | Size | What | Status |
| --- | --- | --- | --- |
| 0x1FFE / 0x2000 | 8 × 500 | System log and its pointer (next slot) | verified |
| 0x1FC8 / 0x2FA0 | 8 × 500 | Mandatory log (EN 50131 events: arming, tampers, mains, code and setting changes) and its pointer | decoded |
| 0x3F40 | 8 × 20 | Alarm log: zone, panel and expander tampers and alarms (the log routine writes entries of group 1, 3 and 11 here). Its pointer is the **byte at 0x1FDC**, the next slot to write (found in the firmware; on the panel 0x0F, and slot 14 holds the newest entry) | decoded |
| 0x1FC6–0x1FDF | | Panel serial number (BCD) and bytes Wintex reads first | located |
| 0x5FD9 | 16 | Same bytes as pytexalarm's Elite 24: firmware data | unknown |
| 0x7800–0x7FEF | 2,032 | A byte ring of variable-length records: the firmware's routine at 0xB2482 appends from a RAM buffer, write pointer at 0x7FF0 (word), the other word at 0x7FF2 probably the read pointer; the defaults clear it to FF. One writer, called from the main loop, adds an `O` marker about every 18 hours, and this panel's ring is full of them (`FF FF 21 FD 54 4F` repeated): an internal diagnostic trace, nothing a user sets | firmware |
| 0x169E, 0x169F | 1 each | Firmware upgrade markers: Connect command 0xE1 writes `55` to 0x169E, and 0xE2 mode 5 turns it to `AA` (this panel has `AA`); 0xE0 writes `55` to 0x169F and reboots (see `connect-protocol.md`) | firmware |
| 0x1A67–0x1A6C | 2 × 3 | Connect event-message flags for serial ports 0–2, written by Connect command 37 | firmware |
| 0x7FFE | 1 | `AA` marker | unknown |

## Live state (not config memory)

| What | Source | Status |
| --- | --- | --- |
| Area state, zone state, alarms, tampers, faults, power, panel model and firmware | Connect | shown in the dashboard and HA |
| Virtual keypad screen (what Connect's Get LCD Display returns; UDL `K` and Connect keypresses drive it) | UDL `R` 0x0C0A, a copy at 0x0CA7 after 8 code-entry slots at 0x0C9F (`-` = empty) | checked on the Elite 64, 2026-12-04 |
| Wired keypad screen (the lab's one keypad) | UDL `R` 0x0EAF | checked on the Elite 64, 2026-12-04: showed "Alarm Engineer / Working On Site." while the virtual keypad was in the engineer menu |
| Clock | Connect Get/Set Date Time (23, 24: day, month, year − 2000, hour, minute, second), used by `/v1/clock`. Wintex writes it over UDL at 0x3069 on the Elite 24 | both work on the lab's Elite 64 (2026-12-05): 23's layout matches, and 24 set the clock from 32 s slow to on time; the panel logs "Date Changed" and "Time Changed" |
| Code-entry slots, 0x0C9F–0x0CA6 | UDL `R`: digits being typed may show there, so raw reads zero them (`LiveProtected`) | located 2026-12-04 |
| Wireless signal, battery and last message | RAM 0x2222 and 0x261A (above; UDL live 2 bytes higher) | decoded from the firmware 2026-12-09, not read by the service yet |
| Network device status (keypads and expanders: online, tamper, supply), activation counts | Somewhere in UDL `R`; Wintex's Elite 24 diagnostics read 0x1626, 0x167E–0x16C6, 0x1796, 0x18CB–0x18D0 (devices) and 0x1426–0x14E4, 0x1D78 (RF). `cmd/memwatch` is for finding them (alarm roadmap 05-07) | not found yet |
| PC control and timer control bits, keypad LEDs | UDL `R`/`W` at the Elite 24 addresses (0x3207) | not checked on the Elite 64 (the Elite 24's keypad screen at 0x1196 is empty here) |

## Firmware

Texecom ships the panel firmware inside its Premier Elite Flasher (`sof-0009-3.0.19.0.exe`,
"Premier Elite Flasher 3.0.19.0 (V6.06 Elite firmware)", in `Premier-Elite-6_06_03-Firmware.exe.zip`
on texe.com, 2026-02). It's an Inno Setup installer (`innoextract` unpacks it) holding one file per
model and language set, e.g. `p64_V6_06_03_LS1_BL_V0_1.mot`: Motorola S-records (S2, 24-bit
addresses), **not encrypted**, covering 0x010000–0x0FFFFF with the bootloader. The fixed vector
table at 0xFFFDC and a reset vector of 0x010000 make it a Renesas **M16C/60-series** CPU. Looked
at read-only on 2026-12-07 (V6.06.03 LS1, one patch on from this panel's V6.06.02 LS1); no firmware
is kept in this repo.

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

What's set on this panel but not in the app (2026-12-07; every config byte that isn't blank, isn't in
a resource and isn't a secret, sorted by what the firmware does with it):

- Comms and reporting: ARC numbers and text (0x1520–0x17E8, 0x52C0), the per-event and reporting-code
  tables (0x0B90, 0x1B80–0x1F6C, 0x5950–0x599D, 0x5D1D, 0x5FFA, 0x605E), com ports and ComIP/WiFi/4G
  (0x0A60–0x0B3F, 0x5A4F–0x5AE0, 0x5C65–0x5CE6, 0x7090–0x7530). The panel isn't monitored, so they're
  probably factory values.
- Outputs: the repeating 8-output blocks (0x11F0–0x12DA), digi channels 9–16 (0x1450), custom outputs
  (0x1980–0x19CF). (All in the app since 2026-12-11: expander, pin and custom outputs; above.)
- Devices: devices on the network (0x0998), expander settings
  (0x0F56–0x100F, 0x1A80).
- Suites: 0x1850 (`0800` per suite). (Suite areas turned out to be at 0x0D38.)
- Everything else that isn't blank is a default for an item this panel doesn't have (above), a log,
  or the diagnostic ring at 0x7800.
