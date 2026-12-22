package api_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Output states from Connect's output messages.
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
	// Read with Get Outputs just after the session comes up, before any message.
	var out map[string]any
	testutil.Eventually(t, 5*time.Second, "every output location read", func() bool {
		_, out = r.get(t, "/v1/outputs")
		return len(out["locations"].([]any)) == panel.OutputLocations
	})
	if out["config_error"] != nil {
		t.Errorf("config: %v", out["config_error"])
	}
	if o := output(out, "Digi output 1"); o["on"] != false || o["location"] != 1.0 || o["bit"] != 0.0 {
		t.Errorf("digi output 1 before any message: %v", o)
	}
	if locs := out["locations"].([]any); locs[0].(map[string]any)["source"] != "read" {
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

// PC control outputs: read with Connect's command 18 and switched with 19, one bit at a time and
// behind gateway.control.
func TestPCOutputs(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) {
		p.PCOutputs = 0b0001                    // PC output 1 on
		copy(p.Mem[0x11DC:], []byte{1, 6})      // digi output 4 follows PC output 2
		copy(p.Mem[0x240:], "Porch light     ") // PC output 2's text
	})
	pc := func() []any {
		_, out := r.get(t, "/v1/outputs")
		if out["pc_error"] != nil || out["pc_control"] != true {
			t.Fatalf("pc_error %v, pc_control %v", out["pc_error"], out["pc_control"])
		}
		return out["pc_outputs"].([]any)
	}
	list := pc()
	p1, p2 := list[0].(map[string]any), list[1].(map[string]any)
	if len(list) != 8 || p1["on"] != true || p2["on"] != false || p2["text"] != "Porch light" || fmt.Sprint(p2["outputs"]) != "[6]" {
		t.Fatalf("pc outputs %v", list)
	}
	set := func(n string, body map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/outputs/pc/"+n, body, token)
	}
	if code, out := set("2", map[string]any{"on": true, "by": "Alex"}); code != 200 || out["on"] != true {
		t.Fatalf("turn PC output 2 on: %d %v", code, out)
	}
	var bits byte
	r.panel.Lock(func(p *fakepanel.Panel) { bits = p.PCOutputs })
	if bits != 0b0011 {
		t.Errorf("after turning 2 on: %08b", bits)
	}
	if code, _ := set("1", map[string]any{"on": false}); code != 200 {
		t.Errorf("turn PC output 1 off: %d", code)
	}
	if l := pc(); l[0].(map[string]any)["on"] != false || l[1].(map[string]any)["on"] != true {
		t.Errorf("after turning 1 off: %v", l)
	}
	for n, want := range map[string]int{"0": 404, "9": 404, "x": 404} {
		if code, _ := set(n, map[string]any{"on": true}); code != want {
			t.Errorf("PC output %s: %d", n, code)
		}
	}
	if code, _ := set("3", map[string]any{}); code != 400 {
		t.Errorf("no on: %d", code)
	}
	if n := sent(r, connect.CmdSetPCOutputs); n != 2 {
		t.Errorf("Set PC Outputs sent %d times", n)
	}
}

func TestPCOutputsNeedControl(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/outputs/pc/1", map[string]any{"on": true}, token); code != 403 {
		t.Errorf("with gateway.control off: %d", code)
	}
	if n := sent(r, connect.CmdSetPCOutputs); n != 0 {
		t.Errorf("Set PC Outputs sent %d times", n)
	}
	if _, out := r.get(t, "/v1/outputs"); out["pc_control"] != false || out["pc_outputs"].([]any)[0].(map[string]any)["on"] != false {
		t.Errorf("reading still works: %v %v", out["pc_control"], out["pc_outputs"])
	}
}

