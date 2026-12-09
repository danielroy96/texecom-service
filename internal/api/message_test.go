package api_test

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Keypad messages with Connect's Set LCD Display.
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
