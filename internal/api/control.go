package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/codeguard"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/haauth"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
)

// Arming and disarming from the app, behind gateway.control.
//
//	POST /v1/areas/{n}/arm     {"mode": "full"|"part1"|"part2"|"part3", "by": "<who>"}
//	POST /v1/areas/{n}/disarm  {"code": "1234", "by": "<who>"}
//
// Connect logs in with the UDL password, so its disarm takes no code: the service checks the
// code itself, against the panel's own user codes, so the app works like a keypad. Codes are read
// over UDL and kept only in the memory cache; they never leave the service and are never logged.
// A code is accepted when it belongs to a user other than the engineer (user 0) who may disarm
// ("Disarming" in user options 1), has the area, and isn't a duress code. Three wrong codes lock
// codes out for a while, longer each time (see guardedCode).

// CodeAge is how long the users' codes and options are served from the cache. The panel logging
// a code change, a programming session or a site data change clears it.
const CodeAge = 6 * time.Hour

var codeFormat = regexp.MustCompile(`^[0-9]{4,6}$`)

// areaNumber is {n} in the path, checked against the panel's areas.
func (s *Server) areaNumber(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > s.panel.AreaCount() {
		return 0, httpError{http.StatusNotFound, "no such area", nil}
	}
	return n, nil
}

