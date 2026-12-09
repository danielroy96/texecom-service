package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Omitting and reinstating zones from the app (alarm roadmap 09), behind gateway.control.
//
//	POST /v1/zones/{n}/omit       {"code": "1234", "by": "<who>"}
//	POST /v1/zones/{n}/reinstate  {"code": "1234", "by": "<who>"}
//
// The service sends Connect's Bypass Zone (4) or Unbypass Zone (5), found in the panel firmware
// (docs/connect-protocol.md). It used to press the virtual keypad's keys instead. Before
// anything is sent it checks what the keypad would: the zone has the Omittable attribute, its
// areas are unset (the firmware's handler doesn't check this), and the code is a panel user's
// with Omitting and the zone's areas. The panel ACKs Bypass Zone whether or not it omitted the
// zone, so afterwards the service reads the zone's state back: only the panel saying it's omitted
// counts.

// OmitWait is how long the panel has to report the zone omitted (or reinstated) after the command.
var OmitWait = 5 * time.Second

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

		cmd := byte(connect.CmdBypassZone)
		if !omit {
			cmd = connect.CmdUnbypassZone
		}
		acked, err := s.panel.ZoneCommand(ctx, cmd, z)
		if err != nil {
			return httpError{http.StatusServiceUnavailable, "couldn't send the command: " + err.Error(), nil}
		}
		if !acked {
			s.log.Warn(verb+" from the app: the panel refused it", "zone", z, "by", by)
			return httpError{http.StatusConflict, "the panel refused to " + verb + " the zone", map[string]any{"code": "refused"}}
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
			states := map[int]string{}
			if f, err := s.panel.AreaFlagsNow(context.WithoutCancel(ctx), link.High); err == nil {
				for _, a := range areas {
					states[a] = f.State(a)
				}
			}
			s.log.Warn(verb+" from the app: the panel didn't confirm it", "zone", z, "areas", states, "by", by)
			return httpError{http.StatusConflict, fmt.Sprintf("the panel took the command, but didn't report the zone %s", map[bool]string{true: "omitted", false: "reinstated"}[omit]),
				map[string]any{"code": "not_confirmed", "areas": states}}
		}
		s.log.Info(map[bool]string{true: "zone omitted from the app", false: "zone reinstated from the app"}[omit], "zone", z, "user", user.number, "user_name", user.name, "by", by)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "zone": z, "omitted": omit, "user": user.name})
		return nil
	}
}
