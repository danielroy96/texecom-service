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
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
)

// Arming and disarming from the app (alarm roadmap 08), behind gateway.control.
//
//	POST /v1/areas/{n}/arm     {"mode": "full"|"part1"|"part2"|"part3", "by": "<who>"}
//	POST /v1/areas/{n}/disarm  {"code": "1234", "by": "<who>"}
//
// Connect logs in with the UDL password, so its disarm takes no code: the service checks the
// code itself, against the panel's own user codes, so the app works like a keypad. Codes are read
// over UDL and kept only in the memory cache; they never leave the service and are never logged.
// A code is accepted when it belongs to a user other than the engineer (user 0) who may disarm
// ("Disarming" in user options 1), has the area, and isn't a duress code. Three wrong codes lock
// disarming out for a while, as a keypad would.

// CodeAge is how long the users' codes and options are served from the cache. The panel logging
// a code change, a programming session or a site data change clears it.
const CodeAge = 6 * time.Hour

// Wrong codes: after WrongCodes in a row, disarming is refused for Lockout.
const (
	WrongCodes = 3
	Lockout    = 90 * time.Second
)

var codeFormat = regexp.MustCompile(`^[0-9]{4,6}$`)

type codeGuard struct {
	mu          sync.Mutex
	wrong       int
	lockedUntil time.Time
}

// areaNumber is {n} in the path, checked against the panel's areas.
func (s *Server) areaNumber(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > s.panel.AreaCount() {
		return 0, httpError{http.StatusNotFound, "no such area", nil}
	}
	return n, nil
}

func (s *Server) armArea(w http.ResponseWriter, r *http.Request) error {
	if !s.control {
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
	by := who(body.By)
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	ctx := r.Context()
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return err
	}
	if st := flags.State(n); st != "disarmed" {
		return httpError{http.StatusConflict, "the area isn't unset", map[string]any{"code": "not_unset", "state": st}}
	}
	if flags.Has(connect.FlagResetRequired, n) {
		return httpError{http.StatusConflict, "the area needs a reset after an alarm before it can be set",
			map[string]any{"code": "reset_required"}}
	}
	blocking, exitRoute, err := s.openZones(ctx, n, body.Mode)
	if err != nil {
		return err
	}
	if len(blocking) > 0 {
		return httpError{http.StatusConflict, "zones are open that this arm would include",
			map[string]any{"code": "zones_open", "zones": blocking}}
	}
	ok, err := s.panel.ArmArea(ctx, n, body.Mode, by)
	if err != nil {
		return err
	}
	if !ok {
		return httpError{http.StatusConflict, "the panel refused to set the area", map[string]any{"code": "refused"}}
	}
	s.log.Info("area set from the app", "area", n, "mode", body.Mode, "by", by)
	go s.primeCodes() // so a disarm later needn't wait on UDL
	out := map[string]any{"ok": true, "area": n, "mode": body.Mode, "exit_seconds": nil, "open_exit_route": exitRoute}
	if secs, err := s.exitSeconds(ctx, n); err == nil {
		out["exit_seconds"] = secs
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) disarmArea(w http.ResponseWriter, r *http.Request) error {
	if !s.control {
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
	by := who(body.By)
	if wait := s.guard.wait(); wait > 0 {
		return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
			map[string]any{"code": "locked_out", "retry_after": int(wait.Seconds() + 0.999)}}
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	ctx := r.Context()
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return err
	}
	if flags.State(n) == "disarmed" && !flags.Has(connect.FlagAlarm, n) {
		return httpError{http.StatusConflict, "the area is already unset", map[string]any{"code": "not_set"}}
	}
	user, err := s.checkCode(ctx, body.Code, []int{n}, optionDisarming, "disarm")
	if errors.Is(err, errWrongCode) {
		left := s.guard.wrongCode()
		s.log.Warn("disarm from the app refused: code not accepted", "area", n, "by", by)
		extra := map[string]any{"code": "wrong_code"}
		if left == 0 {
			extra = map[string]any{"code": "locked_out", "retry_after": int(Lockout.Seconds())}
		}
		return httpError{http.StatusForbidden, "that code isn't accepted for this area", extra}
	}
	if err != nil {
		return err
	}
	s.guard.reset()
	ok, err := s.panel.DisarmArea(ctx, n, user.name+" (app)")
	if err != nil {
		return err
	}
	if !ok {
		return httpError{http.StatusConflict, "the panel refused to unset the area", map[string]any{"code": "refused"}}
	}
	s.log.Info("area unset from the app", "area", n, "user", user.number, "user_name", user.name, "by", by)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n, "user": user.name})
	return nil
}

// who is the name the app passes (its signed-in Home Assistant user), tidied for the log.
func who(by string) string {
	if len(by) > 64 {
		by = by[:64]
	}
	if by == "" {
		return "the app"
	}
	return by
}

