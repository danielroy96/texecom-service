package api_test

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Omitting and reinstating zones, with Connect's Bypass Zone and Unbypass Zone.
func TestOmitAndReinstate(t *testing.T) {
	r := start(t, false, "  control: true")
	omit := func(zone, code string) (int, map[string]any) {
		return r.call(t, "POST", "/v1/zones/"+zone+"/omit", map[string]any{"code": code, "by": "Alex"}, token)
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

	// Alex's code: Bypass Zone 10; the panel reports the zone omitted. No keys are pressed.
	if code, out := omit("10", "2468"); code != 200 || out["user"] != "Alex" || out["omitted"] != true {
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
