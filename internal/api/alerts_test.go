package api_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
)

// System alerts, and a reset as the keypad would do it.
func TestAlertsAndReset(t *testing.T) {
	r := start(t, false, "  reset: true")
	_, a := r.get(t, "/v1/alerts")
	if area := a["areas"].([]any)[0].(map[string]any); area["reset_required"] != false || len(a["alarms"].([]any)) != 0 {
		t.Fatalf("quiet panel %v", a)
	}
	// Unset: System Open (13) is the only system flag; it's a status, not a fault.
	if a["system_flags"] != "0020000000000000" {
		t.Errorf("system flags %v", a["system_flags"])
	}
	if sys, _ := json.Marshal(a["system"]); string(sys) != `[{"flag":13,"kind":"status","name":"System Open"}]` {
		t.Errorf("system %s", sys)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.SystemFlags = []int{connect.SysMainsOff, connect.SysServiceRequired} })
	_, a = r.get(t, "/v1/alerts")
	if sys, _ := json.Marshal(a["system"]); string(sys) != `[{"flag":1,"kind":"fault","name":"Mains Power Off"},`+
		`{"flag":8,"kind":"attention","name":"Service Required"},{"flag":13,"kind":"status","name":"System Open"}]` {
		t.Errorf("mains off, service due: %s", sys)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.SystemFlags = nil })
	// An earlier alarm, reset; then a new one on zone 9.
	r.panel.Log(45, 5, 0, 1)
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	r.panel.AlarmLog(1, 1, 3, 9, 1, time.Now().Add(time.Minute))
	_, a = r.get(t, "/v1/alerts")
	area := a["areas"].([]any)[0].(map[string]any)
	alarms := a["alarms"].([]any)
	if area["reset_required"] != true || area["resettable"] != false || len(alarms) != 1 ||
		alarms[0].(map[string]any)["parameter"] != 9.0 || a["last_reset"] == nil {
		t.Fatalf("after an alarm: %v", a)
	}

	// Reset Required is an engineer reset: the panel would take Connect's reset, so the service
	// doesn't send one.
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "engineer_reset" {
		t.Errorf("engineer reset: %d %v", code, body)
	}
	if r.panel.Count(connect.CmdResetAreas) != 0 {
		t.Fatal("the panel got a reset for an engineer reset")
	}
	// An alarm a user may reset: in alarm, not set, no engineer reset.
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired, p.Alarm, p.Armed = false, true, true })
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "not_resettable" {
		t.Errorf("reset while set: %d %v", code, body)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	if _, a := r.get(t, "/v1/alerts"); a["areas"].([]any)[0].(map[string]any)["resettable"] != true {
		t.Errorf("in alarm, unset: %v", a["areas"])
	}
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 200 {
		t.Fatalf("reset: %d %v", code, body)
	}
	_, a = r.get(t, "/v1/alerts")
	if area := a["areas"].([]any)[0].(map[string]any); area["reset_required"] != false || len(a["alarms"].([]any)) != 0 {
		t.Errorf("after the reset: %v", a)
	}
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "not_resettable" {
		t.Errorf("reset with nothing to reset: %d %v", code, body)
	}
	if code, _ := r.call(t, "POST", "/v1/areas/9/reset", map[string]any{}, token); code != 404 {
		t.Errorf("area 9: %d", code)
	}
}

func TestResetOffByDefault(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	if code, _ := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 403 {
		t.Errorf("%d", code)
	}
	if r.panel.Count(connect.CmdResetAreas) != 0 {
		t.Error("the panel got a reset")
	}
}
