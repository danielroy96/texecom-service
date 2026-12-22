package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Chime from the app.
//
//	GET  /v1/chime            {"mapped": true, "areas": {"1": true}}
//	POST /v1/areas/{n}/chime  {"on": true, "by": "<who>"}  (gateway.chime)
//
// Chime on or off is Connect area flag 39, Chime Enabled (RAM 0x15BE; found in the firmware,
// docs/memory-map.md). GET reads it as every state that's only shown is read (livestate.go);
// changing it checks it with Connect's area flags, as the panel ignores new UDL logins for about a
// minute after a keypress, and turning chime on or off is one. Turning it on or off
// presses the virtual keypad's Chime key, which needs no code and toggles chime for the keypad's
// chime areas, then reads the flag back. Only while every area is unset: keys are never pressed
// while the alarm is set. ("mapped" stays in the reply for older apps; it's always true now.)

// ChimeWait is how long the panel has to show the change after the Chime key.
var ChimeWait = 3 * time.Second

// readChime reads chime on/off for every area over Connect, for changing it.
func (s *Server) readChime(ctx context.Context) (map[int]bool, error) {
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return nil, err
	}
	return s.chimeOf(flags), nil
}

// chimeOf is chime on/off for every area, from the area flags.
func (s *Server) chimeOf(flags connect.AreaFlags) map[int]bool {
	out := map[int]bool{}
	for a := 1; a <= s.panel.AreaCount(); a++ {
		out[a] = flags.Has(connect.FlagChimeEnabled, a)
	}
	return out
}

func (s *Server) getChime(w http.ResponseWriter, r *http.Request) error {
	flags, err := s.areaFlagsShown(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"mapped": true, "areas": jsonKeys(s.chimeOf(flags)), "chime": s.gw.Chime})
	return nil
}

func (s *Server) setChime(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Chime {
		return httpError{http.StatusForbidden, "chime from the app is turned off (gateway.chime)", nil}
	}
	n, err := s.areaNumber(r)
	if err != nil {
		return err
	}
	var body struct {
		On *bool  `json:"on"`
		By string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.On == nil {
		return httpError{http.StatusBadRequest, `say "on": true or false`, nil}
	}
	release, err := s.actions.try(r.Context(), "changing chime", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle {
		return httpError{http.StatusLocked, "chime is only changed from here while every area is unset", map[string]any{"code": CodeNotUnset}}
	}
	before, err := s.readChime(ctx)
	if err != nil {
		return err
	}
	if before[n] == *body.On {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n, "on": *body.On, "changed": false})
		return nil
	}
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = s.pressKeys(kctx, []byte{Keys["chime"]}, nil)
	cancel()
	// No reply: the press was sent once and may have gone in (link sends keypresses once), so the
	// area flag says whether it did.
	if err != nil && !errors.Is(err, link.ErrTimeout) {
		return httpError{http.StatusServiceUnavailable, "couldn't press Chime: " + err.Error(), nil}
	}
	for deadline := time.Now().Add(ChimeWait); ; {
		if now, err := s.readChime(ctx); err == nil && now[n] == *body.On {
			s.log.Info("chime changed from the app", "area", n, "on", *body.On, "by", who(r, body.By))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n, "on": *body.On, "changed": true})
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	msg := "Chime was pressed, but this area's chime didn't change: the virtual keypad may not be in its chime areas"
	if err != nil {
		msg = "Chime was pressed but the panel didn't answer, and this area's chime didn't change"
	}
	return httpError{http.StatusConflict, msg, map[string]any{"code": CodeNotConfirmed}}
}

// jsonKeys turns a map by number into one by string, as JSON objects need.
func jsonKeys[V any](m map[int]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[strconv.Itoa(k)] = v
	}
	return out
}
