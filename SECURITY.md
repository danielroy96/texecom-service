# Security

This service controls an alarm panel. Please report anything that could let someone arm, disarm,
read codes or change settings without the gateway token (or, with `gateway.home_assistant`,
without a Home Assistant admin's sign-in), or get round its checks (wrong-code
lockouts, the areas-unset rule, protected ranges), privately: use GitHub's **Report a
vulnerability** on this repository, not a public issue.

What it protects, and how:

- **Codes, the UDL password, tag and keyfob IDs, the Unique ID and module PINs** never leave the
  service. The memory map marks them secret or protected; the API decodes codes to "is one set"
  and refuses to read or write protected ranges. Logs never contain them.
- **The gateway** answers nothing without `Authorization: Bearer <GATEWAY_TOKEN>` (32+ random
  characters). Each kind of change (writes, keypad, control, codes, tests, clock, chime, reset) is
  off until turned on in the config. With `gateway.home_assistant` set, every change also needs
  the signed-in person's own Home Assistant token, which the service checks with Home Assistant
  (admins only), so the gateway token alone can't change anything; wrong codes are then also
  counted per person.
- **Codes typed into the app** are checked by the service against the panel's own users, with the
  panel's option bits and areas, constant-time, behind a lockout. They're never sent to the panel
  or stored.
- **Panel dumps and config snapshots** hold codes in plain text on the panel's side: the service
  zeroes secrets in what it keeps, but never commit a raw dump.

It is not an insurance-graded or monitored system, and the ESP32 bridge's plain TCP transport has
no authentication: keep it on a trusted network, or use the `esphome_api` transport.
