package api_test

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
)

// The panel's clock, and setting it.
func TestClock(t *testing.T) {
	r := start(t, false, "  clock: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.ClockOffset = 90 * time.Second })
	code, c := r.get(t, "/v1/clock")
	if d := c["drift_seconds"].(float64); code != 200 || d < 89 || d > 91 || c["settable"] != true {
		t.Fatalf("clock %d %v", code, c)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	if code, _ := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 423 {
		t.Errorf("set while armed: %d", code)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	code, c = r.call(t, "POST", "/v1/clock", map[string]any{}, token)
	if d := c["drift_seconds"].(float64); code != 200 || d < -1 || d > 1 || c["drift_before_seconds"].(float64) < 89 {
		t.Fatalf("after setting: %d %v", code, c)
	}
	if n := r.panel.Count(connect.CmdSetDateTime); n != 1 {
		t.Errorf("set %d times", n)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseClock = true })
	if code, body := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 409 {
		t.Errorf("refused: %d %v", code, body)
	}
}

func TestClockSettingOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, c := r.get(t, "/v1/clock"); code != 200 || c["settable"] != false {
		t.Errorf("read: %d %v", code, c)
	}
	if code, _ := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 403 {
		t.Errorf("set: %d", code)
	}
}
