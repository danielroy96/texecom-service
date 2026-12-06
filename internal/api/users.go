package api

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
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
// undone. When the panel already holds exactly the bytes that would be written, nothing is
// written and "changed" is false: that's also how the encoding was checked against codes set at
// the keypad (docs/memory-map.md).

var codeOrEmpty = regexp.MustCompile(`^([0-9]{4,6})?$`)

// WriteShortCodes lets the app write 4- and 5-digit codes. Off: those have filler nibbles, and
// where the keypad puts them isn't settled (a 5-digit code set at the keypad on 2026-12-06 wasn't
// laid out as encodeCode lays it out). A shorter code the panel already holds is still reported,
// with its layout, which is how this gets settled.
var WriteShortCodes = false

// encodeCode stores a code as the panel does: a digit a nibble, then filler nibbles from the
// unprogrammed pattern FF EE DD (a 4-digit code ends DD; a 5-digit one is taken to end in D).
// "" is unprogrammed.
func encodeCode(code string) []byte {
	filler := []byte{0xF, 0xF, 0xE, 0xE, 0xD, 0xD}
	nibs := slices.Clone(filler)
	for i, c := range code {
		nibs[i] = byte(c - '0')
	}
	return []byte{nibs[0]<<4 | nibs[1], nibs[2]<<4 | nibs[3], nibs[4]<<4 | nibs[5]}
}

// codeLayout describes a stored code's nibbles without its digits: d for a digit 0-9, and the hex
// of anything else (A, or the filler D, E, F). "ddddDD" is a 4-digit code.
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

// matchLayout tries the plausible ways the panel might store a code (left- or right-aligned in
// six nibbles; padded with one filler nibble, 0 or A-F, or the unprogrammed FF EE DD pattern; 0 as
// 0 or as A; nibbles swapped within each byte) against stored bytes, and names the one that's
// exactly equal (all of them, since several can give the same bytes).
func matchLayout(stored []byte, code string) (string, bool) {
	var found []string
	pads := []struct {
		name string
		nib  func(i int) byte
	}{{"FFEEDD", func(i int) byte { return []byte{0xF, 0xF, 0xE, 0xE, 0xD, 0xD}[i] }}}
	for p := byte(0); p <= 0xF; p++ {
		if p == 0 || p >= 0xA {
			pad := p
			pads = append(pads, struct {
				name string
				nib  func(i int) byte
			}{strings.ToUpper(strconv.FormatInt(int64(pad), 16)), func(int) byte { return pad }})
		}
	}
	for _, right := range []bool{false, true} {
		for _, pad := range pads {
			for _, zero := range []byte{0x0, 0xA} {
				for _, swap := range []bool{false, true} {
					nibs := make([]byte, 6)
					for i := range nibs {
						nibs[i] = pad.nib(i)
					}
					start := 0
					if right {
						start = 6 - len(code)
					}
					for i, c := range code {
						d := byte(c - '0')
						if d == 0 {
							d = zero
						}
						nibs[start+i] = d
					}
					b := make([]byte, 3)
					for i := range b {
						hi, lo := nibs[2*i], nibs[2*i+1]
						if swap {
							hi, lo = lo, hi
						}
						b[i] = hi<<4 | lo
					}
					if subtle.ConstantTimeCompare(b, stored) == 1 {
						name := fmt.Sprintf("pad %s, zero %X", pad.name, zero)
						if right {
							name = "right-aligned, " + name
						} else {
							name = "left-aligned, " + name
						}
						if swap {
							name += ", nibbles swapped"
						}
						found = append(found, name)
					}
				}
			}
		}
	}
	return strings.Join(found, "; "), len(found) > 0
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
			if codesClash(code, codeDigits(table[at:at+codeField.Size])) {
				s.log.Warn("setting a code from the app refused: it clashes with another user's", "user", n, "by", by)
				return httpError{http.StatusConflict, "that code can't be used: it's another user's, or the start of one (or theirs is the start of it)",
					map[string]any{"code": "in_use"}}
			}
		}
	}
	addr := codeField.Addr(i)
	old := table[addr-lo : addr-lo+codeField.Size]
	data := encodeCode(code)
	// Already this code, however the panel laid it out (a code set at the keypad): leave it, and
	// say how it's stored. The caller typed the code, so its layout tells them nothing new; it's
	// how encodeCode is checked against the keypad's own.
	if held := codeDigits(old); subtle.ConstantTimeCompare([]byte(held), []byte(code)) == 1 && (code != "" || !memmap.CodeSet(old)) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": n, "changed": false, "set": code != "",
			"same_layout": subtle.ConstantTimeCompare(old, data) == 1, "stored_as": codeLayout(old)})
		return nil
	}
	// Not readable as this code, but maybe a layout codeDigits doesn't know yet: try each
	// plausible one of the code typed, byte for byte. A match is reported and nothing is written
	// (the caller typed the code, so naming its layout tells them nothing new).
	if code != "" {
		if name, ok := matchLayout(old, code); ok {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": n, "changed": false, "set": true,
				"same_layout": false, "stored_as": codeLayout(old), "layout": name})
			return nil
		}
	}
	if len(code) == 4 || len(code) == 5 {
		if !WriteShortCodes {
			return httpError{http.StatusBadRequest, "4- and 5-digit codes are set at a keypad for now: use 6 digits here",
				map[string]any{"code": "six_digits"}}
		}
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