func (s *Server) armArea(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Control {
		return httpError{http.StatusForbidden, "arming from the app is turned off (gateway.control)", nil}
	}
	n, err := s.areaNumber(r)
	if err != nil {
		return err
	}
	var body struct {
		Mode string `json:"mode"`
		By   string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Mode == "" {
		body.Mode = "full"
	}
	if _, ok := panel.ArmModes[body.Mode]; !ok {
		return httpError{http.StatusBadRequest, "mode must be full, part1, part2 or part3", nil}
	}
	by := who(r, body.By)
	release, err := s.actions.try(r.Context(), "setting an area", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return err
	}
	if st := flags.State(n); st != "disarmed" {
		return httpError{http.StatusConflict, "the area isn't unset", map[string]any{"code": CodeNotUnset, "state": st}}
	}
	if flags.Has(connect.FlagResetRequired, n) {
		return httpError{http.StatusConflict, "the area needs an engineer or anti-code reset at a keypad before it can be set",
			map[string]any{"code": CodeResetNeeded}}
	}
	blocking, exitRoute, forceOmit, err := s.openZones(ctx, n, body.Mode)
	if err != nil {
		return err
	}
	if len(blocking) > 0 {
		return httpError{http.StatusConflict, "zones are open that this arm would include",
			map[string]any{"code": CodeZonesOpen, "zones": blocking}}
	}
	s.panel.NoteCommand(panel.Sent{Action: panel.SentArm, Areas: panel.AreaBit(n), By: sender(r, body.By, "")})
	ok, err := s.panel.ArmArea(ctx, n, body.Mode, by)
	if err != nil {
		return err
	}
	if !ok {
		return httpError{http.StatusConflict, "the panel refused to set the area", map[string]any{"code": CodeRefused}}
	}
	s.log.Info("area set from the app", "area", n, "mode", body.Mode, "by", by)
	go s.primeCodes() // so a disarm later needn't wait on UDL
	out := map[string]any{"ok": true, "area": n, "mode": body.Mode, "exit_seconds": nil, "open_exit_route": exitRoute,
		"force_omit": forceOmit}
	if secs, err := s.exitSeconds(ctx, n); err == nil {
		out["exit_seconds"] = secs
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) disarmArea(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Control {
		return httpError{http.StatusForbidden, "disarming from the app is turned off (gateway.control)", nil}
	}
	n, err := s.areaNumber(r)
	if err != nil {
		return err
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
	by := who(r, body.By)
	if wait := s.codeWait(r); wait > 0 {
		return lockedOut(wait)
	}
	release, err := s.actions.try(r.Context(), "unsetting an area", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return err
	}
	if flags.State(n) == "disarmed" && !flags.Has(connect.FlagAlarm, n) {
		return httpError{http.StatusConflict, "the area is already unset", map[string]any{"code": CodeNotSet}}
	}
	user, err := s.guardedCode(r, "that code isn't accepted for this area", func() (codeUser, error) {
		return s.checkCode(ctx, body.Code, []int{n}, s.rules().Disarming, "disarm")
	}, func() { s.log.Warn("disarm from the app refused: code not accepted", "area", n, "by", by) })
	if err != nil {
		return err
	}
	s.panel.NoteCommand(panel.Sent{Action: panel.SentDisarm, Areas: panel.AreaBit(n), By: sender(r, body.By, user.name)})
	ok, err := s.panel.DisarmArea(ctx, n, user.name+" (app)")
	if err != nil {
		return err
	}
	if !ok {
		return httpError{http.StatusConflict, "the panel refused to unset the area", map[string]any{"code": CodeRefused}}
	}
	s.log.Info("area unset from the app", "area", n, "user", user.number, "user_name", user.name, "by", by)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n, "user": user.name})
	return nil
}

// openZone is a zone that's open (or in tamper) when an area is about to be set.
type openZone struct {
	Zone      int    `json:"zone"`
	Name      string `json:"name"`
	Condition string `json:"condition"`
}

// openZones lists the area's zones that aren't secure, split into those that would stop the arm,
// those on the exit route (entry/exit zones, and zones with the Access attribute), which can be
// open while leaving, and those with Force omit, which the panel omits if they're still open at
// the end of the exit time instead of failing the arm (INS176, zone attributes: F). Part arms
// leave out zones with that part's omit attribute. Only intruder zones count: 24-hour, fire and
// the like don't take part in arming. Omitted zones are skipped.
func (s *Server) openZones(ctx context.Context, area int, mode string) (blocking, exitRoute, forceOmit []openZone, err error) {
	details, states := s.panel.Zones()
	rules := s.rules()
	var candidates []int
	for z, d := range details {
		st, ok := states[z]
		if !ok || d.Areas&(1<<(area-1)) == 0 || st.Condition() == "secure" || st.Bypassed() {
			continue
		}
		switch {
		case rules.ExitRoute(d.Type):
			exitRoute = append(exitRoute, openZone{z, d.Name, st.Condition()})
		case rules.Detection(d.Type):
			candidates = append(candidates, z)
		}
	}
	slices.Sort(candidates)
	if len(candidates) > 0 {
		attrs, err := s.zoneAttributes(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, z := range candidates {
			d, st := details[z], states[z]
			a := attrs[z]
			oz := openZone{z, d.Name, st.Condition()}
			switch {
			case slices.Contains(a, 6) && st.Condition() == "active": // Access: may be open on the way out
				exitRoute = append(exitRoute, oz)
			case mode != "full" && slices.Contains(a, int(mode[4]-'0')+2): // Part n omit is attribute n+2
				continue
			case slices.Contains(a, 2): // Force omit: omitted at the end of the exit time if still open
				forceOmit = append(forceOmit, oz)
			default:
				blocking = append(blocking, oz)
			}
		}
	}
	byZone := func(a, b openZone) int { return a.Zone - b.Zone }
	slices.SortFunc(blocking, byZone)
	slices.SortFunc(exitRoute, byZone)
	slices.SortFunc(forceOmit, byZone)
	return blocking, exitRoute, forceOmit, nil
}

// zoneAttributes reads zone attributes 1 (verified) for every zone, by zone number.
func (s *Server) zoneAttributes(ctx context.Context) (map[int][]int, error) {
	m, err := s.memmap()
	if err != nil {
		return nil, err
	}
	res, ok := m.Resource("zones")
	if !ok {
		return nil, errors.New("the memory map has no zones")
	}
	f, ok := res.Field("attributes_1")
	if !ok {
		return nil, errors.New("the memory map has no zone attributes")
	}
	lo, hi := f.Span(res.Count)
	data, err := s.mem.Read(ctx, link.High, lo, hi-lo, CodeAge)
	if err != nil {
		return nil, err
	}
	out := map[int][]int{}
	for i := range res.Count {
		at := f.Addr(i) - lo
		v, _ := f.Decode(data[at : at+f.Size]).([]int)
		out[res.First+i] = v
	}
	return out, nil
}

// exitSeconds is the area's exit delay, from config (verified).
func (s *Server) exitSeconds(ctx context.Context, area int) (int, error) {
	m, err := s.memmap()
	if err != nil {
		return 0, err
	}
	res, ok := m.Resource("areas")
	if !ok {
		return 0, errors.New("no areas")
	}
	i, ok := res.Index(area)
	if !ok {
		return 0, errors.New("no such area")
	}
	f, ok := res.Field("exit_time")
	if !ok {
		return 0, errors.New("no exit time")
	}
	// System config 58: remote arming (Connect's, so the app's) is Timed (the area's exit delay)
	// or Instant. Instant still waits for the exit settle time: on the test panel ("Rem. Arm
	// Instant", exit settle 8 s) a full set from the app armed 9 s after Exit Started (2026-12-06).
	if cfg, ok := m.Resource("system_config"); ok {
		if rf, ok := cfg.Field("remote_arming"); ok {
			rb, err := s.mem.Read(ctx, link.Normal, rf.Addr(0), rf.Size, CacheAge)
			if err != nil {
				return 0, err
			}
			if v, _ := rf.Decode(rb).(int); v == 1 {
				timers, ok := m.Resource("system_timers")
				if !ok {
					return 0, nil
				}
				sf, ok := timers.Field("exit_settle")
				if !ok {
					return 0, nil
				}
				sb, err := s.mem.Read(ctx, link.Normal, sf.Addr(0), sf.Size, CacheAge)
				if err != nil {
					return 0, err
				}
				secs, _ := sf.Decode(sb).(int)
				return secs, nil
			}
		}
	}
	b, err := s.mem.Read(ctx, link.Normal, f.Addr(i), f.Size, CacheAge)
	if err != nil {
		return 0, err
	}
	secs, _ := f.Decode(b).(int)
	return secs, nil
}

// ----------------------------------------------------------------------------- codes

var errWrongCode = errors.New("code not accepted")

type codeUser struct {
	number int
	name   string
}

// usersTable reads the user fields the code check needs, for every user (cached up to CodeAge).
func (s *Server) usersTable(ctx context.Context, p link.Priority) (memmap.Resource, map[string][]byte, error) {
	m, err := s.memmap()
	if err != nil {
		return memmap.Resource{}, nil, err
	}
	res, ok := m.Resource("users")
	if !ok {
		return memmap.Resource{}, nil, errors.New("the memory map has no users")
	}
	tables := map[string][]byte{}
	r := memmap.RulesFor(m)
	for _, key := range slices.Compact(slices.Sorted(slices.Values([]string{"code", "name", "areas",
		r.Disarming.Field, r.Omitting.Field, r.SetupUsers.Field, r.Duress.Field}))) {
		f, ok := res.Field(key)
		if !ok {
			return memmap.Resource{}, nil, fmt.Errorf("the memory map's users have no %s", key)
		}
		lo, hi := f.Span(res.Count)
		data, err := s.mem.Read(ctx, p, lo, hi-lo, CodeAge)
		if err != nil {
			return memmap.Resource{}, nil, err
		}
		tables[key] = data
	}
	return res, tables, nil
}

// checkCode finds the user whose code this is, if they have the user option (memmap.Rules:
// Disarming to unset, Omitting to omit, Setup Users to set codes) and every one of the areas.
// Every user's code is compared, so the time taken doesn't say how far the search got. `what`
// names the action in the log.
func (s *Server) checkCode(ctx context.Context, code string, areas []int, need memmap.UserOption, what string) (codeUser, error) {
	duress := s.rules().Duress
	res, tables, err := s.usersTable(ctx, link.High)
	if err != nil {
		return codeUser{}, err
	}
	field := func(key string, i int) (memmap.Field, []byte) {
		f, _ := res.Field(key)
		lo, _ := f.Span(res.Count)
		at := f.Addr(i) - lo
		return f, tables[key][at : at+f.Size]
	}
	match := -1
	for i := range res.Count {
		_, raw := field("code", i)
		stored := memmap.CodeDigits(raw)
		if len(stored) >= 4 && subtle.ConstantTimeCompare([]byte(stored), []byte(code)) == 1 && match < 0 {
			match = i
		}
	}
	if match < 0 {
		return codeUser{}, errWrongCode
	}
	number := res.First + match
	has := func(key string, bit int) bool {
		f, raw := field(key, match)
		v, _ := f.Decode(raw).([]int)
		return slices.Contains(v, bit)
	}
	nf, nraw := field("name", match)
	name, _ := nf.Decode(nraw).(string)
	if name == "" {
		name = fmt.Sprintf("User %d", number)
	}
	switch {
	case number == 0:
		s.log.Warn(what + " from the app: the engineer code isn't accepted here")
		return codeUser{}, errWrongCode
	case !has(need.Field, need.Bit):
		s.log.Warn(what+" from the app: this user doesn't have the option", "user", number, "option", need.Field, "bit", need.Bit)
		return codeUser{}, errWrongCode
	case has(duress.Field, duress.Bit): // the app can't raise duress, so it doesn't use a duress code
		s.log.Warn(what+" from the app: a duress code was used", "user", number)
		return codeUser{}, errWrongCode
	}
	for _, area := range areas {
		if !has("areas", area) {
			s.log.Warn(what+" from the app: this user doesn't have the area", "user", number, "area", area)
			return codeUser{}, errWrongCode
		}
	}
	return codeUser{number, name}, nil
}

// primeCodes reads the users' codes into the cache in the background, so a disarm needn't wait
// on UDL (which the panel ignores for a minute after a keypad is used).
func (s *Server) primeCodes() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, _, err := s.usersTable(ctx, link.Low); err != nil {
		s.log.Debug("couldn't read the users ahead of a disarm", "err", err)
	}
}

// guardedCode checks a code through the Guard, which counts wrong ones and locks codes out after
// too many, one check at a time; and, for a signed-in person, through their own guard as well
// (userGuard), so a lockout someone earns isn't cleared by someone else's right code. check
// returns errWrongCode for a code that isn't accepted, and logWrong notes a refusal. The error is
// what to answer with.
func (s *Server) guardedCode(r *http.Request, refused string, check func() (codeUser, error), logWrong func()) (codeUser, error) {
	var user codeUser
	var service codeguard.Result
	errServiceLocked := errors.New("codes are locked out")
	// The service-wide check; run inside the person's guard, when there is one, so a wrong code
	// counts against both, and a lockout of everyone's doesn't count against the person.
	serviceCheck := func() (bool, error) {
		res, err := s.Guard.Check(func() (bool, error) {
			u, err := check()
			if errors.Is(err, errWrongCode) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			user = u
			return true, nil
		})
		if err != nil {
			return false, err
		}
		service = res
		if res.Locked && !res.Started {
			return false, errServiceLocked
		}
		return res.OK, nil
	}
	var own codeguard.Result
	var err error
	g, person := s.userGuard(r)
	if g != nil {
		own, err = g.Check(serviceCheck)
	} else {
		_, err = serviceCheck()
	}
	switch {
	case errors.Is(err, errServiceLocked):
		return codeUser{}, lockedOut(service.Wait)
	case err != nil:
		return codeUser{}, err
	case own.Locked && !own.Started:
		return codeUser{}, lockedOut(own.Wait)
	case service.OK:
		return user, nil
	}
	logWrong()
	left, started, wait := service.Left, service.Started, service.Wait
	if g != nil {
		left, wait = min(left, own.Left), max(wait, own.Wait)
		started = started || own.Started
		if own.Started && !service.Started {
			s.log.Warn("too many wrong codes from one person: their codes are locked out", "user", person.Name, "user_id", person.ID, "for", own.Wait.String())
			if s.OnLockout != nil {
				go s.OnLockout(codeguard.Lockout{Name: "app", User: person.Name, Count: own.Lockouts, For: own.Wait, Until: time.Now().Add(own.Wait)})
			}
		}
	}
	extra := map[string]any{"code": CodeWrongCode, "tries_left": left}
	if started {
		extra = map[string]any{"code": CodeLockedOut, "retry_after": seconds(wait)}
	}
	return codeUser{}, httpError{http.StatusForbidden, refused, extra}
}

// userGuard is the signed-in person's own code guard; nil when the gateway doesn't check
// sign-ins.
func (s *Server) userGuard(r *http.Request) (*codeguard.Guard, haauth.User) {
	u, ok := signedIn(r)
	if !ok || s.UserGuards == nil {
		return nil, u
	}
	return s.UserGuards.For(u.ID), u
}

// codeWait is how long codes are still refused for this request: everyone's, or the signed-in
// person's own (0: not locked out). A quick look for refusing early; guardedCode decides.
func (s *Server) codeWait(r *http.Request) time.Duration {
	wait := s.Guard.Wait()
	if g, _ := s.userGuard(r); g != nil {
		wait = max(wait, g.Wait())
	}
	return wait
}

// lockedOut is the answer while codes are locked out.
func lockedOut(wait time.Duration) error {
	return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
		map[string]any{"code": CodeLockedOut, "retry_after": seconds(wait)}}
}

// seconds rounds a wait up to whole seconds, at least 1.
func seconds(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}
