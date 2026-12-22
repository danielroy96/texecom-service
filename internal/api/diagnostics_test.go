package api_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Once its settings are cached, the devices page reads the panel twice: the network's status
// table, and the keypads' and expanders' outputs together.
func TestDiagnosticsDevicesReadsLittle(t *testing.T) {
	r := start(t, false)
	if code, d := r.get(t, "/v1/diagnostics/devices"); code != 200 || d["status_mapped"] != true {
		t.Fatalf("%d %v", code, d)
	}
	var live, cfg int
	r.panel.Lock(func(p *fakepanel.Panel) { live, cfg = p.LiveReads, p.ConfigReads })
	if code, _ := r.get(t, "/v1/diagnostics/devices"); code != 200 {
		t.Fatal(code)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { live, cfg = p.LiveReads-live, p.ConfigReads-cfg })
	if live != 2 || cfg != 0 {
		t.Errorf("%d live reads and %d config reads, want 2 and 0", live, cfg)
	}
}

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
	if d["status_mapped"] != true || d["config_error"] != nil || d["status_error"] != nil {
		t.Errorf("status_mapped %v, config_error %v, status_error %v", d["status_mapped"], d["config_error"], d["status_error"])
	}
	// The fake panel has keypad 1 and expander 1, as the test panel does.
	k1 := kp[0].(map[string]any)["status"].(map[string]any)
	k2 := kp[1].(map[string]any)["status"].(map[string]any)
	e1 := d["expanders"].([]any)[0].(map[string]any)["status"].(map[string]any)
	if k1["fitted"] != true || k1["present"] != true || k1["missing"] != false || k2["fitted"] != false ||
		e1["errors"] != 4.0 || e1["aux_input_low"] != true || e1["volts"] != nil {
		t.Errorf("status: keypad 1 %v, keypad 2 %v, expander 1 %v", k1, k2, e1)
	}
	if n := d["network"].([]any); len(n) != 2 {
		t.Errorf("network %v", n)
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
	// Live radio state, from the simulator's copy of the real panel's records.
	radio := func(z float64) map[string]any { r, _ := zones[z]["radio"].(map[string]any); return r }
	if c := radio(9); c == nil || c["type_name"] != "Contact" || c["last_message_seconds"] != 690.0 ||
		c["low_battery"] != false || zones[9]["signal"] != 84.0 {
		t.Errorf("zone 9 %v", zones[9])
	}
	if p := radio(12); p == nil || p["low_battery"] != true || p["over_an_hour"] != true || p["repeaters"] != 1.0 ||
		zones[12]["signal"] != 77.0 {
		t.Errorf("zone 12 %v", zones[12])
	}
	if p := radio(12); fmt.Sprint(p["via"]) != "[10]" || fmt.Sprint(p["in_range"]) != "[9 10 11]" ||
		p["model"] != "Capture P15-W or Q20-W" || p["fault"] != false || radio(9)["via"] != nil {
		t.Errorf("zone 12's route %v", p)
	}
	if c, p := radio(9), radio(12); c["mode"] != "awake" || c["updating"] != false || c["walk_test"] != false ||
		p["mode"] != "awake" || p["updating"] != true || radio(10)["mode"] != "auto" {
		t.Errorf("modes: %v, %v", c, p)
	}
	_, d := r.get(t, "/v1/diagnostics/wireless")
	if d["signal_mapped"] != true || d["live_error"] != nil {
		t.Errorf("wireless %v", d)
	}
	if rc := d["receivers"].([]any); len(rc) != 1 || rc[0].(map[string]any)["version"] != "3.1.15" || rc[0].(map[string]any)["frequency_mhz"] != 868.0 ||
		rc[0].(map[string]any)["network"] != 5.0 || rc[0].(map[string]any)["last_zone"] != 40.0 || rc[0].(map[string]any)["jamming"] != false {
		t.Errorf("receivers %v", rc)
	}
	if s := fmt.Sprint(radio(9)["sensors"]); s != "[map[active:false label:Contact]]" {
		t.Errorf("zone 9's sensors %s", s)
	}
	devs := d["devices"].([]any)
	if len(devs) != 4 || devs[0].(map[string]any)["device_id"] != "200001" || len(devs[0].(map[string]any)["raw"].(string)) != 18 {
		t.Errorf("devices %v", devs)
	}
	if zones[9]["temperature_c"] != 19.0 || zones[12]["temperature_c"] != 23.0 {
		t.Errorf("temperatures: %v, %v", zones[9]["temperature_c"], zones[12]["temperature_c"])
	}
}

// Deleting a device at the keypad clears its type, and may leave its ID.
func TestDiagnosticsWirelessDeletedDevice(t *testing.T) {
	r := startWith(t, fastHistory, false)
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x06E8+2] = 0xFF })
	_, d := r.get(t, "/v1/diagnostics/wireless")
	for _, v := range d["devices"].([]any) {
		if v.(map[string]any)["zone"] == 11.0 {
			t.Errorf("zone 11's device was deleted: %v", v)
		}
	}
	if n := len(d["devices"].([]any)); n != 3 {
		t.Errorf("%d devices, not 3", n)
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

	// A wired keypad's code-entry bytes, before its screen (0x0EAF), are hidden too.
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Live[0x0EA7:], "1357----") })
	code, out = r.call(t, "POST", "/v1/raw/read", map[string]any{"region": "live", "address": 0x0EA0, "length": 0x30}, token)
	if code != 200 || len(out["redacted"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if data := out["data"].(string); data[2*0x7:2*0xF] != "0000000000000000" {
		t.Errorf("wired keypad's typed code read out: %s", data)
	}
}
