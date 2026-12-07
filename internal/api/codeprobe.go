package api

import (
	"bytes"
	"crypto/subtle"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Finding where and how the panel keeps a code set at a keypad (alarm roadmap 18), behind
// gateway.codes. Only for test users (no name, not the engineer or master), and no digit ever
// leaves the service: a stored digit shows as "d" (codeLayout).
//
//	POST /v1/codes/probe  {"codes": {"5": "1234"}}
//
// Given the test code just set on each user at the keypad, says how that user's three bytes are
// laid out, which candidate encodings of the code typed equal them exactly (by name), and where
// else in config memory a candidate turns up. A probe in which some code matches nothing counts as
// one wrong code towards the lockout, so this is no faster at guessing codes than unsetting is.
//
//	POST /v1/codes/watch  (remember the hidden code tables, inside the service)
//	GET  /v1/codes/watch  (what changed in them since: positions and layouts, never values)

type codeCandidate struct {
	name string
	b    []byte
}

// codeCandidates is every encoding of code worth trying: a digit a nibble in six nibbles (left- or
// right-aligned; padded with the unprogrammed FF EE DD pattern, 0 or one of A-F; 0 as 0 or A;
// nibbles swapped within each byte; the digits in the order typed or reversed, as the keypad
// shifts them in from the right; and each digit shifted or XORed by a constant), then a binary
// number (big- and little-endian, 3 and 4 bytes), ASCII, and a digit a byte. plain marks the ones
// without a shift or XOR, the only ones searched for across memory (the rest would find 3-byte
// patterns by chance).
func codeCandidates(code string) (all []codeCandidate, plain int) {
	type pad struct {
		name string
		nibs []byte
	}
	pads := []pad{{"FFEEDD", []byte{0xF, 0xF, 0xE, 0xE, 0xD, 0xD}}}
	for _, p := range []byte{0, 0xA, 0xB, 0xC, 0xD, 0xE, 0xF} {
		pads = append(pads, pad{fmt.Sprintf("%X", p), bytes.Repeat([]byte{p}, 6)})
	}
	reversed := []byte(code)
	slices.Reverse(reversed)
	type transform struct {
		name string
		f    func(byte) byte
	}
	transforms := []transform{{"", func(d byte) byte { return d }}}
	for k := byte(1); k <= 0xF; k++ {
		transforms = append(transforms,
			transform{fmt.Sprintf(", each digit +%X", k), func(d byte) byte { return (d + k) & 0xF }},
			transform{fmt.Sprintf(", each digit XOR %X", k), func(d byte) byte { return d ^ k }})
	}
	var shifted []codeCandidate
	for ti, tr := range transforms {
		for _, order := range []struct {
			name   string
			digits string
		}{{"", code}, {", reversed", string(reversed)}} {
			for _, right := range []bool{false, true} {
				for _, p := range pads {
					for _, zero := range []byte{0x0, 0xA} {
						if ti > 0 && zero != 0 {
							continue
						}
						for _, swap := range []bool{false, true} {
							nibs := slices.Clone(p.nibs)
							start := 0
							if right {
								start = 6 - len(order.digits)
							}
							for i, c := range order.digits {
								d := byte(c - '0')
								if d == 0 {
									d = zero
								}
								nibs[start+i] = tr.f(d)
							}
							b := make([]byte, 3)
							for i := range b {
								hi, lo := nibs[2*i], nibs[2*i+1]
								if swap {
									hi, lo = lo, hi
								}
								b[i] = hi<<4 | lo
							}
							align := "left-aligned"
							if right {
								align = "right-aligned"
							}
							name := fmt.Sprintf("%s, pad %s, zero %X%s%s", align, p.name, zero, order.name, tr.name)
							if swap {
								name += ", nibbles swapped"
							}
							c := codeCandidate{name, b}
							if ti == 0 {
								all = append(all, c)
							} else {
								shifted = append(shifted, c)
							}
						}
					}
				}
			}
		}
	}
	v, _ := strconv.ParseUint(code, 10, 32)
	for _, size := range []int{3, 4} {
		be := make([]byte, size)
		for i := range be {
			be[size-1-i] = byte(v >> (8 * i))
		}
		le := slices.Clone(be)
		slices.Reverse(le)
		all = append(all, codeCandidate{fmt.Sprintf("binary, %d bytes, big-endian", size), be},
			codeCandidate{fmt.Sprintf("binary, %d bytes, little-endian", size), le})
	}
	perByte := make([]byte, len(code))
	for i, c := range code {
		perByte[i] = byte(c - '0')
	}
	all = append(all, codeCandidate{"ASCII", []byte(code)}, codeCandidate{"a digit a byte", perByte})
	plain = len(all)
	return append(all, shifted...), plain
}

// digitPlaces says where each digit of code is in the stored bytes, when every one of them is
// there: for each nibble in byte order, the number of the digit it holds (1 for the first typed),
// or the filler's hex. Only a complete match is reported (every digit placed, every other nibble
// filler over 9), as a whole or with each digit shifted or XORed by a constant; a code with
// repeated digits can place several ways, all given (up to 8). No digit's value is in the answer.
func digitPlaces(stored []byte, code string) []string {
	if len(stored) != 3 {
		return nil
	}
	nibs := []byte{stored[0] >> 4, stored[0] & 0xF, stored[1] >> 4, stored[1] & 0xF, stored[2] >> 4, stored[2] & 0xF}
	type transform struct {
		name string
		f    func(byte) byte
	}
	transforms := []transform{{"", func(d byte) byte { return d }}}
	for k := byte(1); k <= 0xF; k++ {
		transforms = append(transforms,
			transform{fmt.Sprintf(" (each digit +%X)", k), func(d byte) byte { return (d + k) & 0xF }},
			transform{fmt.Sprintf(" (each digit XOR %X)", k), func(d byte) byte { return d ^ k }})
	}
	var out []string
	for _, tr := range transforms {
		at := make([]int, 6) // the digit (1-based) at each nibble, 0 for none
		var place func(j int)
		place = func(j int) {
			if len(out) >= 8 {
				return
			}
			if j == len(code) {
				parts := make([]string, 6)
				for p, d := range at {
					if d == 0 {
						if nibs[p] <= 9 {
							return
						}
						parts[p] = fmt.Sprintf("%X", nibs[p])
					} else {
						parts[p] = strconv.Itoa(d)
					}
				}
				out = append(out, strings.Join(parts, " ")+tr.name)
				return
			}
			want := tr.f(byte(code[j] - '0'))
			for p := range nibs {
				if at[p] == 0 && nibs[p] == want {
					at[p] = j + 1
					place(j + 1)
					at[p] = 0
				}
			}
		}
		place(0)
	}
	return out
}

// matchCandidates names the candidates whose bytes start stored (all of them, as several can give
// the same bytes). A candidate longer than stored can't match.
func matchCandidates(stored []byte, cands []codeCandidate) []string {
	var out []string
	for _, c := range cands {
		if len(c.b) <= len(stored) && subtle.ConstantTimeCompare(stored[:len(c.b)], c.b) == 1 {
			out = append(out, c.name)
		}
	}
	return out
}

// testUser checks that user n is one a probe may look at: a user, not the engineer or master, with
// no name. It returns the user's index.
func testUser(m *memmap.Map, users memmap.Resource, names []byte, n int) (int, error) {
	i, ok := users.Index(n)
	if !ok {
		return 0, httpError{http.StatusNotFound, fmt.Sprintf("no user %d", n), nil}
	}
	nf, _ := users.Field("name")
	lo, _ := nf.Span(users.Count)
	at := nf.Addr(i) - lo
	if name, _ := nf.Decode(names[at : at+nf.Size]).(string); n <= 1 || name != "" {
		return 0, httpError{http.StatusForbidden, fmt.Sprintf("user %d isn't a test user (one with no name, not the engineer or master)", n),
			map[string]any{"code": "not_a_test_user"}}
	}
	return i, nil
}

func (s *Server) usersAndNames(r *http.Request) (*memmap.Map, memmap.Resource, []byte, error) {
	if !s.codes {
		return nil, memmap.Resource{}, nil, httpError{http.StatusForbidden, "codes are turned off (gateway.codes)", nil}
	}
	m, err := s.memmap()
	if err != nil {
		return nil, memmap.Resource{}, nil, err
	}
	users, ok := m.Resource("users")
	if !ok {
		return nil, memmap.Resource{}, nil, httpError{http.StatusNotImplemented, "the memory map has no users", nil}
	}
	nf, _ := users.Field("name")
	lo, hi := nf.Span(users.Count)
	names, err := s.mem.Read(r.Context(), link.High, lo, hi-lo, 0)
	return m, users, names, err
}

func (s *Server) probeCodes(w http.ResponseWriter, r *http.Request) error {
	m, users, names, err := s.usersAndNames(r)
	if err != nil {
		return err
	}
	var body struct {
		Codes map[string]string `json:"codes"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if len(body.Codes) == 0 || len(body.Codes) > 8 {
		return httpError{http.StatusBadRequest, `"codes" maps 1 to 8 test users to the code set on each`, nil}
	}
	if wait := s.guard.wait(); wait > 0 {
		return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
			map[string]any{"code": "locked_out", "retry_after": int(wait.Seconds() + 0.999)}}
	}
	type probe struct {
		n, i int
		code string
	}
	var probes []probe
	for k, code := range body.Codes {
		n, err := strconv.Atoi(k)
		if err != nil {
			return httpError{http.StatusBadRequest, fmt.Sprintf("%q isn't a user number", k), nil}
		}
		if !codeFormat.MatchString(code) {
			return httpError{http.StatusBadRequest, "codes are 4 to 6 digits", nil}
		}
		i, err := testUser(m, users, names, n)
		if err != nil {
			return err
		}
		probes = append(probes, probe{n, i, code})
	}
	slices.SortFunc(probes, func(a, b probe) int { return a.n - b.n })

	mem, err := s.mem.Read(r.Context(), link.High, 0, udl.ConfigSize, 0) // all of it, fresh
	if err != nil {
		return err
	}
	cf, _ := users.Field("code")
	var out []map[string]any
	missed := false
	for _, p := range probes {
		slot := mem[cf.Addr(p.i) : cf.Addr(p.i)+cf.Size]
		cands, plain := codeCandidates(p.code)
		type hit struct {
			Address string   `json:"address"`
			Matches []string `json:"matches"`
		}
		var found []hit
		for _, c := range cands[:plain] {
			if len(c.b) < 3 {
				continue
			}
			for at := 0; at+len(c.b) <= len(mem) && len(found) < 40; {
				j := bytes.Index(mem[at:], c.b)
				if j < 0 {
					break
				}
				addr := fmt.Sprintf("0x%04X", at+j)
				if k := slices.IndexFunc(found, func(h hit) bool { return h.Address == addr }); k >= 0 {
					found[k].Matches = append(found[k].Matches, c.name)
				} else {
					found = append(found, hit{addr, []string{c.name}})
				}
				at += j + 1
			}
		}
		slices.SortFunc(found, func(a, b hit) int { return cmpString(a.Address, b.Address) })
		matches := matchCandidates(slot, cands)
		reads := subtle.ConstantTimeCompare([]byte(memmap.CodeDigits(slot)), []byte(p.code)) == 1
		places := digitPlaces(slot, p.code)
		if !reads && len(matches) == 0 && len(found) == 0 && len(places) == 0 {
			missed = true
		}
		out = append(out, map[string]any{"user": p.n, "digits": len(p.code), "set": memmap.CodeSet(slot),
			"stored_as": codeLayout(slot), "reads_as_typed": reads, "slot_matches": matches, "found": found,
			"digit_places": places})
	}
	if missed {
		s.guard.wrongCode()
	}
	var second []string
	for _, rg := range m.Protected {
		if rg[0] == secondCodeTable {
			for a := rg[0]; a+3 <= rg[1]; a += 3 {
				second = append(second, codeLayout(mem[a:a+3]))
			}
		}
	}
	s.log.Info("code probe", "users", len(probes), "all_found", !missed)
	writeJSON(w, http.StatusOK, map[string]any{"users": out, "second_table": second})
	return nil
}

// secondCodeTable is the start of the Elite 64's second table of codes (all unprogrammed so far;
// banned codes?), one of the map's protected ranges.
const secondCodeTable = 0x5E49

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// codeWatch is the hidden code tables as they were when the watch started, kept only in memory.
type codeWatch struct {
	mu    sync.Mutex
	since string
	base  map[[2]int][]byte
}

// watchRanges is the user code table and the map's protected ranges.
func watchRanges(m *memmap.Map, users memmap.Resource) [][2]int {
	cf, _ := users.Field("code")
	lo, hi := cf.Span(users.Count)
	return append([][2]int{{lo, hi}}, m.Protected...)
}

func (s *Server) startCodeWatch(w http.ResponseWriter, r *http.Request) error {
	m, users, _, err := s.usersAndNames(r)
	if err != nil {
		return err
	}
	base := map[[2]int][]byte{}
	for _, rg := range watchRanges(m, users) {
		b, err := s.mem.Read(r.Context(), link.High, rg[0], rg[1]-rg[0], 0)
		if err != nil {
			return err
		}
		base[rg] = b
	}
	s.codeWatch.mu.Lock()
	s.codeWatch.base, s.codeWatch.since = base, time.Now().UTC().Format(time.RFC3339)
	s.codeWatch.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "since": s.codeWatch.since})
	return nil
}

// getCodeWatch says what changed in the hidden tables since the watch started. In the user code
// table, a test user's slot shows its layout before and after and which nibbles changed (x); a
// named user's only that it changed. In the second code table, each changed entry's layouts; in
// any other protected range (the UDL password, the Unique ID, comms PINs), only that it changed.
func (s *Server) getCodeWatch(w http.ResponseWriter, r *http.Request) error {
	m, users, names, err := s.usersAndNames(r)
	if err != nil {
		return err
	}
	s.codeWatch.mu.Lock()
	base, since := s.codeWatch.base, s.codeWatch.since
	s.codeWatch.mu.Unlock()
	if base == nil {
		return httpError{http.StatusConflict, "no watch started: POST /v1/codes/watch first", nil}
	}
	cf, _ := users.Field("code")
	var changes []map[string]any
	for _, rg := range watchRanges(m, users) {
		old, ok := base[rg]
		if !ok {
			continue
		}
		now, err := s.mem.Read(r.Context(), link.High, rg[0], rg[1]-rg[0], 0)
		if err != nil {
			return err
		}
		if bytes.Equal(old, now) {
			continue
		}
		span := fmt.Sprintf("0x%04X-0x%04X", rg[0], rg[1])
		switch {
		case rg[0] == cf.Addr(0) || rg[0] == secondCodeTable:
			for a := 0; a+3 <= len(old); a += 3 {
				o, n := old[a:a+3], now[a:a+3]
				if bytes.Equal(o, n) {
					continue
				}
				c := map[string]any{"address": fmt.Sprintf("0x%04X", rg[0]+a)}
				detail := true
				if rg[0] != secondCodeTable {
					user := users.First + a/3
					c["user"] = user
					if _, err := testUser(m, users, names, user); err != nil {
						detail = false
					}
				}
				if detail {
					mask := make([]byte, 6)
					for k := range mask {
						mask[k] = '.'
						if (o[k/2]>>(4*(1-k%2)))&0xF != (n[k/2]>>(4*(1-k%2)))&0xF {
							mask[k] = 'x'
						}
					}
					c["was"], c["now"], c["nibbles_changed"] = codeLayout(o), codeLayout(n), string(mask)
				}
				changes = append(changes, c)
			}
		default:
			changes = append(changes, map[string]any{"range": span, "changed": true})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": since, "changes": changes})
	return nil
}
