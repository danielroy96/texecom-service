package api

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
)

// Setting a user's code from the app (alarm roadmap 18), behind gateway.codes and gateway.writes.
//
//	POST /v1/users/{n}/code  {"code": "123456", "authority": "1234", "by": "<who>"}
//
// Write only: the code goes to the panel and is never read back out, returned, logged or kept.
// "code": "" clears it (the panel's unprogrammed filler), so the user can no longer use a code.
//
// As at the keypad, it takes the code of a panel user with Setup Users (user config) who has
// every one of the target user's areas. The engineer (user 0) and master (user 1) codes are only
// changed at the keypad. A new code is refused if it matches another user's, or if either is the
// start of the other (with Auto 'Yes', the shorter one would be taken before the longer one was
// finished). The write is journalled as "code changed for user n" with no bytes, and can't be
// undone. When the panel already holds the code, nothing is written and "changed" is false.
// Codes are laid out as memmap.EncodeCode says (checked against codes set at the keypad).

var codeOrEmpty = regexp.MustCompile(`^([0-9]{4,6})?$`)

// codeLayout describes stored code bytes without their digits, nibble by nibble in byte order: d
// for a digit 0-9, and the hex of anything else (the filler D, E, F). "ddddDD" is a 4-digit code,
// "ddddDd" a 5-digit one (memmap.CodeDigits).
func codeLayout(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		for _, nib := range []byte{c >> 4, c & 0x0F} {
			if nib <= 9 {
				sb.WriteByte('d')
			} else {
				sb.WriteString(strings.ToUpper(strconv.FormatInt(int64(nib), 16)))
			}
		}
	}
	return sb.String()
}

// codesClash reports whether two codes can't both be used: the same, or one the start of the other.
func codesClash(a, b string) bool {
	if len(a) < 4 || len(b) < 4 {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b[:len(a)])) == 1
}

