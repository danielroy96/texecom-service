package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/display"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Keypad messages (alarm roadmap 14), behind gateway.keypad.
//
//	POST /v1/keypad/message  {"text": "Window latch\nUse back door", "by": "<who>"}
//	POST /v1/keypad/message  {"clear": true}
//
// Sent with Connect's Set LCD Display (14): exactly 32 characters, the two 16-character lines, as
// Get LCD Display returns them (the firmware NAKs any other length). From the firmware: the
// handler (0xF9484) copies them to the panel message, RAM 0x101A, which Wintex's message and an
// SMS (0xD5CA2) also write. Each keypad's idle screen (0xCB69E) shows it in place of the banner,
// time and date while its first byte isn't zero and the keypad's areas are unset or fully set
// (part set shows the part arm banner). There's no timeout: it stays until someone enters a code
// at a keypad (0xC08C6 clears it) or it's replaced. Clearing sends 32 zero bytes. A new message
// only while every area is unset, so it never hides an exit or entry countdown; clearing any time.

// MessageLine is a keypad line's width.
const MessageLine = 16

// messageLines splits a message into the keypad's two lines: on a newline, or after 16
// characters. Only printable ASCII: the keypad's font has nothing else we know of.
func messageLines(text string) ([2]string, error) {
	var out [2]string
	for _, c := range text {
		if c != '\n' && (c < 0x20 || c > 0x7E) {
			return out, fmt.Errorf("the keypad can't show %q: letters, digits, spaces and plain punctuation only", c)
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 1 && len(lines[0]) > MessageLine {
		lines = []string{lines[0][:MessageLine], lines[0][MessageLine:]}
	}
	if len(lines) > 2 {
		return out, fmt.Errorf("the keypad shows two lines")
	}
	for i, l := range lines {
		if len(l) > MessageLine {
			return out, fmt.Errorf("a line is at most %d characters", MessageLine)
		}
		out[i] = l
	}
	if strings.TrimSpace(out[0]+out[1]) == "" {
		return out, fmt.Errorf("the message is empty")
	}
	return out, nil
}

func (s *Server) keypadMessage(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Keypad {
		return httpError{http.StatusForbidden, "keypad messages are turned off (gateway.keypad)", nil}
	}
	var body struct {
		Text  string `json:"text"`
		Clear bool   `json:"clear"`
		By    string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	var lines [2]string
	payload := make([]byte, 32) // all zero: clears the message
	if !body.Clear {
		var err error
		if lines, err = messageLines(body.Text); err != nil {
			return httpError{http.StatusBadRequest, err.Error(), nil}
		}
		payload = []byte(fmt.Sprintf("%-16s%-16s", lines[0], lines[1]))
	} else if body.Text != "" {
		return httpError{http.StatusBadRequest, "clear or text, not both", nil}
	}
	release, err := s.actions.try(r.Context(), "showing a message", 0)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle && !body.Clear { // clearing only ever brings back the usual screen
		return httpError{http.StatusLocked, "messages only go to the keypad while every area is unset", map[string]any{"code": CodeNotUnset}}
	}
	l := s.link()
	if l == nil {
		return display.ErrNoSession
	}
	acked, err := l.Acked(ctx, link.High, connect.CmdSetLCDDisplay, payload)
	if err != nil {
		return err
	}
	if !acked {
		return httpError{http.StatusConflict, "the panel refused the message", map[string]any{"code": CodeRefused}}
	}
	out := map[string]any{"ok": true, "sent": lines, "screen": nil}
	if body.Clear {
		s.log.Info("keypad message cleared", "by", who(body.By))
		out["sent"] = nil
	} else {
		s.log.Info("keypad message shown", "text", string(payload), "by", who(body.By))
	}
	if s.display != nil {
		s.display.Poke()
		if screen, err := s.display.Read(ctx); err == nil {
			out["screen"] = screen
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
