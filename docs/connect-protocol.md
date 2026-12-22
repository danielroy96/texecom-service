# Texecom Connect protocol (Premier Elite, from the firmware)

How the Premier Elite's firmware handles Connect frames. It was read from the panel firmware V6.06.03 LS1 in Ghidra. The test panel runs V6.06.02, and the protocol code is the same as far as we know. The command handler is the routine at 0x0F8D60.

**How sure:** the frame format and the commands the service already uses are proven on the panel. So are 15, 16 and 20, which the service uses since 2026-12-08, and bypass and reinstate (4 and 5), tried from the app by 2026-12-11. Everything else comes from reading the firmware and **hasn't been tried on the panel**. RAM addresses are given so the findings can be checked again in Ghidra. Config addresses are UDL addresses (see `memory-map.md`).

## Frames

```
't'  type  length  seq  command  payload...  crc
```

- **type:** `C` command (to the panel), `R` response, `M` message (unsolicited, from the panel).
  - The panel acts only on `C`. Frames of type `R` and `M` sent to it are ignored, and anything else is rejected.
- **length:** the whole frame from `t` to the CRC. So a command with no payload has length 6.
- **crc:** CRC-8 (polynomial 0x85, initial 0xFF) over everything before it.
- **seq:** copied into the reply, and used for nothing else. The handler (0x0F8D60) reads it into its frame copy and only pushes it back for the reply (0x0FA1C8). It never compares it with the last one, so a command sent twice with the same seq runs twice. That's why the service sends a keypress only once: when its reply is lost, a resend would press the key again (`link.sendOnce`).
- **Reply:** an `R` frame whose payload is the command number, then the data.
  - "ACK" below means the reply is the command number then `06`.
  - Any failure replies with the command number then `15` (NAK). Failures include a wrong length, a value out of range, an unknown command, not being logged in, or the panel refusing.
- **Exact lengths:** most commands want one exact frame length and NAK anything else.
- **Speed:** the panel runs a command 200–300 ms after its last byte, not at once: every byte received sets a timer to 3 (RAM 0x306C, firmware 0xBCC4D), the timer interrupt counts it down (0xBC03B), and a frame starting `t` waits for 0 (0xFA6E6). UDL frames are run as soon as they're complete (0xFA6CA). So any command takes about 300 ms (measured 2026-12-22: 225–350).
- **Logging in:** until a port has logged in, only command 1 is accepted.

Each serial port has its own state (a 0x237-byte block per port from RAM 0x305A): its receive buffer, login state and session timer.

### Login, session and lockout

- **Login (command 1):** the payload is the UDL password (config 0x1668), compared byte for byte. The frame length must be 10–22, so the password is 4–16 characters.
- **Success:** the port is logged in, and its session timer (RAM 0x3270 + port × 0x237) is set to 60. Arm, disarm, reset, zone changes and the comms-module commands set it back to 60. The units weren't confirmed.
- **Failure:** after **4 wrong passwords** the panel sets a lockout flag (RAM 0x389F) and a countdown of 240 (RAM 0x389A). While the flag is set, every frame is rejected, so the service must never retry a login with a password it isn't sure of.

### Encrypted mode

Each port has an encryption flag (RAM 0x326F + port × 0x237). When it's set, frames are decrypted before they're parsed, with keys held in the panel. It's used by Texecom's own comms modules, not by a plain serial link like ours, so it wasn't decoded further.

## Commands

The service-name column gives the constant in `internal/connect`, where there is one. "Len" is the frame length.

