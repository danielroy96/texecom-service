package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Chime from the app (alarm roadmap 10).
//
//	GET  /v1/chime            {"mapped": true, "areas": {"1": true}}
//	POST /v1/areas/{n}/chime  {"on": true, "by": "<who>"}  (gateway.chime)
//
// The panel keeps chime on or off per area somewhere in live memory (the memory map's Chime,
// a bit per area). Until that's found, GET says "mapped": false and POST answers 501. Turning
// chime on or off presses the virtual keypad's Chime key, which needs no code and toggles chime
// for the keypad's chime areas, then reads the bit back. Only while every area is unset: keys
// are never pressed while the alarm is set.

// ChimeWait is how long the panel has to show the change after the Chime key.
var ChimeWait = 3 * time.Second

// chimeAddr is where live memory holds chime on/off, or 0 if it isn't known for this panel.
func (s *Server) chimeAddr() (int, error) {
	m, err := s.memmap()
	if err != nil {
		return 0, err
	}
	return m.Chime, nil
}

// readChime reads chime on/off for every area from live memory (not cached: it's a few bytes).
func (s *Server) readChime(ctx context.Context, addr int, p link.Priority) (map[int]bool, error) {
	n := s.panel.AreaCount()
	data, err := s.mem.ReadRaw(ctx, p, udl.Live, addr, (n+7)/8)
	if err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for a := 1; a <= n; a++ {
		out[a] = data[(a-1)/8]>>((a-1)%8)&1 == 1
	}
	return out, nil
}

func (s *Server) getChime(w http.ResponseWriter, r *http.Request) error {
	addr, err := s.chimeAddr()
	if err != nil {
		return err
	}
	if addr == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"mapped": false, "areas": nil, "chime": s.gw.Chime})
		return nil
	}
	areas, err := s.readChime(r.Context(), addr, link.Normal)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"mapped": true, "areas": jsonKeys(areas), "chime": s.gw.Chime})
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
	addr, err := s.chimeAddr()
	if err != nil {
		return err
	}
	if addr == 0 {
		return httpError{http.StatusNotImplemented, "where the panel keeps chime on or off isn't mapped yet (alarm roadmap 10)",
			map[string]any{"code": CodeNotMapped}}
	}
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	ctx := r.Context()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle {
		return httpError{http.StatusLocked, "chime is only changed from here while every area is unset", map[string]any{"code": CodeNotUnset}}
	}
	before, err := s.readChime(ctx, addr, link.High)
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
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't press Chime: " + err.Error(), nil}
	}
	for deadline := time.Now().Add(ChimeWait); ; {
		if now, err := s.readChime(ctx, addr, link.High); err == nil && now[n] == *body.On {
			s.log.Info("chime changed from the app", "area", n, "on", *body.On, "by", who(body.By))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n, "on": *body.On, "changed": true})
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	return httpError{http.StatusConflict, "Chime was pressed, but this area's chime didn't change: the virtual keypad may not be in its chime areas",
		map[string]any{"code": CodeNotConfirmed}}
}

// jsonKeys turns a map by number into one by string, as JSON objects need.
func jsonKeys[V any](m map[int]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[strconv.Itoa(k)] = v
	}
	return out
}
