package api_test

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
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