| Cmd | What | Len | Payload | Reply data | In service |
| --- | --- | --- | --- | --- | --- |
| 1 | Login | 10–22 | UDL password | ACK | `CmdLogin` |
| 2 | Zone state | 8 | first zone (≥1), count (1–168); last zone ≤ 80 | one byte a zone (state bits; bit 5 = bypassed, from RAM 0x1122 + 2 × (zone−1)) | `CmdGetZoneState` |
| 3 | Zone details | 7 | zone (1–80) | zone type (config 0x000 + zone−1), area mask (1 byte), 32 bytes of zone text (config 0x6090) | `CmdGetZoneDetails` |
| 4 | **Bypass (omit) a zone** | 7 | zone (1–80) | ACK (even when it didn't omit) | `CmdBypassZone`: omit |
| 5 | **Reinstate a zone** | 7 | zone (1–80) | ACK (always) | `CmdUnbypassZone`: reinstate |
| 6 | Arm areas | 8 | mode (0 full, 1–3 part sets), area mask | ACK | `CmdArmAreas` |
| 7 | Protocol version? | 6 | none | always `01 02` | not yet |
| 8 | Disarm areas | 7 | area mask | ACK | `CmdDisarmAreas` |
| 9 | Reset areas | 7 | area mask | ACK for any non-empty mask; resets the areas, **engineer reset included** (below) | `CmdResetAreas` |
| 10 | System flags | 6 | none | 8 bytes (RAM 0x16AE–0x16B5): 64 flags, flag n in byte n/8, bit n%8, named as the system output types (`connect.SystemFlags`) | `CmdGetSystemFlags`: `/v1/alerts` |
| 11 | Area flags | 8 | first flag, count; first + count ≤ 73 | one byte a flag: a bit per area | `CmdGetAreaFlags` |
| 12 | Key press | 7 | key code (1–23) | ACK | `CmdKeyPress` |
| 13 | LCD display | 6 | none | 32 bytes of the keypad screen (RAM 0x0C0A) | `CmdGetLCDDisplay` |
| 14 | Set LCD display | 38 | **exactly 32 bytes of text** (32 zero bytes clear it) | ACK; the panel message, RAM 0x101A (below) | `CmdSetLCDDisplay` |
| 15 | Log pointer | 6 | none | 2 bytes, the event log's next slot (RAM 0x1064) | `CmdGetLogPointer`: system log |
| 16 | **Log entries** | 9 | log slot (2 bytes, little-endian, ≤ the last slot), count (≤ 10) | 8 bytes an entry, raw, from slot onwards (event log at config 0x2000). Other models (their firmware, 2026-12-17): the Elite 168 sends 9 (the record, then its second area byte from 0xBE80), the Elite 640 its 16-byte records as stored (0x20000) | `CmdGetLogEvents`: system log, at the model's entry size (`memmap.Log.EntrySize`) |
| 17 | **Log entry as text** | 8 | log slot (2 bytes) | the entry as the panel's text (length set by the panel) | not yet |
| 18 | PC control outputs | 6 | none | 2 bytes: PC control outputs (RAM 0x394E, bit n−1 = PC output n), X-10 outputs (0x3958) | `CmdGetPCOutputs` |
| 19 | Set PC control outputs | 10 | value, mask, value 2, mask 2 | ACK | `CmdSetPCOutputs`: one PC output, X-10 half zero only |
| 20 | Output group | 7 | group (0–16) | 1 byte, the group's outputs | `CmdGetOutputs`: outputs at session start |
| 21 | Set output group | 9 | group, value, mask | ACK | **never send** |
| 22 | Panel identification | 6 | none | 32 bytes: model text, firmware version | `CmdGetPanelIdentification` |
| 23 | Date and time | 6 | none | day, month, year − 2000, hour, minute, second | `CmdGetDateTime` |
| 24 | Set date and time | 12 | the same 6 bytes (day ≤ 31, month ≤ 12, hour ≤ 24, minute ≤ 60; seconds aren't checked) | ACK | `CmdSetDateTime` |
| 25 | System power | 6 | none | 5 bytes: a status byte, then four voltages/currents ÷ 4 (RAM 0x10F8, 0x10FC, 0x1106, 0x1100) | `CmdGetSystemPower` |
| 26 | Set user | 30 | user, user record | ACK; logs "user changed" | **never send** |
| 27 | Get user | 7 | user | user record (holds the code) | `CmdGetUser` (name only) |
| 28 | Delete user | 7 | user | ACK; writes a blank record, logs "user deleted" | **never send** |
| 29 | Arm areas as a user | 7 | user | ACK | not yet |
| 30 | Disarm areas as a user | 7 | user | ACK | not yet |
| 31 | Set zone text | 8 + 32 × n | first zone, n (≤ 4), then n × 32 bytes; last zone ≤ 80 | ACK (writes config 0x6090) | not yet |
| 32 | Zone text | 8 | first zone, n (≤ 4) | n × 32 bytes | not yet |
| 33 | Set area text | 8 + 16 × n | first area, n, then n × 16 bytes; last area ≤ 4 | ACK (writes config 0x16A0) | not yet |
| 34 | Area text | 8 | first area, n; last area ≤ 4 | n × 16 bytes | not yet |
| 35 | Area details | 7 | area (1–4) | area, 16 bytes of area text, then exit, entry 1, entry 2 and second entry delays (2 bytes each, config 0x0C48 / 0x0C68 / 0x0C88 / 0x0CA8) | `CmdGetAreaDetails` |
| 36 | Zone changes | 6 | none | 10 bytes, a bit per zone that changed (RAM 0x21B4); **reading clears them** | `CmdGetZoneChanges` |
| 37 | Set event messages | 8 | 2 bytes of flags (top bit of the second dropped) | ACK; **stored in config memory** for that port (0x1A67/68 port 0, 0x1A69/6A port 1, 0x1A6B/6C port 2) | `CmdSetEventMessages` |
| 38 | Comms module status | 7 | status bits | ACK; writes line fault and restore events to the log | **never send** |
| 39 | Comms module handshake | varies | | | **never send** |
| 0xE0 | **Restarts the panel into its firmware loader** (writes `55` to config 0x169F, then a software reset): the alarm stops until a flasher tells the loader to run it | any | | none | **never send** |
| 0xE1 | Upgrade marker (writes `55` to config 0x169E) | 6 | | ACK | **never send** |
| 0xE2 | Comms module mode | 7 | mode (0–5); mode 5 turns the 0x169E marker to `AA` | ACK | **never send** |
| 0xE7 | Recognised, does nothing | | | | |

Any other number is NAKed.

### Notes on the commands

- **Remote arm and disarm limits:**
  - Arm (6) and arm as a user (29) only act on areas in area option 03, Remote arm (config 0x0DDE).
  - Disarm (8) and disarm as a user (30) only act on areas in area option 04, Remote disarm (config 0x0DE0).
  - If none of the requested areas are allowed, the panel NAKs.
  - Arm also ACKs without doing anything when the areas have nothing to arm.
  - Arm doesn't check zones itself: its handler (0xF92F4) passes the areas to 0xEF1A6 (part arms
    0xC253C), which queues the arm with 0xE1328 as a request like a keypad's (a 0x82-byte session
    record, user 0x32), so the panel's own arming runs it. The zone attributes should then apply
    as at a keypad, Force omit included (INS176: an open Force omit zone is omitted at the end of
    the exit time instead of failing the arm), and the service doesn't count open Force omit zones
    as stopping an arm. Inferred from the firmware (2026-12-20): not yet tried on the panel.
