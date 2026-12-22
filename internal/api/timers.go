package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Control timers switched by hand: Wintex's timer control, and the keypad's
// own timer toggles (firmware 0xD25C0).
//
// Control timers 1-4 turn on and off on their schedule (the control_timers settings); their state
// is a byte of the panel's RAM (memmap.LiveControl.Timers: bit n-1 = timer n). Outputs of the
// Control timer type follow it, users locked by a timer can't use their code while it's on, and a
// timer in an area's Time Arm Areas arms (or disarms) the area when it changes. GET /v1/outputs
// gives each timer's state and what it drives as "control_timers". Behind gateway.control:
//
//	POST /v1/timers/{n}  {"on": true, "by": "<who>"}
//
// writes the byte with that bit changed, over UDL, as Wintex does (the panel reports a UDL write to
// it as a timer change, firmware 0xEBB28), then reads it back. The timer runs on from there: its next
// scheduled change still happens. A timer that arms or disarms an area is refused: that's arming
// without a code. Where the byte is depends on the exact firmware, so on one where it wasn't
// confirmed on a panel every timer is refused (panelmem.WriteLive).

type controlTimer struct {
	Number int  `json:"number"`
	On     bool `json:"on"`
	// What it drives: the outputs of the Control timer n type, the areas it arms and disarms, and
	// the users whose codes it locks while on.
	Outputs  []int       `json:"outputs"`
	Arms     []int       `json:"arms"`
	Disarms  []int       `json:"disarms"`
	LocksOut []timerUser `json:"locks_out"`
}

type timerUser struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
}

// controlTimers reads the timers' state and what each drives. outputs are the outputs settings
// (nil if unread). A settings read that fails leaves its lists empty and is returned as cfgErr.
func (s *Server) controlTimers(ctx context.Context, m *memmap.Map, outputs map[int]map[string]any,
	read func(ctx context.Context, key string) (map[int]map[string]any, error)) (timers []controlTimer, cfgErr, err error) {
	live, ok := s.liveControl()
	if !ok {
		return nil, nil, errors.New("where a panel with this firmware keeps its timers' state isn't known")
	}
	b, err := s.mem.ReadRaw(ctx, link.Normal, udl.Live, live.Timers, 1)
	if err != nil {
		return nil, nil, err
	}
	res, _ := m.Resource("control_timers")
	timers = make([]controlTimer, res.Count)
	for i := range timers {
		timers[i] = controlTimer{Number: i + 1, On: b[0]>>i&1 == 1, Outputs: []int{}, Arms: []int{}, Disarms: []int{}, LocksOut: []timerUser{}}
	}
	for n, v := range outputs {
		if f, ok := v["function"].(string); ok {
			var t int
			if _, err := fmt.Sscanf(f, "Control timer %d", &t); err == nil && t >= 1 && t <= len(timers) {
				timers[t-1].Outputs = append(timers[t-1].Outputs, n)
			}
		}
	}
	areas, err := read(ctx, "areas")
	if err != nil {
		return timers, err, nil
	}
	for a := 1; a <= s.panel.AreaCount(); a++ {
		for _, t := range ints(areas[a]["time_arm"]) {
			if t >= 1 && t <= len(timers) {
				timers[t-1].Arms = append(timers[t-1].Arms, a)
			}
		}
		for _, t := range ints(areas[a]["time_disarm"]) {
			if t >= 1 && t <= len(timers) {
				timers[t-1].Disarms = append(timers[t-1].Disarms, a)
			}
		}
	}
	users, err := read(ctx, "users")
	if err != nil {
		return timers, err, nil
	}
	for u, v := range users {
		for _, t := range ints(v["time_lock"]) {
			if t >= 1 && t <= len(timers) {
				name, _ := v["name"].(string)
				timers[t-1].LocksOut = append(timers[t-1].LocksOut, timerUser{u, name})
			}
		}
	}
	for i := range timers {
		slices.Sort(timers[i].Outputs)
		slices.SortFunc(timers[i].LocksOut, func(a, b timerUser) int { return a.Number - b.Number })
	}
	return timers, nil, nil
}

// ints are a decoded Bitmask's option values.
func ints(v any) []int {
	out, _ := v.([]int)
	return out
}

func (s *Server) setTimer(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Control {
		return httpError{http.StatusForbidden, "switching timers from the app is turned off (gateway.control)", nil}
	}
	m, err := s.memmap()
	if err != nil {
		return err
	}
	res, ok := m.Resource("control_timers")
	n, err := strconv.Atoi(r.PathValue("n"))
	if !ok || err != nil || n < 1 || n > res.Count {
		return httpError{http.StatusNotFound, "no such control timer", nil}
	}
	live, known := s.liveControl()
	if !known || !live.Confirmed {
		return httpError{http.StatusForbidden, "timers can't be switched from the app on this panel: where its firmware keeps them hasn't been checked. Switch it at a keypad", nil}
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
	on, by := *body.On, who(r, body.By)
	release, err := s.actions.try(r.Context(), "changing a timer", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()

	timers, cfgErr, err := s.controlTimers(ctx, m, nil, s.configItems)
	if err == nil {
		err = cfgErr // without the areas, whether it arms one can't be checked
	}
	if err != nil {
		return err
	}
	t := timers[n-1]
	if len(t.Arms) > 0 || len(t.Disarms) > 0 {
		return httpError{http.StatusConflict, "this timer arms or disarms areas; switch it at a keypad",
			map[string]any{"code": CodeTimeArming, "arms": t.Arms, "disarms": t.Disarms}}
	}
	cur, err := s.mem.ReadRaw(ctx, link.High, udl.Live, live.Timers, 1)
	if err != nil {
		return err
	}
	want := cur[0] &^ (1 << (n - 1))
	if on {
		want |= 1 << (n - 1)
	}
	if want != cur[0] {
		if err := s.writeLive(ctx, live.Timers, want); err != nil {
			return httpError{http.StatusServiceUnavailable, "couldn't write to the panel: " + err.Error(), nil}
		}
		got, err := s.mem.ReadRaw(ctx, link.High, udl.Live, live.Timers, 1)
		if err != nil || got[0]>>(n-1)&1 == 1 != on {
			s.log.Warn("timer from the app: the panel didn't confirm it", "timer", n, "on", on, "by", by, "err", err)
			return httpError{http.StatusConflict, "the panel took the write, but didn't show the timer changed",
				map[string]any{"code": CodeNotConfirmed}}
		}
	}
	s.log.Info("control timer switched from the app", "timer", n, "on", on, "by", by, "changed", want != cur[0])
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "number": n, "on": on, "locks_out": t.LocksOut, "outputs": t.Outputs})
	return nil
}
