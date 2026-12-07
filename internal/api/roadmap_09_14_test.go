package api_test

import (
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

func zoneOf(t *testing.T, r *rig, z string) map[string]any {
	t.Helper()
	_, st := r.get(t, "/v1/state")
	return st["zones"].(map[string]any)[z].(map[string]any)
}

func connectKeys(r *rig) []byte {
	var keys []byte
	r.panel.Lock(func(p *fakepanel.Panel) { keys = slices.Clone(p.ConnectKeys) })
	return keys
}

// sent counts the Connect commands the fake panel received with this number.
func sent(r *rig, cmd int) int {
	n := 0
	r.panel.Lock(func(p *fakepanel.Panel) {
		for _, c := range p.Received {
			if c == cmd {
				n++
			}
		}
	})
	return n
}

// keys spells a key sequence in the virtual keypad's codes.
func keys(names ...string) []byte {
	var out []byte
	for _, n := range names {
		out = append(out, api.Keys[n])
	}
	return out
}

// Task 09: omitting and reinstating zones, with Connect's Bypass Zone and Unbypass Zone.
func TestOmitAndReinstate(t *testing.T) {
	r := start(t, false, "  control: true")
	omit := func(zone, code string) (int, map[string]any) {
		return r.call(t, "POST", "/v1/zones/"+zone+"/omit", map[string]any{"code": code, "by": "Dan"}, token)
	}
	// Refused before anything is sent: no Omittable attribute (the front door), a zone not in
	// use, a code that isn't a user's, and the engineer's.
	if code, out := omit("9", "2468"); code != 409 || out["code"] != "not_omittable" {
		t.Errorf("front door: %d %v", code, out)
	}
	if code, _ := omit("40", "2468"); code != 404 {
		t.Errorf("unused zone: %d", code)
	}
	for _, c := range []string{"1111", "1234"} {
		if code, out := omit("10", c); code != 403 || out["code"] != "wrong_code" {
			t.Errorf("code %s: %d %v", c, code, out)
		}
	}
	if n := sent(r, connect.CmdBypassZone); n != 0 {
		t.Fatalf("Bypass Zone sent before the checks passed: %d", n)
	}

	// Dan's code: Bypass Zone 10; the panel reports the zone omitted. No keys are pressed.
	if code, out := omit("10", "2468"); code != 200 || out["user"] != "Dan" || out["omitted"] != true {
		t.Fatalf("omit the living room: %d %v", code, out)
	}
	if n := sent(r, connect.CmdBypassZone); n != 1 {
		t.Errorf("Bypass Zone sent %d times", n)
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Errorf("keys pressed: % x", k)
	}
	if zoneOf(t, r, "10")["bypassed"] != true {
		t.Error("zone 10 isn't shown omitted")
	}
	if code, out := omit("10", "2468"); code != 409 || out["code"] != "already_omitted" {
		t.Errorf("omit twice: %d %v", code, out)
	}

	// Arming goes ahead with the omitted zone open.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Open[10] = true })
	testutil.Eventually(t, 5*time.Second, "zone 10 open", func() bool { return zoneOf(t, r, "10")["active"] == true })
	if code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token); code != 200 {
		t.Fatalf("arm with zone 10 omitted and open: %d %v", code, out)
	}
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	if code, out := r.call(t, "POST", "/v1/zones/10/reinstate", map[string]any{"code": "2468"}, token); code != 409 || out["code"] != "not_unset" {
		t.Errorf("reinstate while set: %d %v", code, out)
	}
	if code, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468"}, token); code != 200 {
		t.Fatalf("disarm: %d %v", code, out)
	}
	// The fake panel reinstates omits on disarm, as "Omitted zones: reinstated on disarm" does.
	testutil.Eventually(t, 5*time.Second, "zone 10 back", func() bool { return zoneOf(t, r, "10")["bypassed"] == false })

	// Omit and reinstate again from the app.
	r.panel.Lock(func(p *fakepanel.Panel) { delete(p.Open, 10) })
	if code, out := omit("11", "2468"); code != 200 {
		t.Fatalf("omit the bedroom: %d %v", code, out)
	}
	if code, out := r.call(t, "POST", "/v1/zones/11/reinstate", map[string]any{"code": "2468"}, token); code != 200 || out["omitted"] != false {
		t.Fatalf("reinstate the bedroom: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) {
		if p.Omitted[11] {
			t.Error("the panel still has zone 11 omitted")
		}
	})
	if n := sent(r, connect.CmdUnbypassZone); n != 1 {
		t.Errorf("Unbypass Zone sent %d times", n)
	}
}

func TestOmitIsOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/zones/10/omit", map[string]any{"code": "2468"}, token); code != 403 {
		t.Errorf("omit with control off: %d", code)
	}
	if n := sent(r, connect.CmdBypassZone); n != 0 {
		t.Errorf("Bypass Zone sent %d times", n)
	}
}

// When the panel ACKs Bypass Zone but doesn't report the zone omitted, the service says so, with
// the areas' states.
func TestOmitNotConfirmed(t *testing.T) {
	old := api.OmitWait
	api.OmitWait = 500 * time.Millisecond
	t.Cleanup(func() { api.OmitWait = old })
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.IgnoreBypass = true })
	code, out := r.call(t, "POST", "/v1/zones/10/omit", map[string]any{"code": "2468"}, token)
	if code != 409 || out["code"] != "not_confirmed" {
		t.Fatalf("omit the panel ignored: %d %v", code, out)
	}
	if a := out["areas"].(map[string]any); a["1"] != "disarmed" {
		t.Errorf("areas after: %v", a)
	}
}

// Task 10: chime, by the Chime key, confirmed from live memory.
func TestChimeUnmapped(t *testing.T) {
	r := start(t, false, "  chime: true")
	if _, out := r.get(t, "/v1/chime"); out["mapped"] != false {
		t.Errorf("chime %v", out)
	}
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 501 || out["code"] != "not_mapped" {
		t.Errorf("set chime unmapped: %d %v", code, out)
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Errorf("%d keys pressed", len(k))
	}
}

func TestChime(t *testing.T) {
	memmap.Elite64.Chime = fakepanel.ChimeAddr // where the simulator keeps it
	t.Cleanup(func() { memmap.Elite64.Chime = 0 })
	r := start(t, false, "  chime: true", "  control: true")
	chime := func() any {
		_, out := r.get(t, "/v1/chime")
		return out["areas"].(map[string]any)["1"]
	}
	if chime() != false {
		t.Fatal("chime starts on")
	}
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 200 || out["changed"] != true {
		t.Fatalf("chime on: %d %v", code, out)
	}
	if chime() != true || !slices.Equal(connectKeys(r), keys("chime")) {
		t.Fatalf("after chime on: %v, keys % x", chime(), connectKeys(r))
	}
	// Already on: nothing pressed.
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 200 || out["changed"] != false {
		t.Errorf("chime on again: %d %v", code, out)
	}
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": false}, token); code != 200 || chime() != false {
		t.Errorf("chime off: %d, now %v", code, chime())
	}
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{}, token); code != 400 {
		t.Errorf("no on: %d", code)
	}
	// Never while set.
	r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 423 {
		t.Errorf("chime while set: %d", code)
	}
	if n := len(connectKeys(r)); n != 2 {
		t.Errorf("%d keys pressed, want 2", n)
	}
}

func TestChimeIsOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 403 {
		t.Errorf("chime with gateway.chime off: %d", code)
	}
	_, info := r.get(t, "/v1/panel")
	if info["controls"].(map[string]any)["chime"] != false {
		t.Errorf("controls %v", info["controls"])
	}
}