- **29 and 30 (as a user):** they use the user's areas (config 0x42EE + 2 × user), limited as above, and first make two checks on the user (probably that they exist and may arm or disarm). Once those pass, they ACK even if nothing changed, unlike 6 and 8.
- **4 and 5 (bypass):**
  - Bypass needs the zone's *Omittable* attribute (bit 0 of config 0x140 + 2 × zone) and a zone area the port may use (RAM 0x104C).
  - It sets bit 5 of the zone state and logs the omit: a log entry whose code is the zone's type and whose group is 7 (8 for reinstating), with the zone as the parameter.
  - The handler doesn't check that the areas are unset. The service's `/v1/zones/{n}/omit` checks that (and the user's code) before sending command 4.
  - It ACKs whether or not it omitted the zone, so read the zone state back.
- **9 (reset), from the handler (0xF9278) and the reset routine (0xF1306):**
  - It reads one byte of area mask, NAKs it if it's zero, and otherwise calls the reset routine with source 7 and ACKs. The ACK doesn't say whether anything was reset.
  - The routine leaves out armed areas (area flag 21), unless the panel is in one of its engineer states (RAM 0x3830 = 0x1F, 0x20, 0x22 or 0x27). It then clears the areas' alarm flags (0–20), logs the reset, and clears Reset Required (area flag 36, RAM 0x15B8).
  - Reset Required is set only by the engineer reset area options (alarms, confirmed, tamper, faults, No ATS and AC fail engineer reset). A code at a keypad resets only the user's areas without it (0xC0FD5).
  - So **Connect's reset doesn't honour engineer or anti-code reset**: it resets an area waiting for one, as a remote reset. So the service never sends it to an area flagged Reset Required (`panel.EngineerResetDue`, read fresh before a disarm): `POST /v1/areas/{n}/reset` refuses with `engineer_reset`, and a disarm from Home Assistant or the app sends the reset first only for an area in alarm without it. An engineer reset is for an engineer code or the anti-code at a keypad.
  - Disarm (8) disarms only areas with the *Remote disarm* area option (0x0DE0) and doesn't check for a reset.
- **14 (set LCD text):**
  - It takes exactly 32 bytes and copies them to the panel message, RAM 0x101A (handler 0xF9484). Wintex's message (the UDL handler at 0xF7D07) and an SMS (0xD5CA2) write the same buffer, and the panel stores its address in config 0x1FFC at start-up, beside the virtual keypad's (0x0C08 at 0x1FF6).
  - Each keypad's idle screen (0xCB69E) shows its 32 characters in place of the banner, time and date while its first byte isn't zero and the keypad's areas are unset or fully set. Part set shows the part arm banner instead.
  - There's no timeout. Entering a code at a keypad clears it (0xC08C6 zeroes its first byte), as does another message whose first byte is zero.
- **16 (log entries):** returns the same 8-byte records the service already decodes from UDL, so the event log could be read over Connect without a UDL login.
- **20 and 21 (output groups):**
  - Groups 0–9 are RAM bytes (V6.06.03's addresses; V6.06.02 has those from 0x394F on 2 higher, `memory-map.md`, "Live memory by firmware") 0x394F, 0x3950, 0x168C, 0x168D, 0x3951–0x3955 and 0x3958, and 10–16 are another table.
  - Ten groups, in the same order as the output locations of the panel's OUTPUT messages (panel outputs, digi outputs, digi channels 1–8 and 9–16, Redcare, custom outputs 1–4, X-10). The group number is the message's location number: checked on the panel on 2026-12-09, when a fresh read of all ten matched the last OUTPUT messages (digi outputs `00100100`, custom output 2 `11001100`, the rest as reported).
  - Groups 0 and 1 are copied to the processor's output port pins, which drive the panel's own outputs (the bell output is panel output 1).
  - 21 sets the bits in the mask to the value, so **one frame can sound the bell**. Read with 20 only.
- **18 and 19 (PC control outputs):**
  - 0x394E holds PC control outputs 1–8, a bit each. An output whose type is PC control n (the output editor stores n − 1, firmware 0xD0B32; at most 8, table 0xA028C) follows bit n − 1. The keypad's PC output menu (0xD04B8, named by PC output text at config 0x230, four of them) toggles the same bits, and so do SMS commands ('1'–'8', 0xD9F69).
  - 19 (handler 0xF9585) sets 0x394E's bits in mask to value, then writes (0x3958 XOR value 2) AND mask 2 to 0x3959, which toggles X-10 outputs. The link sends 19 only as `connect.PCOutputsBody` builds it, one PC output's bit with value 2 and mask 2 zero (`connect.Guarded`), so it can't reach anything but the PC control bits.
  - Read on the panel 2026-12-22: live 0x3950 (V6.06.02's place for it) is `00`, as 18 answers, and no output is set to a PC control type.
- **36 (zone changes):** clears the flags it returns, so only one reader should use it.
- **37 (event messages):** written to config memory, so the setting survives a restart and is per port.
- **Login lockout:** see above. A wrong password four times locks the port out.

## Unsolicited messages (`M`)

The service already handles these (`MsgZone` … `MsgLog`, turned on with command 37). From the firmware's log routine (0x0F02C2): a log message carries type 5, length 8, then the same 8-byte log entry that command 16 returns.

Type 6 (`MsgSystem`) is a system flag changing: 0xFB5F0 sends the flag's number then 1 (on) or 0 (off), on each port whose event messages have bit 6 set (the send routine, 0xFA3F4, checks bit n of the port's flags for type n, 0–7). The service doesn't ask for it yet, so `/v1/alerts` reads command 10 instead.

## Commands never to send

- **0xE0** restarts the panel into its firmware loader straight away, with no length check. It
  isn't a plain restart (read in Ghidra 2026-12-15). The handler (0xF9FC9) writes `55` to config
  0x169F, then sets PM0 bit 3, a software reset. The reset vector runs the loader (0x10426), which
  reads 0x169F: on `55` it stays in loader mode (0xA88 = 1), serving 't'/'C' flash frames on the
  com ports, and starts the alarm program only when one of them is loader command 0xF4. Otherwise it
  starts it after a timeout. The alarm program turns the marker back to `AA` at startup (0xBD6AA),
  so `55` means "an upgrade is under way". Loader command 0xF2 sets it too, so a flash that fails
  stays in the loader. The marker is in config memory, so a power cycle doesn't clear it: after
  0xE0 the panel needs Texecom's flasher on site. The firmware has no other software reset: the
  only other PM0 bit 3 write is the loader's own command 0xF0 (0x10B9A).
- **0xE1 and 0xE2** are for firmware upgrades and comms modules.
- **38 and 39** are comms-module commands. 39 can rewrite the UDL password.
- **21** drives outputs directly. (19 is sent only for PC control outputs, with its X-10 half zero: see above.)
- **26 and 28** change or delete users and their codes.

`internal/link` refuses to send these numbers (`connect.Forbidden`), so no bug or crafted request can reach the panel with one.
