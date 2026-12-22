# Security

This service controls an alarm panel. Please report anything that could let someone arm, disarm,
read codes or change settings without the gateway token (or, with `gateway.home_assistant`,
without a Home Assistant admin's sign-in), or get round its checks (wrong-code
lockouts, the areas-unset rule, protected ranges), privately: use GitHub's **Report a
vulnerability** on this repository, not a public issue.

What it protects, and how:

- **Codes, the UDL password, tag and keyfob IDs, the Unique ID and module PINs** are in the
  gateway's answers, the snapshots, the write journal and Wintex exports, so that a backup is
  complete. **Anyone with the gateway token can read them**, and reads don't need a Home Assistant
  sign-in: keep the token, `data_dir` and exports as safe as the codes themselves. The API marks
  them secret, and texecom-dashboard hides them until asked. Logs never contain them. To keep any
  of them in the service, list their addresses in `gateway.protected`: those are never read out,
  kept in a backup or put back.
- **The gateway** answers nothing without `Authorization: Bearer <GATEWAY_TOKEN>` (32+ random
  characters). Each kind of change (writes, keypad, control, codes, tests, clock, chime, reset) is
  off until turned on in the config. With `gateway.home_assistant` set, every change also needs
  the signed-in person's own Home Assistant token, which the service checks with Home Assistant
  (admins only), so the gateway token alone can't change anything; wrong codes are then also
  counted per person.
- **Codes typed into the app** are checked by the service against the panel's own users, with the
  panel's option bits and areas, constant-time, behind a lockout. They're never sent to the panel
  or stored.
- **Panel dumps, config snapshots and Wintex exports** hold codes in plain text. The service writes
  its own files readable only by its user, but doesn't encrypt them: encrypt any copy you keep
  elsewhere, and never commit one.

It is not an insurance-graded or monitored system, and the ESP32 bridge's plain TCP transport has
no authentication: keep it on a trusted network, or use the `esphome_api` transport.
