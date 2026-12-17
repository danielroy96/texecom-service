# Contributing

Thanks for helping. The most useful thing for most people is **evidence from a panel**: if yours
isn't an Elite 64 on V6.06, the memory map's settings for it are unchecked (see README, "Which
panels").

## Checking a setting on your panel

1. Run the service with `gateway.writes: false`. Take a snapshot (`POST /v1/history/snapshots`).
2. Change one setting at the keypad (installation manual INS176 for the keys), and leave the
   engineer menu.
3. Take another snapshot and compare the two in the app's History, or with the API.
4. Open an issue with the model, firmware (`GET /v1/panel`), the setting and the bytes that
   changed. **Never paste a full dump**: it holds the codes and the UDL password.

## Code

- Go, `gofmt`, `go vet ./...`, `go test -race ./...`. The fake panel (`cmd/fake-panel`) runs
  everything without hardware; see [docs/development.md](docs/development.md).
- A new or changed field in `internal/memmap` needs its evidence in the comment and in
  `docs/memory-map.md`, and a `Status` that matches it: only `verified` for what was checked on a
  real panel.
- Never add a Connect command the protocol notes list as unsafe (reboot, user record writes) or
  anything that presses Fire, PA or Medical.
- Secrets: no codes, passwords, IDs or real addresses in code, tests, fixtures or docs. Gitleaks
  runs in CI.

By contributing you agree your work is released under the MIT licence.