// openZone is a zone that's open (or in tamper) when an area is about to be set.
type openZone struct {
	Zone      int    `json:"zone"`
	Name      string `json:"name"`
	Condition string `json:"condition"`
}

// openZones lists the area's zones that aren't secure, split into those that would stop the arm
// and those on the exit route (entry/exit zones, and zones with the Access attribute), which can
// be open while leaving. Part arms leave out zones with that part's omit attribute. Only intruder
// zones count: 24-hour, fire and the like don't take part in arming. Omitted zones are skipped.
func (s *Server) openZones(ctx context.Context, area int, mode string) (blocking, exitRoute []openZone, err error) {
	details, states := s.panel.Zones()
	var candidates []int
	for z, d := range details {
		st, ok := states[z]
		if !ok || d.Areas&(1<<(area-1)) == 0 || st.Condition() == "secure" || st.Bypassed() {
			continue
		}
		switch d.Type {
		case 1, 2: // entry/exit
			exitRoute = append(exitRoute, openZone{z, d.Name, st.Condition()})
		case 3, 4: // interior, perimeter
			candidates = append(candidates, z)
		}
	}
	slices.Sort(candidates)
	if len(candidates) > 0 {
		attrs, err := s.zoneAttributes(ctx)
		if err != nil {
			return nil, nil, err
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
			default:
				blocking = append(blocking, oz)
			}
		}
	}
	byZone := func(a, b openZone) int { return a.Zone - b.Zone }
	slices.SortFunc(blocking, byZone)
	slices.SortFunc(exitRoute, byZone)
	return blocking, exitRoute, nil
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
	// or Instant. Instant still waits for the exit settle time: on the lab panel ("Rem. Arm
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

// codeDigits decodes a stored user code: a digit a nibble (0xA read as 0, as Wintex numbers the 0
// key, in case the panel stores it that way), with filler nibbles (over 0xA) trimmed from either
// end. Unprogrammed codes are FF EE DD. 4-digit codes have been seen left-aligned (12 34 DD); a
// 5-digit code set at the keypad on 2026-12-06 wasn't, so the digits may be right-aligned behind
// leading filler instead, which this reads too. Filler between digits isn't a code: "".
func codeDigits(b []byte) string {
	nibs := make([]byte, 0, 2*len(b))
	for _, c := range b {
		nibs = append(nibs, c>>4, c&0x0F)
	}
	lo, hi := 0, len(nibs)
	for lo < hi && nibs[lo] > 0xA {
		lo++
	}
	for hi > lo && nibs[hi-1] > 0xA {
		hi--
	}
	out := make([]byte, 0, hi-lo)
	for _, n := range nibs[lo:hi] {
		switch {
		case n <= 9:
			out = append(out, '0'+n)
		case n == 0xA:
			out = append(out, '0')
		default:
			return ""
		}
	}
	return string(out)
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
	for _, key := range []string{"code", "name", "areas", "options_1", "options_2", "config"} {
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

// User options 1 bits the code check asks for.
const (
	optionDisarming = 2
	optionOmitting  = 3
)

// User config bits: System Tests (the user menu's System Tests and Walk Test), and Setup Users
// (adding users and setting their codes).
const (
	configSystemTests = 4
	configSetupUsers  = 5
)

// checkCode finds the user whose code this is, if they have the option in user options 1
// (Disarming to unset, Omitting to omit) and every one of the areas. `what` names the action in
// the log.
func (s *Server) checkCode(ctx context.Context, code string, areas []int, option int, what string) (codeUser, error) {
	return s.checkCodeFor(ctx, code, areas, "options_1", option, what)
}

// checkCodeFor finds the user whose code this is, if their `table` (options_1, config) has the
// bit and they have every one of the areas. Every user's code is compared, so the time taken
// doesn't say how far the search got.
func (s *Server) checkCodeFor(ctx context.Context, code string, areas []int, table string, option int, what string) (codeUser, error) {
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
		stored := codeDigits(raw)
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
	case !has(table, option):
		s.log.Warn(what+" from the app: this user doesn't have the option", "user", number, "option", option)
		return codeUser{}, errWrongCode
	case has("options_2", 7): // Duress code: the app can't raise duress, so it doesn't use one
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

func (g *codeGuard) wait() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Until(g.lockedUntil)
}

// wrongCode counts a wrong code and returns how many tries are left before the lockout.
func (g *codeGuard) wrongCode() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wrong++
	if g.wrong >= WrongCodes {
		g.wrong, g.lockedUntil = 0, time.Now().Add(Lockout)
		return 0
	}
	return WrongCodes - g.wrong
}

func (g *codeGuard) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wrong = 0
}
