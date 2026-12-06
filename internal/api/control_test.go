package api_test

import (
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Task 08: arming, part arming and disarming from the app.

func areaState(t *testing.T, r *rig) any {
	t.Helper()
	_, st := r.get(t, "/v1/state")
	return st["areas"].(map[string]any)["1"].(map[string]any)["state"]
}

func TestControlIsOffByDefault(t *testing.T) {
	r := start(t, false)
	for _, path := range []string{"/v1/areas/1/arm", "/v1/areas/1/disarm"} {
		if code, _ := r.call(t, "POST", path, map[string]any{"mode": "full", "code": "2468"}, token); code != 403 {
			t.Errorf("%s with control off: %d", path, code)
		}
	}
	if n := r.panel.Count(connect.CmdArmAreas) + r.panel.Count(connect.CmdDisarmAreas); n != 0 {
		t.Errorf("%d arm or disarm commands reached the panel", n)
	}
	_, info := r.get(t, "/v1/panel")
	if info["controls"].(map[string]any)["control"] != false {
		t.Errorf("controls %v", info["controls"])
	}
}

func TestArmAndDisarmWithAPanelCode(t *testing.T) {
	r := start(t, false, "  control: true")
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full", "by": "Dan"}, token)
	// The lab panel's remote arming is Instant (System config 58): only the exit settle time (8 s).
	if code != 200 || out["exit_seconds"] != 8.0 {
		t.Fatalf("arm: %d %v", code, out)
	}
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	// Arming twice: refused by the service, without asking the panel.
	if code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token); code != 409 || out["code"] != "not_unset" {
		t.Errorf("arm while armed: %d %v", code, out)
	}
	for _, c := range []struct {
		code, want string
		status     int
	}{
		{"12", "", 400},             // not a code
		{"1111", "wrong_code", 403}, // nobody's
		{"1234", "wrong_code", 403}, // the engineer's: not from the app
	} {
		if status, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": c.code}, token); status != c.status || (c.want != "" && out["code"] != c.want) {
			t.Errorf("disarm with %s: %d %v", c.code, status, out)
		}
	}
	if r.panel.Count(connect.CmdDisarmAreas) != 0 {
		t.Fatal("a wrong code reached the panel")
	}
	code, out = r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468", "by": "Dan"}, token)
	if code != 200 || out["user"] != "Dan" {
		t.Fatalf("disarm with Dan's code: %d %v", code, out)
	}
	testutil.Eventually(t, 5*time.Second, "disarmed", func() bool { return areaState(t, r) == "disarmed" })
	if code, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468"}, token); code != 409 || out["code"] != "not_set" {
		t.Errorf("disarm while unset: %d %v", code, out)
	}
}

func TestPartArm(t *testing.T) {
	r := start(t, false, "  control: true")
	if code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "part2"}, token); code != 200 {
		t.Fatalf("part arm: %d %v", code, out)
	}
	testutil.Eventually(t, 5*time.Second, "part armed", func() bool { return areaState(t, r) == "armed_home" })
	r.panel.Lock(func(p *fakepanel.Panel) {
		if !slices.Equal(p.ArmTypes, []byte{connect.ArmPart2}) {
			t.Errorf("arm types %v", p.ArmTypes)
		}
	})
	if code, _ := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "part4"}, token); code != 400 {
		t.Errorf("part4: %d", code)
	}
}

func TestOpenZonesStopAnArm(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) {
		p.Mem[0x140+2*9] |= 1 << 2 // zone 10: Part 1 omit
		p.Open[9], p.Open[10] = true, true
	})
	testutil.Eventually(t, 5*time.Second, "zones 9 and 10 open", func() bool {
		_, st := r.get(t, "/v1/state")
		z := st["zones"].(map[string]any)
		return z["9"].(map[string]any)["active"] == true && z["10"].(map[string]any)["active"] == true
	})
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	if code != 409 || out["code"] != "zones_open" {
		t.Fatalf("full arm with the living room open: %d %v", code, out)
	}
	if zs := out["zones"].([]any); len(zs) != 1 || zs[0].(map[string]any)["name"] != "Living Room" {
		t.Errorf("blocking zones %v", zs)
	}
	// Part 1 leaves the living room out; the front door is the way out.
	code, out = r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "part1"}, token)
	if code != 200 {
		t.Fatalf("part 1: %d %v", code, out)
	}
	if ex := out["open_exit_route"].([]any); len(ex) != 1 || ex[0].(map[string]any)["zone"] != 9.0 {
		t.Errorf("exit route %v", ex)
	}
}

func TestResetBeforeArming(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	if code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token); code != 409 || out["code"] != "reset_required" {
		t.Errorf("arm wanting a reset: %d %v", code, out)
	}
}

