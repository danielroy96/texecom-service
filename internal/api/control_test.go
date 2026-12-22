package api_test

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Arming, part arming and disarming from the app.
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
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full", "by": "Alex"}, token)
	// The test panel's remote arming is Instant (System config 58): only the exit settle time (8 s).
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
	code, out = r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468", "by": "Alex"}, token)
	if code != 200 || out["user"] != "Alex" {
		t.Fatalf("disarm with Alex's code: %d %v", code, out)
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

// A Force omit zone that's open doesn't stop an arm: the panel omits it at the end of the exit
// time if it's still open (INS176, zone attributes).
func TestForceOmitZonesDontStopAnArm(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) {
		p.Mem[0x140+2*9] |= 1 << 1 // zone 10: Force omit
		p.Open[10] = true
	})
	testutil.Eventually(t, 5*time.Second, "zone 10 open", func() bool {
		_, st := r.get(t, "/v1/state")
		return st["zones"].(map[string]any)["10"].(map[string]any)["active"] == true
	})
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	if code != 200 {
		t.Fatalf("full arm with a Force omit zone open: %d %v", code, out)
	}
	if fo, _ := out["force_omit"].([]any); len(fo) != 1 || fo[0].(map[string]any)["zone"] != 10.0 {
		t.Errorf("force omit %v", out["force_omit"])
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

// Wrong codes sent together are still counted one at a time: three are compared, the rest wait
// out the lockout.
func TestConcurrentWrongCodesStillLockOut(t *testing.T) {
	r := start(t, false, "  control: true")
	r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	var compared, refused atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			switch code, _ := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "0000"}, token); code {
			case 403:
				compared.Add(1)
			case 429:
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	if compared.Load() != 3 || refused.Load() != 17 {
		t.Errorf("%d codes compared and %d refused, want 3 and 17", compared.Load(), refused.Load())
	}
}

// With remote arming Timed (System config 58 clear), the app counts down the area's exit delay.
func TestArmWithTimedRemoteArming(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x1070+58/8] &^= 1 << (58 % 8) })
	code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full", "by": "Alex"}, token)
	if code != 200 || out["exit_seconds"] != 30.0 {
		t.Fatalf("arm: %d %v", code, out)
	}
}

// The log marks the entries that record the app's own commands, and says who asked: from the
// archive, and read straight from the panel when there's no data_dir.
func TestLogMarksTheAppsCommands(t *testing.T) {
	for _, hist := range []*history.Timing{fastHistory, nil} {
		r := startWith(t, hist, false, "  control: true")
		r.panel.Log(31, 0, 2, 1) // a user code at a keypad, before
		if code, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full", "by": "Alex"}, token); code != 200 {
			t.Fatalf("arm: %d %v", code, out)
		}
		testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
		if code, out := r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": "2468", "by": "Sam"}, token); code != 200 {
			t.Fatalf("disarm: %d %v", code, out)
		}
		testutil.Eventually(t, 5*time.Second, "disarmed", func() bool { return areaState(t, r) == "disarmed" })
		r.panel.Log(37, 6, 3, 1) // user 3 sets the area at a keypad straight after: not the app's
		want := []struct {
			code, group, parameter int
			fromApp                any
			user                   any
		}{
			{31, 0, 2, nil, nil},
			{32, 16, 0, true, "Alex"}, // Exit Started
			{37, 6, 0, true, "Alex"},  // Open/Close, armed
			{42, 5, 0, true, "Sam"},
			{37, 6, 3, nil, nil},
		}
		var es []map[string]any
		testutil.Eventually(t, 5*time.Second, "the log", func() bool {
			_, lg := r.get(t, "/v1/log?fresh=1")
			es = entriesOf(lg)
			return len(es) >= len(want)
		})
		for _, w := range want {
			found := false
			for _, e := range es {
				if e["code"] == float64(w.code) && e["group"] == float64(w.group) && e["parameter"] == float64(w.parameter) {
					found = true
					if e["from_app"] != w.fromApp || e["app_user"] != w.user {
						t.Errorf("archive %v: entry %d/%d/%d from_app %v app_user %v", hist != nil, w.code, w.group, w.parameter, e["from_app"], e["app_user"])
					}
				}
			}
			if !found {
				t.Errorf("archive %v: no entry %d/%d/%d in %v", hist != nil, w.code, w.group, w.parameter, es)
			}
		}
	}
}
