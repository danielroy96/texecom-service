---
name: local-stack
description: Run texecom-service and texecom-dashboard locally against the simulated Elite 64 (fake panel), on ports that don't clash with the live-service tunnel. Use before trying any service or dashboard change in a browser, or when asked to run, start or screenshot the app.
---

# Run the stack against the fake panel

Never develop against the real alarm. The fake panel (`cmd/fake-panel`, `internal/fakepanel`)
speaks Connect and UDL like an Elite 64 V6.06.02, with settings copied from the test panel.

## Ports

**8710 may be a tunnel to a live service** (it's the service's default), and another session may
be running a fake panel on 10001. Check first and pick free ports:

```bash
lsof -iTCP -sTCP:LISTEN -n -P | grep -E ':(8710|87[0-9][0-9]|1000[0-9]|3000|30[0-9][0-9])\b'
```

The defaults below use 10011 (fake panel), 8721 (gateway) and 3010 (dashboard).

## 1. Config

Write a throwaway config in the session's scratchpad (never in the repo: `config.yml` is
git-ignored because a real one holds a real panel's details):

```yaml
bridge: { transport: tcp, host: 127.0.0.1, port: 10011 }
mqtt: { host: 127.0.0.1, port: 18830, username: texecom, topic: texecom, discovery_prefix: homeassistant }
panel_name: Texecom alarm
data_dir: <scratchpad>/data          # makes history, snapshots, the journal and test runs work
panel_time_zone: Europe/London
areas: [{ number: 1 }]
gateway:
  host: 127.0.0.1
  port: 8721
  writes: true                         # the simulator, so nothing real changes
  keypad: true
  control: true
  reset: true
  clock: true
  chime: true
  tests: true
  codes: true
  keypad_names: [Hall]
```

No MQTT broker is needed: the service keeps retrying MQTT and everything else works.

## 2. Build and start (in the background)

```bash
SP=<scratchpad>
go build -o $SP/fake ./cmd/fake-panel && go build -o $SP/svc ./cmd/texecom-service
$SP/fake -listen 127.0.0.1:10011 -password devpw -activity 20s > $SP/fake.log 2>&1   # run_in_background
CONFIG=$SP/config.yml UDL_PASSWORD=devpw MQTT_PASSWORD=x \
  GATEWAY_TOKEN=devdevdevdevdevdevdevdevdevdevdev $SP/svc > $SP/svc.log 2>&1         # run_in_background
curl -s -H "Authorization: Bearer devdevdevdevdevdevdevdevdevdevdev" http://127.0.0.1:8721/v1/panel
```

Useful fake-panel flags (`-h` for all): `-activity 10s` (a zone and output toggle), `-after-alarm`
(area A waits for a reset), `-system-flags 1,8` (mains off, service due), `-clock-drift 90s`,
`-exit-delay 0`, `-ignore-logins 3`, `-key-lockout 1m`, `-mem file.bin` (a 32 KB config image).

## 3. The dashboard

```bash
cd ../texecom-dashboard
NUXT_GATEWAY_URL=http://127.0.0.1:8721 NUXT_GATEWAY_TOKEN=devdevdevdevdevdevdevdevdevdevdev \
  NUXT_DEV_SKIP_AUTH=true mise exec -- npx nuxt dev --port 3010     # run_in_background
```

Open http://localhost:3010 in the browser pane. Check desktop (1440×900) and tablet widths.

## 4. Clean up

Stop only the processes you started (by PID), and delete the scratch config and data dir.