func (s *Server) setUserCode(w http.ResponseWriter, r *http.Request) error {
	if !s.codes || !s.writes {
		return httpError{http.StatusForbidden, "setting codes from the app is turned off (gateway.codes and gateway.writes)", nil}
	}
	m, err := s.memmap()
	if err != nil {
		return err
	}
	res, ok := m.Resource("users")
	if !ok {
		return httpError{http.StatusNotImplemented, "the memory map has no users", nil}
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	i, inRange := res.Index(n)
	if err != nil || !inRange {
		return httpError{http.StatusNotFound, "no such user", nil}
	}
	if n <= 1 {
		return httpError{http.StatusForbidden, "the engineer and master codes are only changed at the keypad",
			map[string]any{"code": "protected_user"}}
	}
	var body struct {
		Code      *string `json:"code"`
		Authority string  `json:"authority"`
		By        string  `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Code == nil || !codeOrEmpty.MatchString(*body.Code) {
		return httpError{http.StatusBadRequest, `"code" is 4 to 6 digits, or "" to clear it`, nil}
	}
	if !codeFormat.MatchString(body.Authority) {
		return httpError{http.StatusBadRequest, `"authority" is the code of a user with Setup Users: 4 to 6 digits`, nil}
	}
	code, by := *body.Code, who(body.By)
	if code != "" && len(code) != 4 {
		return httpError{http.StatusBadRequest, "only 4-digit codes from the app for now: where the panel puts a 5th and 6th digit isn't settled",
			map[string]any{"code": "four_digits"}}
	}
	if wait := s.guard.wait(); wait > 0 {
		return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
			map[string]any{"code": "locked_out", "retry_after": int(wait.Seconds() + 0.999)}}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx := r.Context()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle {
		return httpError{http.StatusLocked, "an area is armed, arming, in entry or in alarm", nil}
	}
	// The target's areas, fresh: the authority must have all of them.
	areasField, _ := res.Field("areas")
	raw, err := s.mem.Read(ctx, link.High, areasField.Addr(i), areasField.Size, 0)
	if err != nil {
		return err
	}
	areas, _ := areasField.Decode(raw).([]int)
	authority, err := s.checkCodeFor(ctx, body.Authority, areas, "config", configSetupUsers, "set a code")
	if errors.Is(err, errWrongCode) {
		left := s.guard.wrongCode()
		s.log.Warn("setting a code from the app refused: authority code not accepted", "user", n, "by", by)
		extra := map[string]any{"code": "wrong_code"}
		if left == 0 {
			extra = map[string]any{"code": "locked_out", "retry_after": int(Lockout.Seconds())}
		}
		return httpError{http.StatusForbidden, "that code can't set up this user (it needs Setup Users and the user's areas)", extra}
	}
	if err != nil {
		return err
	}
	s.guard.reset()

	codeField, _ := res.Field("code")
	// Only the code field's own bytes are written; never anything the map protects (the UDL
	// password, the Unique ID). config.yml's gateway.protected covers the codes too, but that's
	// for raw reads, which this isn't.
	if s.overlapsMapProtected(codeField.Addr(i), codeField.Size) {
		return httpError{http.StatusForbidden, "this user's code is in a protected range", nil}
	}
	lo, hi := codeField.Span(res.Count)
	table, err := s.mem.Read(ctx, link.High, lo, hi-lo, 0) // fresh: a code set at the keypad counts
	if err != nil {
		return err
	}
	if code != "" {
		for j := range res.Count {
			if j == i {
				continue
			}
			at := codeField.Addr(j) - lo
			if codesClash(code, memmap.CodeDigits(table[at:at+codeField.Size])) {
				s.log.Warn("setting a code from the app refused: it clashes with another user's", "user", n, "by", by)
				return httpError{http.StatusConflict, "that code can't be used: it's another user's, or the start of one (or theirs is the start of it)",
					map[string]any{"code": "in_use"}}
			}
		}
	}
	addr := codeField.Addr(i)
	old := table[addr-lo : addr-lo+codeField.Size]
	data := memmap.EncodeCode(code)
	// Already this code (say, set at a keypad): nothing is written. same_layout says whether the
	// panel's bytes are the ones the app would have written, which is how the layout was checked.
	if held := memmap.CodeDigits(old); subtle.ConstantTimeCompare([]byte(held), []byte(code)) == 1 && (code != "" || !memmap.CodeSet(old)) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": n, "changed": false, "set": code != "",
			"same_layout": subtle.ConstantTimeCompare(old, data) == 1})
		return nil
	}
	if s.History != nil && s.History.Writes != nil {
		e, err := s.History.Writes.Add(history.Write{Resource: res.Key, Number: n, Fields: []string{"code"},
			Address: addr, Secret: true, By: by})
		if err != nil {
			return httpError{http.StatusInternalServerError, "couldn't record the change, so it wasn't sent: " + err.Error(), nil}
		}
		s.log.Info("write journalled", "id", e.ID)
	}
	if err := s.mem.Write(ctx, addr, data); err != nil {
		return err
	}
	after, err := s.mem.Read(ctx, link.High, addr, len(data), 0)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(after, data) != 1 {
		return httpError{http.StatusInternalServerError, "the panel didn't keep the new code: check the user at a keypad", nil}
	}
	s.mem.Invalidate() // the code check reads codes from the cache
	what := "set"
	if code == "" {
		what = "cleared"
	}
	s.log.Info("user code "+what+" from the app", "user", n, "authority", authority.number, "authority_name", authority.name, "by", by)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": n, "changed": true, "set": code != ""})
	return nil
}

// overlapsMapProtected reports whether a range touches the memory map's own protected ranges
// (the UDL password, the Unique ID...).
func (s *Server) overlapsMapProtected(addr, size int) bool {
	m, err := s.memmap()
	if err != nil {
		return true
	}
	for _, p := range m.Protected {
		if p[0] < addr+size && addr < p[1] {
			return true
		}
	}
	return false
}