func TestWrongCodesLockDisarmingOut(t *testing.T) {
	r := start(t, false, "  control: true")
	r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	for i, want := range []string{"wrong_code", "wrong_code", "locked_out"} {
		if code, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "0000"}, token); code != 403 || out["code"] != want {
			t.Errorf("wrong code %d: %d %v", i+1, code, out)
		}
	}
	// Locked out: even the right code waits.
	if code, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468"}, token); code != 429 || out["retry_after"] == nil {
		t.Errorf("right code while locked out: %d %v", code, out)
	}
	if r.panel.Count(connect.CmdDisarmAreas) != 0 {
		t.Error("a disarm reached the panel")
	}
}

// ---------------------------------------------------------------------- tasks 05-07

func TestDiagnosticsDevices(t *testing.T) {
	r := start(t, false, "  keypad_names: [Hall]")
	code, d := r.get(t, "/v1/diagnostics/devices")
	if code != 200 {
		t.Fatalf("%d %v", code, d)
	}
	p := d["power"].(map[string]any)
	if p["raw"] != "b0aead1c01" || p["panel_voltage"] != 13.56 || p["mains"] != true {
		t.Errorf("power %v", p)
	}
	kp := d["keypads"].([]any)
	if len(kp) != 4 || kp[0].(map[string]any)["name"] != "Hall" || kp[0].(map[string]any)["screen"] != true || kp[1].(map[string]any)["known"] != false {
		t.Errorf("keypads %v", kp)
	}
	if ex := d["expanders"].([]any); len(ex) != 3 {
		t.Errorf("expanders %v", ex)
	}
	if d["status_mapped"] != false || d["config_error"] != nil {
		t.Errorf("status_mapped %v, config_error %v", d["status_mapped"], d["config_error"])
	}
}

func TestDiagnosticsZonesCountActivations(t *testing.T) {
	r := start(t, false)
	for _, st := range []byte{1, 0, 1, 0, 2, 0} { // active twice, then a tamper
		r.panel.Push([]byte{connect.MsgZone, 11, st})
	}
	var bedroom map[string]any
	testutil.Eventually(t, 5*time.Second, "two activations", func() bool {
		_, d := r.get(t, "/v1/diagnostics/zones")
		for _, z := range d["zones"].([]any) {
			if z := z.(map[string]any); z["zone"] == 11.0 {
				bedroom = z
			}
		}
		return bedroom != nil && bedroom["activations"] == 2.0 && bedroom["last_tamper"] != nil
	})
	if bedroom["wireless"] != true || bedroom["last_active"] == nil {
		t.Errorf("bedroom %v", bedroom)
	}
}

func TestDiagnosticsWireless(t *testing.T) {
	r := startWith(t, fastHistory, false)
	r.panel.Log(97, 20, 11, 1) // Supervision Fault, zone 11
	var zones map[float64]map[string]any
	testutil.Eventually(t, 5*time.Second, "zone 11's supervision fault", func() bool {
		_, d := r.get(t, "/v1/diagnostics/wireless")
		zones = map[float64]map[string]any{}
		for _, z := range d["zones"].([]any) {
			z := z.(map[string]any)
			zones[z["zone"].(float64)] = z
		}
		return zones[11] != nil && zones[11]["supervision_fault"] == true
	})
	if len(zones) != 4 || zones[9]["supervision_fault"] != false || zones[9]["device_mode"] != 0.0 {
		t.Errorf("wireless zones %v", zones)
	}
	_, d := r.get(t, "/v1/diagnostics/wireless")
	devs := d["devices"].([]any)
	if len(devs) != 4 || devs[0].(map[string]any)["device_id"] != "200001" || len(devs[0].(map[string]any)["raw"].(string)) != 18 {
		t.Errorf("devices %v", devs)
	}
}

func TestLiveReadsHideTypedCodes(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Live[0x0C9F:], "2468----") })
	code, out := r.call(t, "POST", "/v1/raw/read", map[string]any{"region": "live", "address": 0x0C90, "length": 0x20}, token)
	if code != 200 || len(out["redacted"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if data := out["data"].(string); data[2*0xF:2*0x17] != "0000000000000000" {
		t.Errorf("typed code read out: %s", data)
	}
}

// With remote arming Timed (System config 58 clear), the app counts down the area's exit delay.
func TestArmWithTimedRemoteArming(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x1070+58/8] &^= 1 << (58 % 8) })
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full", "by": "Dan"}, token)
	if code != 200 || out["exit_seconds"] != 30.0 {
		t.Fatalf("arm: %d %v", code, out)
	}
}
