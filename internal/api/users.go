package api

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strconv"

	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
)

// Setting a user's code from the app, behind gateway.codes and gateway.writes.
//
//	POST /v1/users/{n}/code  {"code": "123456", "authority": "1234", "by": "<who>"}
//
// The code is never logged, and the answer doesn't repeat it. "code": "" clears it (the panel's
// unprogrammed filler), so the user can no longer use a code.
//
// As at the keypad, it takes the code of a panel user with Setup Users (user config) who has
// every one of the target user's areas. The engineer (user 0) and master (user 1) codes are only
// changed at the keypad. A new code is refused if it matches another user's, or if either is the
// start of the other (with Auto 'Yes', the shorter one would be taken before the longer one was
// finished). The write is journalled like any other, marked secret, so it can be undone. When the
// panel already holds the code, nothing is written and "changed" is false.
// Codes are laid out as memmap.EncodeCode says (checked against codes set at the keypad).

var codeOrEmpty = regexp.MustCompile(`^([0-9]{4,6})?$`)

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
	if !s.gw.Codes || !s.gw.Writes {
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
			map[string]any{"code": CodeProtectedUser}}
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
	if *body.Code != "" && !memmap.CodeSet(memmap.EncodeCode(*body.Code)) {
		// 000000 is stored as 00 00 00, which is also blank memory: it would read as no code.
		return httpError{http.StatusBadRequest, "that code can't be used: the panel would store it the same as no code. Choose another", nil}
	}
	if !codeFormat.MatchString(body.Authority) {
		return httpError{http.StatusBadRequest, `"authority" is the code of a user with Setup Users: 4 to 6 digits`, nil}
	}
	code, by := *body.Code, who(r, body.By)
	if wait := s.codeWait(r); wait > 0 {
		return lockedOut(wait)
	}

	release, err := s.actions.try(r.Context(), "changing a code", ActionWait)
	if err != nil {
		return err
	}
	defer release()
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
	authority, err := s.guardedCode(r, "that code can't set up this user (it needs Setup Users and the user's areas)", func() (codeUser, error) {
		return s.checkCode(ctx, body.Authority, areas, s.rules().SetupUsers, "set a code")
	}, func() {
		s.log.Warn("setting a code from the app refused: authority code not accepted", "user", n, "by", by)
	})
	if err != nil {
		return err
	}

	codeField, _ := res.Field("code")
	// Only the code field's own bytes are written; never anything the map protects. gateway.protected
	// may cover the codes, to keep them out of answers and backups: they can still be set here.
	if s.overlapsMapProtected(codeField.Addr(i), codeField.Size) {
		return httpError{http.StatusForbidden, "this user's code is in a protected range", nil}
	}
	lo, hi := codeField.Span(res.Count)
	table, err := s.mem.Read(ctx, link.High, lo, hi-lo, 0) // fresh: a code set at the keypad counts
	if err != nil {
		return err
	}
	if j := clashingUser(res, table, map[int]string{i: code}, nil); j >= 0 {
		s.log.Warn("setting a code from the app refused: it clashes with another user's", "user", n, "by", by)
		return httpError{http.StatusConflict, "that code can't be used: it's another user's, or the start of one (or theirs is the start of it)",
			map[string]any{"code": CodeInUse}}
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
	var journalID int64
	if s.History != nil && s.History.Writes != nil {
		e := history.Write{Resource: res.Key, Number: n, Fields: []string{"code"},
			Address: addr, Secret: true, By: by, ByID: whoID(r)}
		if !s.overlapsProtected(addr, codeField.Size) {
			e.Old, e.New = hex.EncodeToString(old), hex.EncodeToString(data)
		}
		e, err := s.History.Writes.Add(e)
		if err != nil {
			return httpError{http.StatusInternalServerError, "couldn't record the change, so it wasn't sent: " + err.Error(), nil}
		}
		s.log.Info("write journalled", "id", e.ID)
		journalID = e.ID
	}
	if err := s.sendWrite(ctx, addr, data, journalID, "the panel didn't keep the new code: check the user at a keypad"); err != nil {
		return err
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

// clashingUser finds two users who couldn't both use their codes once the codes in set (by item
// index, "" for none) are on the panel, and returns the index from set, or -1. table is every
// user's code as the panel holds it now; toCome are codes a later part of the same restore will
// write, which count in place of the panel's.
func clashingUser(res memmap.Resource, table []byte, set, toCome map[int]string) int {
	f, _ := res.Field("code")
	lo, _ := f.Span(res.Count)
	codes := make([]string, res.Count)
	for j := range codes {
		at := f.Addr(j) - lo
		codes[j] = memmap.CodeDigits(table[at : at+f.Size])
	}
	for _, m := range []map[int]string{toCome, set} {
		for j, c := range m {
			codes[j] = c
		}
	}
	for i := range set {
		for j := range codes {
			if j != i && codesClash(codes[i], codes[j]) {
				return i
			}
		}
	}
	return -1
}

// codesFree refuses codes (clashingUser's set) that would clash with another user's.
func (s *Server) codesFree(ctx context.Context, res memmap.Resource, set, toCome map[int]string) error {
	if len(set) == 0 {
		return nil
	}
	f, _ := res.Field("code")
	lo, hi := f.Span(res.Count)
	table, err := s.mem.Read(ctx, link.High, lo, hi-lo, 0)
	if err != nil {
		return err
	}
	if i := clashingUser(res, table, set, toCome); i >= 0 {
		return httpError{http.StatusConflict, fmt.Sprintf("user %d's code can't be put back: another user has it now, or one that starts the same", res.First+i),
			map[string]any{"code": CodeInUse, "number": res.First + i}}
	}
	return nil
}

// overlapsMapProtected reports whether a range touches the memory map's own protected ranges
// (the encryption key, module PINs...).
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