// Control timers: their state from live 0x394F (V6.06.02's address), what each drives, and switching one by hand
// with a UDL write to that byte alone, refused for a timer that arms an area.
func TestControlTimers(t *testing.T) {
	r := start(t, false, "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) {
		p.Live[0x394F] = 0b0010            // timer 2 on
		copy(p.Mem[0x11E0:], []byte{0, 5}) // digi output 5 follows control timer 1
		p.Mem[0x43EA] = 0b0001             // user 2 is locked by timer 1
		p.Mem[0x0E28] = 0b1000             // timer 4 arms area A
	})
	timers := func() []any {
		_, out := r.get(t, "/v1/outputs")
		if out["timers_error"] != nil {
			t.Fatalf("timers_error %v", out["timers_error"])
		}
		return out["control_timers"].([]any)
	}
	list := timers()
	t1, t2, t4 := list[0].(map[string]any), list[1].(map[string]any), list[3].(map[string]any)
	if len(list) != 4 || t1["on"] != false || t2["on"] != true || fmt.Sprint(t1["outputs"]) != "[7]" ||
		len(t1["locks_out"].([]any)) != 1 || t1["locks_out"].([]any)[0].(map[string]any)["number"] != 2.0 ||
		fmt.Sprint(t4["arms"]) != "[1]" {
		t.Fatalf("timers %v", list)
	}
	set := func(n string, body map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/timers/"+n, body, token)
	}
	if code, out := set("1", map[string]any{"on": true, "by": "Alex"}); code != 200 || out["on"] != true {
		t.Fatalf("turn timer 1 on: %d %v", code, out)
	}
	if code, out := set("4", map[string]any{"on": true}); code != 409 || out["code"] != "time_arming" {
		t.Errorf("timer 4 arms area A: %d %v", code, out)
	}
	if code, _ := set("2", map[string]any{"on": true}); code != 200 { // already on: nothing written
		t.Errorf("timer 2 again: %d", code)
	}
	if code, _ := set("5", map[string]any{"on": true}); code != 404 {
		t.Errorf("timer 5: %d", code)
	}
	var writes []fakepanel.LiveWrite
	r.panel.Lock(func(p *fakepanel.Panel) { writes = p.LiveWrites })
	if len(writes) != 1 || writes[0].Addr != 0x394F || fmt.Sprintf("% x", writes[0].Data) != "03" {
		t.Errorf("live writes %v", writes)
	}
	if l := timers(); l[0].(map[string]any)["on"] != true {
		t.Errorf("after turning timer 1 on: %v", l[0])
	}
}

// Timers are read where the panel's exact firmware keeps them, and switched only where that was
// confirmed on a panel: V6.06.03's address is known from its firmware alone, and nobody has looked
// at the Elite 48 on V6.06.02.
func TestControlTimersByFirmware(t *testing.T) {
	for _, tc := range []struct {
		id    string
		shown bool
	}{{"Elite 64     ENG->SW V6.06.03LS1", true}, {"Elite 48     ENG->SW V6.06.02LS1", false}, {"Elite 64     ENG->SW V6.05.01LS1", false}} {
		r := startPanel(t, func(p *fakepanel.Panel) {
			p.Identify(tc.id)
			p.Live[p.RAM(fakepanel.TimersRAM)] = 0b0010 // timer 2 on
		}, nil, false, "  control: true")
		_, out := r.get(t, "/v1/outputs")
		list, _ := out["control_timers"].([]any)
		if tc.shown && (out["timers_error"] != nil || len(list) != 4 || list[1].(map[string]any)["on"] != true || list[0].(map[string]any)["on"] != false) {
			t.Errorf("%s: %v, error %v", tc.id, list, out["timers_error"])
		}
		if !tc.shown && (out["timers_error"] == nil || len(list) != 0) {
			t.Errorf("%s: %v, want none", tc.id, list)
		}
		if code, out := r.call(t, "POST", "/v1/timers/1", map[string]any{"on": true}, token); code != 403 {
			t.Errorf("%s: switched a timer: %d %v", tc.id, code, out)
		}
		r.panel.Lock(func(p *fakepanel.Panel) {
			if len(p.LiveWrites) != 0 {
				t.Errorf("%s: live writes %v", tc.id, p.LiveWrites)
			}
		})
	}
}

func TestControlTimersNeedControl(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/timers/1", map[string]any{"on": true}, token); code != 403 {
		t.Errorf("with gateway.control off: %d", code)
	}
}

// Outputs are writable (2026-12-13), with a type picker per group; changing an output's group
// without a type that group knows is refused.
func TestOutputTypeWrites(t *testing.T) {
	r := start(t, true)
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Mem[0x11B4:], []byte{20, 2}) }) // panel output 2: Area, Entry/Exit Mode
	patch := func(n string, values map[string]any) (int, map[string]any) {
		return r.call(t, "PATCH", "/v1/config/outputs/"+n, map[string]any{"values": values, "by": "Alex"}, token)
	}
	if code, out := patch("2", map[string]any{"group": 6}); code != 400 || out["field"] != "pc_output" {
		t.Errorf("group alone: %d %v", code, out)
	}
	if code, out := patch("2", map[string]any{"group": 6, "pc_output": 1}); code != 200 {
		t.Fatalf("PC control 2: %d %v", code, out)
	}
	var rec []byte
	r.panel.Lock(func(p *fakepanel.Panel) { rec = bytes.Clone(p.Mem[0x11B4:0x11B6]) })
	if fmt.Sprintf("% x", rec) != "01 06" {
		t.Errorf("record % x", rec)
	}
	_, out := r.get(t, "/v1/config/outputs/2")
	if f := out["values"].(map[string]any)["function"]; f != "PC control 2" {
		t.Errorf("function %v", f)
	}
	if code, out := patch("2", map[string]any{"attributes": []any{2}}); code != 200 { // Inverted
		t.Errorf("attributes: %d %v", code, out)
	}
}
