---
name: map-a-setting
description: Add a panel setting to the memory map (internal/memmap), or move one from inferred to verified, with the evidence, tests and docs it needs. Use when mapping a new field, fixing an address or label, verifying a setting at the keypad, or placing a field on another panel model.
---

# Map or verify a setting

The memory map is the service's model of the panel's settings. The dashboard builds its forms
from it (`/v1/schema`), so a field added here appears in the app with no app change. Getting a
field wrong writes the wrong byte on someone's live alarm, so every field needs evidence.

## 1. Find it

Use the cheapest source that settles it, and note which you used:

| Source | Gives | Where |
|---|---|---|
| Installation manual INS176 | Names, menu numbers, options, defaults | Dan's copy (ask), or `~/.cache/texecom-re/manuals/ins176.txt` on his Mac |
| Wintex `.def` defaults | Address, width and default for every model and version (`panel address = .def offset − 0x24`) | `~/.cache/texecom-re/wintex/app/Defaults/` |
| Panel firmware in Ghidra | The keypad menu code that edits it: exact address, mask and option order | `firmware-re` skill (Dan's Mac) |
| Wintex.exe in Ghidra | How Wintex lays out and labels it, per model | `firmware-re` skill |
| The live panel | Proof: change it at the keypad, diff memory | `texecom-live-panel` skill (Dan's Mac, Dan signs the engineer in) |

Addresses from pialarm's Wintex captures are for an Elite 24 V4, and are often wrong for the
Elite 64 V6. Treat them as leads only.

## 2. Add the field

In the right `internal/memmap/elite64*.go` file, in the resource and section where a person would
look for it (see "Grouping" below):

- `Key` (snake_case, stable: the API and saved journals use it), `Label` (the keypad's or manual's
  name, in plain words), `Help` (one or two short sentences: what it does, in everyday words; say
  how it interacts with other settings), `Ref` (the manual's name and number, such as
  `"System config 37"`, wherever the manual numbers it), `Section`.
- `Kind`, `Base`, `Stride`, `Size`, `Mask`; `Options` in the firmware's value order; `Min`/`Max`/
  `Unit` in the units the keypad shows (`Offset` if it's stored differently, e.g. volume 0-7 shown 1-8).
- `When` if it only applies for some value of another field of the same item.
- `Risk` if a change could cut remote access, lock someone out, raise a tamper or fault, start
  dialling, or be hard to undo. Say what would happen, in one sentence.
- `Status: Inferred` until it's proven on a panel. `ReadOnly: true` for verified fields that
  shouldn't be set from the app (learned IDs, derived values).
- Secrets (codes, tag and fob IDs, passwords, PINs) are `Kind: Secret` with `IsSet`, and their
  range must be covered by `Protected` or a secret field (`TestSecretRangesCoverEveryCode`).

## 3. Verify it on the panel (Dan's lab only)

With the `texecom-live-panel` skill: snapshot config memory, change the setting at the keypad (Dan
signs the engineer in; you drive the virtual keypad only with the screen checked before each key),
snapshot again, diff. Every changed byte should be one you predicted. Ignore the bytes every
programming session changes: the mandatory log and its pointer at 0x1FC8, the Ricochet records
near 0x5520, new log entries. Then set it back, and check memory matches the first snapshot. Then
set `Status: Verified`.

A field read at the keypad but not changed is `inferred`, not verified.

## 4. Tests

- Add the field's expected decode to the matching `*MatchesTheKeypad` test in
  `internal/memmap/memmap_test.go`, with the bytes you read and what the keypad showed.
- The collision tests must pass: no two fields overlap unless they share a byte by mask, every
  field fits in config memory, no writable field touches a secret.
- If the fake panel needs the bytes to look real, add them to `internal/fakepanel/regions.go`
  (never anything secret).
- `go test -race ./...`

## 5. Other models

`internal/memmap/derived.go` and `derived640.go` place Elite 64 fields on the 24/48/88/168/640
from Wintex's per-model tables (Wintex.exe 0x537F5C and 0x529AC0). A new field whose table moves
between models needs its placement there, or it's dropped on those models. Verified fields become
`derived` there: writable, but never checked on that model.

## 6. Docs

- `docs/memory-map.md`: the address, layout, status and **the evidence** (what you changed, which
  bytes moved, the firmware routine), dated.
- The lab repo's `docs/alarm-roadmap/coverage.md` and the task file, if one covers it.
- If the field changes what the app can do, the dashboard README's feature list.

## Grouping

Put a field where someone would look for it, not where its bytes are. Fields that only mean
something together belong in one section (an area's bell delay and duration, the system config
option that says whether area or global bell times apply). If a setting only applies when
another resource's setting has some value, say so in `Help`, naming that setting and its `Ref`.
