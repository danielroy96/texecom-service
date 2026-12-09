package api_test

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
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
	// No Home Assistant button: discovery clears any announced before.
	r.svc.MQTTConnected()
	if v, ok := r.broker.Get(clockButton); !ok || v != "" {
		t.Errorf("button config %q %v", v, ok)
	}
	r.svc.HandleMQTT("texecom/clock/set", []byte("PRESS"))
	time.Sleep(200 * time.Millisecond)
	if n := r.panel.Count(connect.CmdSetDateTime); n != 0 {
		t.Errorf("set %d times", n)
	}
}

const clockButton = "homeassistant/button/texecom/set_clock/config"

// Home Assistant's Set panel clock button (for its nightly automation).
func TestClockButton(t *testing.T) {
	r := start(t, false, "  clock: true")
	r.svc.MQTTConnected()
	if c := r.broker.JSON(clockButton); c["command_topic"] != "texecom/clock/set" || c["default_entity_id"] != "button.alarm_set_clock" {
		t.Fatalf("button config %v", c)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.ClockOffset = 90 * time.Second; p.Armed = true })
	r.svc.HandleMQTT("texecom/clock/set", []byte("PRESS"))
	time.Sleep(300 * time.Millisecond)
	if n := r.panel.Count(connect.CmdSetDateTime); n != 0 {
		t.Fatalf("set while armed: %d", n)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	r.svc.HandleMQTT("texecom/clock/set", []byte("PRESS"))
	r.svc.HandleMQTT("texecom/clock/set", []byte("PRESS")) // a repeat while it's busy is dropped
	testutil.Eventually(t, 5*time.Second, "clock set", func() bool { return r.panel.Count(connect.CmdSetDateTime) == 1 })
	if _, c := r.get(t, "/v1/clock"); c["drift_seconds"].(float64) < -1 || c["drift_seconds"].(float64) > 1 {
		t.Errorf("after the button: %v", c)
	}
	time.Sleep(1500 * time.Millisecond)
	if n := r.panel.Count(connect.CmdSetDateTime); n != 1 {
		t.Errorf("set %d times", n)
	}
}
