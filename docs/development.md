# Development

```bash
mise install                 # Go, pinned
go test -race ./...          # against the simulated panel; no hardware needed
go vet ./...
```

**The fake panel** (`internal/fakepanel`, `cmd/fake-panel`) simulates an Elite 64 speaking Connect and UDL on one TCP port. Its memory is shaped like a real Elite 64's (V6.06.02), with made-up names and codes. The tests use it, and you can run the whole service against it:

```bash
go run ./cmd/fake-panel -listen 127.0.0.1:10001 -password devpw -activity 10s
cp config.example.yml config.yml   # set bridge.host 127.0.0.1, mqtt.host to a broker (or leave it: MQTT just retries)
CONFIG=config.yml UDL_PASSWORD=devpw MQTT_PASSWORD=x GATEWAY_TOKEN=dev go run ./cmd/texecom-service
curl -H 'Authorization: Bearer dev' localhost:8710/v1/config/zones/9
```

`-activity` toggles a motion sensor (and digi output 1) so the event stream and the outputs have something to show. The simulated virtual keypad knows a little: Chime toggles area 1's chime (area flag 39, as on the real panel), a user code then Omit, a zone number and Yes omits or reinstates an Omittable zone (the service uses Connect's Bypass Zone instead, which the simulator also answers), a code then Yes full sets, a code then Menu asks "Arming Menu ?" then (Menu again) "User Menu ?", whose System Tests (4) and Walk Test (5) run the tests the gateway starts (the walk test raises the Walk Test area flag), and Set LCD Display shows its 32 characters until a key is pressed or 10 s pass. All of that is the expected behaviour, not the real panel's, which is still to be checked. `-exit-delay` is how long arming takes (30 s; 0 arms at once), and arming takes full or part arms. `-enter 10s` opens the front door that long after arming, as someone coming in would: the entry delay runs, then the second entry delay, then the alarm, unless it's disarmed first. `-mem file.bin` loads a 32 KB memory image instead of the fixture. `-clock-drift 5m` starts its clock five minutes fast (`-tz` sets its zone), and `-after-alarm` starts with area A waiting for a reset after an alarm on zone 9, for the dashboard's system alerts. `-slow-udl` answers UDL as slowly as the live panel (about 70 ms a request, then 19200 baud 8N2), to see how pages feel on the real line.

**Mapping the panel's memory:** `cmd/memwatch` reads ranges through the gateway every couple of seconds and prints each byte that changes, after learning for a minute which ones change by themselves (the clock, the keypad screen). Do one thing at a time at the panel and type a note (Enter) to mark it:

```bash
ssh -L 8710:127.0.0.1:8710 you@your-server   # if the service runs on another machine
GATEWAY_TOKEN=… go run ./cmd/memwatch -range live:0x1600-0x1700 -range config:0x5518-0x5640
```

It only reads. For codes and passwords it prints that they changed, not the bytes, unless you pass `-show-secrets`. Every read goes over the panel's 19200-baud line, so watch a few hundred bytes, not all of it.

To run a development copy against the real panel, stop the deployed service first: the bridge only has room for one client. Over `esphome_api` that needs the bridge's API key.

**Never commit panel dumps.** Config memory holds the user codes and the UDL password in plain text.