// Task 13: output states from Connect's output messages.
func TestOutputs(t *testing.T) {
	r := start(t, false)
	output := func(out map[string]any, name string) map[string]any {
		for _, o := range out["outputs"].([]any) {
			if o := o.(map[string]any); o["name"] == name {
				return o
			}
		}
		t.Fatalf("no %s in %v", name, out["outputs"])
		return nil
	}
	_, out := r.get(t, "/v1/outputs")
	if out["config_error"] != nil {
		t.Errorf("config: %v", out["config_error"])
	}
	// Read with Get Outputs at the start of the session, before any message.
	if o := output(out, "Digi output 1"); o["on"] != false || o["location"] != 1.0 || o["bit"] != 0.0 {
		t.Errorf("digi output 1 before any message: %v", o)
	}
	if locs := out["locations"].([]any); len(locs) != 10 || locs[0].(map[string]any)["source"] != "read" {
		t.Errorf("locations read at the start: %v", locs)
	}
	if n := sent(r, connect.CmdGetOutputs); n != 10 {
		t.Errorf("Get Outputs sent %d times", n)
	}
	if o := output(out, "Digi channel 10"); o["location"] != 3.0 || o["bit"] != 1.0 {
		t.Errorf("digi channel 10: %v", o)
	}
	if o := output(out, "Keypad output 1"); o["location"] != nil {
		t.Errorf("keypad output 1: %v", o)
	}
	r.panel.SetOutput(1, 0b101)
	testutil.Eventually(t, 5*time.Second, "digi outputs 1 and 3 on", func() bool {
		_, out := r.get(t, "/v1/outputs")
		return output(out, "Digi output 1")["on"] == true && output(out, "Digi output 2")["on"] == false &&
			output(out, "Digi output 3")["on"] == true
	})
	_, out = r.get(t, "/v1/outputs")
	if l := out["locations"].([]any)[1].(map[string]any); l["name"] != "Digi outputs" || l["source"] != "message" {
		t.Errorf("digi outputs location %v", l)
	}
	if o := output(out, "Panel output 1"); o["on"] != false {
		t.Errorf("panel output 1, read at the start: %v", o)
	}
	_, st := r.get(t, "/v1/state")
	if outs := st["outputs"].([]any); len(outs) != 10 || outs[1].(map[string]any)["state"] != 5.0 {
		t.Errorf("state outputs %v", st["outputs"])
	}
}

// Task 14: keypad messages with Connect's Set LCD Display.
func TestKeypadMessage(t *testing.T) {
	r := start(t, false, "  keypad: true", "  control: true")
	send := func(text string) (int, map[string]any) {
		return r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": text}, token)
	}
	for _, bad := range []string{"", "  ", "café", "one\ntwo\nthree", "a line that's far too long\nhi"} {
		if code, _ := send(bad); code != 400 {
			t.Errorf("%q: %d", bad, code)
		}
	}
	code, out := send("Window latch\nUse back door")
	if code != 200 {
		t.Fatalf("message: %d %v", code, out)
	}
	lines := out["screen"].(map[string]any)["lines"].([]any)
	if lines[0] != "Window latch    " || lines[1] != "Use back door   " {
		t.Errorf("screen after: %q", lines)
	}
	// 32 characters with no newline wrap at 16.
	if code, out := send("Back in 10 mins: door's on latch"); code != 200 || out["sent"].([]any)[1] != " door's on latch" {
		t.Errorf("wrapped: %d %v", code, out)
	}
	// A keypress clears it on the simulator.
	r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no"}, token)
	_, scr := r.get(t, "/v1/display")
	if scr["lines"].([]any)[0] != "Fake Panel      " {
		t.Errorf("after a key: %v", scr["lines"])
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseMessage = true })
	if code, out := send("Hello"); code != 409 || out["code"] != "refused" {
		t.Errorf("refused: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseMessage = false })
	r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	if code, _ := send("Hello"); code != 423 {
		t.Errorf("while set: %d", code)
	}
}

func TestKeypadMessageIsOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token); code != 403 {
		t.Errorf("message with gateway.keypad off: %d", code)
	}
}
