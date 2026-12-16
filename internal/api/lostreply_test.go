package api_test

import (
	"slices"
	"testing"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// A keypress whose reply is lost goes in once, not again with each resend: the panel acts on
// every copy, so a resent No would flip a System Config option back.
func TestKeypressWithLostReplyIsPressedOnce(t *testing.T) {
	for _, via := range []string{"connect", "udl"} {
		t.Run(via, func(t *testing.T) {
			r := start(t, false, "  keypad: true")
			r.panel.Lock(func(p *fakepanel.Panel) {
				p.LoseReplies = map[byte]int{connect.CmdKeyPress: 1, udl.Key: 1}
			})
			code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no", "via": via}, token)
			if code != 503 {
				t.Errorf("press with no reply: %d %v", code, body)
			}
			var pressed int
			r.panel.Lock(func(p *fakepanel.Panel) { pressed = len(p.Keys) + len(p.ConnectKeys) })
			if pressed != 1 {
				t.Errorf("No pressed %d times, want 1", pressed)
			}
		})
	}
}

// Chime with the keypress's reply lost: pressed once, and the area flag shows it went in.
func TestChimeWithLostReply(t *testing.T) {
	r := start(t, false, "  chime: true", "  control: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.LoseReplies = map[byte]int{connect.CmdKeyPress: 1} })
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 200 || out["changed"] != true {
		t.Errorf("chime on with the reply lost: %d %v", code, out)
	}
	if k := connectKeys(r); !slices.Equal(k, keys("chime")) {
		t.Errorf("keys % x, want Chime once", k)
	}
	var on byte
	r.panel.Lock(func(p *fakepanel.Panel) { on = p.Chime })
	if on&1 == 0 {
		t.Error("chime is off: pressed twice")
	}
}
