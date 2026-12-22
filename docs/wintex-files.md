# Wintex's account files

How Wintex (8.2.1.15) keeps a panel's configuration on disk, so this service can read and write the
same files. Everything here was read from `Wintex.exe` in Ghidra (2026-12-15) and checked against
the factory-default `.def` files Wintex ships. No Wintex file is kept in this repo.

## An account

Wintex keeps each account in its Customers folder (`CustomerFilePath`; by default
`C:\Program Files\Texecom\Wintex\Customers`) as files sharing one name:

| File | What it holds | Read by |
| --- | --- | --- |
| `<name>.cif` | The account card: reference, customer, address, panel type and version, UDL password, file password | Open account (0x712198 → 0x559780); written by 0x559098 |
| `<name>.tdf` | The panel's configuration: a header, the config memory image, then Wintex's own text records | 0x55AC3C; written by 0x55BA70 |
| `<name>.tnf`, `.tlf`, `.thf`, `.txf` | Notes, the received log, history, text | their own pages, not by opening the account |
| `PE<model>_INF_<name>.dat`, `PE_SW_HIST_<name>.swh` | The Panel Information page and software history | the account details form (0x621480) |

Opening an account takes the `.cif` file name, drops `cif` and adds `tdf`, `txf`, `tnf`, `tlf` and `thf`
(0x61DF00). Backup Account Data copies `<name>.cif` and `<name>.*` to a folder (0x6177CC); Restore
copies them back. So an account moves between Wintex installs as those files, and the two that
matter for the panel's settings are the `.cif` and the `.tdf`.

## Text encryption

Wintex hides text with a 16-bit key, kept in the clear at the start of the `.cif`: each character is
stored as `(c + key) mod 256` (0x524F00) and read back as `(c − key) mod 256` (0x524FA0). Strings
are Delphi short strings (a length byte, then the characters, padded to the field's size); the
length byte isn't changed. With key 0 the text is plain, as in the `.def` files.

## The `.cif`: one 560-byte record

A Delphi `file of` record, 0x230 bytes. Text fields are short strings of the size given (so they
take one byte more), encrypted with the key, except the account reference.

| Offset | Size | Field (account details form) |
| --- | --- | --- |
| 0x000 | u16 | Key |
| 0x002 | string[25] | Account reference (`EditAcc`), not encrypted |
| 0x01C | string[50] | Name |
| 0x04F | string[50] | Address 1 |
| 0x082 | string[50] | Address 2 |
| 0x0B5 | string[50] | Address 3 |
| 0x0E8 | string[50] | Address 4 |
| 0x11B | string[8] | Postcode |
| 0x124 | string[15] | Telephone |
| 0x134 | string[15] | Fax |
| 0x150 | byte | Panel type: Wintex's model code (`FUN_00537F5C`: 0x12 Elite 12, 0x0D Elite 24, 0x0E Elite 48, 0x0F Elite 88, 0x10 Elite 168, 0x11 Elite 640, 0x13 Elite 64) |
| 0x152 | string[8] | Software version; the part before the separator is its version level |
| 0x15D | string[16] | UDL password (the form's "UDL password" box, 0x620391): what Wintex logs in to the panel with |
| 0x16E, 0x17E, 0x193, 0x1A5, 0x1B1, 0x1CB, 0x1D2 | string[15], [7], [16], [11], [25], [5], [5] | Panel details (serial number, panel phone number, modem, Radio-Pad, network host and port): order not yet tied to the form |
| 0x1A4 | byte | A flag (0 or 1) |
| 0x1D8 | string[16] | File password: the Wintex installation's own, not the panel's. On opening, Wintex compares it with its own (0x559780) and refuses the file if they differ, unless the key is 0. Taken for the UDL password until 2026-12-22 |
| 0x1F0 | byte | A flag |
| 0x1F2 | string[32] | Encryption text (the Encryption tab) |
| 0x213 | string[16] | (not yet tied to the form) |

## The `.tdf` (and `.def`)

```
0x00  u16   key (the .cif's)
0x02  u16   0
0x04  u32   image size (0x8000 on the Elite 24/48/64)
0x08  u32   file size: 0x24 + image + 0x4C × records
0x0C  u16   number of text records
0x0E  17    file password (the .cif's, 0x1D8): a short string[16], encrypted with the key
0x20  u32   check: 10000 − (sum mod 10000)
0x24        the config image, panel address = file offset − 0x24
...         the text records, 0x4C bytes each: u32 type, u32 index, short string[64] + padding
```

The check (0x55ABE4) adds the key, the image size, the file size, the record count, the check
itself and the 16 bytes at 0x0E; the header is good when the total is a multiple of 10,000. The
loader also needs the file size to match the file. Files that fail fall back to older headerless
layouts, recognised by size alone (0x25E0, 0x45E0, 0x6074, 0x967C bytes).

The text records are Wintex's own labels, kept per list: types 1, 2, 4, 5, 6 and 8 (0 is read too),
with up to 32, 16, 16, 16, 192 and 100 entries. They don't go to the panel.

A `.def` is the same header and image with no records and key 0: `PE64_V6_ENG.def` is image 0x8000,
file 0x8024, Wintex's built-in file password (0x559F04; `TestReadsADefHeader` has it), check 3580 (total 70,000).

## Checked

All 879 `.def` files in Wintex 8.2.1.15's Defaults folder read and write back byte for byte with
`internal/wintex` (2026-12-15; `WINTEX_DEF=<file> go test ./internal/wintex` checks one). Their
images are 16, 32, 64, 128 or 256 KB.

## How the service uses them

- `POST /v1/backups/compare` takes a `.def`, a `.tdf`, or a zip with an account's `.cif` and `.tdf`.
  The model and firmware major come from a `.def`'s name (`PE64_V6_ENG.def`) or the `.cif`; a
  lone `.tdf` says neither, so only its size is checked.
- `GET /v1/snapshots/{id}/wintex` writes a snapshot as an account: key 0 (so Wintex doesn't check
  the file password against its own), no file password, the UDL password from the snapshot, panel
  type from the model and the version as major.minor ("6.06"). The image is the whole of config
  memory but the logs, codes and passwords included, so sending the account from Wintex puts the
  panel back as it was. With key 0 none of it is encrypted: keep the file private. A snapshot
  taken without secrets (before 2026-12-22, or with `gateway.protected` set) has zeros there, which
  the panel reads as no code: sending the whole of that one would clear every user code and the
  UDL password. The zip's note says which it is.

## Not yet checked

- That Wintex 8.2.1.15 opens an exported account (it hasn't been run here), and the form it
  writes the software version in (this writes "6.06").

- That Wintex opens an account with only the `.cif` and `.tdf` (the other files are read by their
  own pages; a new account starts without them).
- What the panel-details strings between 0x16E and 0x1D2 hold, in order.
