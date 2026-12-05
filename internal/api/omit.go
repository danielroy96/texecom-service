package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
)

// Omitting and reinstating zones from the app (alarm roadmap 09), behind gateway.control.
//
//	POST /v1/zones/{n}/omit       {"code": "1234", "by": "<who>"}
//	POST /v1/zones/{n}/reinstate  {"code": "1234", "by": "<who>"}
//
// No Connect command for omitting is known (alarm roadmap 20), so the service does it at the
// virtual keypad, as a user would: their code, Omit, the zone number, Yes. Before any key is
// pressed it checks everything it can: the zone has the Omittable attribute, its areas are unset,
// and the code is a panel user's with Omitting and the zone's areas (so a wrong code never reaches
// the keypad, where wrong digits count towards a code tamper). Afterwards it reads the zone's state
// back: only the panel saying it's omitted counts. If it doesn't, No is pressed to leave any menu,
// and the areas' states are reported, in case the keys did something else. The sequence is still
// to be checked on the real panel.

// OmitWait is how long the panel has to report the zone omitted (or reinstated) after the keys.
var OmitWait = 5 * time.Second

// zoneDigits is how many digits the keypad takes for a zone number: 2 up to 99 zones, else 3.
func zoneDigits(zones int) int { return max(2, len(strconv.Itoa(zones))) }

// codeKeys are the key codes for a run of digits.
func codeKeys(digits string) []byte {
	out := make([]byte, 0, len(digits))
	for _, d := range digits {
		out = append(out, Keys[string(d)])
	}
	return out
}

func (s *Server) omitZone(omit bool) func(http.ResponseWriter, *http.Request) error {
	verb := map[bool]string{true: "omit", false: "reinstate"}[omit]
	return func(w http.ResponseWriter, r *http.Request) error {
		if !s.control {
			return httpError{http.StatusForbidden, "omitting from the app is turned off (gateway.control)", nil}
		}
		z, err := strconv.Atoi(r.PathValue("n"))
		if err != nil {
			return httpError{http.StatusNotFound, "no such zone", nil}
		}
		details, _ := s.panel.Zones()
		d, ok := details[z]
		if !ok {
			return httpError{http.StatusNotFound, "no such zone in use", nil}
		}
		var body struct {
			Code string `json:"code"`
			By   string `json:"by"`
		}
		if err := readJSON(r, &body); err != nil {
			return err
		}
		if !codeFormat.MatchString(body.Code) {
			return httpError{http.StatusBadRequest, "a code is 4 to 6 digits", nil}
		}
		by := who(body.By)
		if wait := s.guard.wait(); wait > 0 {
			return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
				map[string]any{"code": "locked_out", "retry_after": int(wait.Seconds() + 0.999)}}
		}
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		ctx := r.Context()

		var areas []int
		for a := 1; a <= s.panel.AreaCount(); a++ {
			if d.Areas&(1<<(a-1)) != 0 {
				areas = append(areas, a)
			}
		}
		if len(areas) == 0 {
			return httpError{http.StatusConflict, "the zone isn't in any area", map[string]any{"code": "no_area"}}
		}
		flags, err := s.panel.AreaFlagsNow(ctx, link.High)
		if err != nil {
			return err
		}
		for _, a := range areas {
			if st := flags.State(a); st != "disarmed" {
				return httpError{http.StatusConflict, "the zone's area isn't unset",
					map[string]any{"code": "not_unset", "area": a, "state": st}}
			}
		}
		attrs, err := s.zoneAttributes(ctx)
		if err != nil {
			return err
		}
		if !slices.Contains(attrs[z], 1) { // Omittable
			return httpError{http.StatusConflict, "the zone can't be omitted (it hasn't the Omittable attribute)",
				map[string]any{"code": "not_omittable"}}
		}
		st, err := s.panel.ZoneStateNow(ctx, z)
		if err != nil {
			return err
		}
		if omit && st.Bypassed() {
			return httpError{http.StatusConflict, "the zone is already omitted", map[string]any{"code": "already_omitted"}}
		}
		if !omit && !st.Bypassed() {
			return httpError{http.StatusConflict, "the zone isn't omitted", map[string]any{"code": "not_omitted"}}
		}
		user, err := s.checkCode(ctx, body.Code, areas, optionOmitting, verb)
		if errors.Is(err, errWrongCode) {
			left := s.guard.wrongCode()
			s.log.Warn(verb+" from the app refused: code not accepted", "zone", z, "by", by)
			extra := map[string]any{"code": "wrong_code"}
			if left == 0 {
				extra = map[string]any{"code": "locked_out", "retry_after": int(Lockout.Seconds())}
			}
			return httpError{http.StatusForbidden, "that code can't omit this zone", extra}
		}
		if err != nil {
			return err
		}
		s.guard.reset()

		info, _ := s.panel.Info()
		keys := codeKeys(body.Code)
		keys = append(keys, Keys["omit"])
		keys = append(keys, codeKeys(fmt.Sprintf("%0*d", zoneDigits(info.Zones), z))...)
		keys = append(keys, Keys["yes"])
		kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err = s.pressKeys(kctx, keys, nil)
		cancel()
		if err != nil {
			s.leaveMenu()
			return httpError{http.StatusServiceUnavailable, "couldn't press the keys: " + err.Error(), nil}
		}
		done := false
		for deadline := time.Now().Add(OmitWait); ; {
			if st, err = s.panel.ZoneStateNow(ctx, z); err == nil && st.Bypassed() == omit {
				done = true
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if !done {
			s.leaveMenu()
			states := map[int]string{}
			if f, err := s.panel.AreaFlagsNow(context.WithoutCancel(ctx), link.High); err == nil {
				for _, a := range areas {
					states[a] = f.State(a)
				}
			}
			s.log.Warn(verb+" from the app: the panel didn't confirm it", "zone", z, "areas", states, "by", by)
			return httpError{http.StatusConflict, fmt.Sprintf("the keys were pressed, but the panel didn't report the zone %sed", verb),
				map[string]any{"code": "not_confirmed", "areas": states}}
		}
		s.log.Info("zone "+verb+"ed from the app", "zone", z, "user", user.number, "user_name", user.name, "by", by)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "zone": z, "omitted": omit, "user": user.name})
		return nil
	}
}

// leaveMenu presses No twice, to leave whatever menu a sequence that didn't work left the virtual
// keypad in. No does nothing at the idle screen.
func (s *Server) leaveMenu() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.pressKeys(ctx, []byte{Keys["no"], Keys["no"]}, nil); err != nil {
		s.log.Warn("couldn't press No to leave the keypad's menu", "err", err)
	}
}
