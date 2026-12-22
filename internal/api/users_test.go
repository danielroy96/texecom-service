package api_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
)

// userCode is the fake panel's stored bytes for user u's code.
func userCode(r *rig, u int) string {
	var out string
	r.panel.Lock(func(p *fakepanel.Panel) { out = fmt.Sprintf("%x", p.Mem[0x4190+3*u:0x4190+3*u+3]) })
	return out
}

// Users from the app, and codes: set through their own path, never PATCH.
func TestSetUserCode(t *testing.T) {
	off := start(t, true)
	if code, _ := off.call(t, "POST", "/v1/users/5/code", map[string]any{"code": "1357", "authority": "5678"}, token); code != 403 {
		t.Errorf("codes off: %d", code)
	}

	r := startWith(t, fastHistory, true, "  codes: true", "  control: true")
	set := func(user int, code any, authority string) (int, map[string]any) {
		return r.call(t, "POST", fmt.Sprintf("/v1/users/%d/code", user), map[string]any{"code": code, "authority": authority, "by": "Alex"}, token)
	}
	for _, u := range []int{0, 1} {
		if code, out := set(u, "1357", "5678"); code != 403 || out["code"] != "protected_user" {
			t.Errorf("user %d: %d %v", u, code, out)
		}
	}
	for _, c := range []any{"123", "1234567", "12a4", nil, "000000"} { // 000000 is stored as blank memory
		if code, _ := set(5, c, "5678"); code != 400 {
			t.Errorf("code %v: %d", c, code)
		}
	}
	// Alex's code has no Setup Users, and the engineer's isn't taken (two: three would lock it out).
	for _, a := range []string{"2468", "1234"} {
		if code, out := set(5, "1357", a); code != 403 || out["code"] != "wrong_code" {
			t.Errorf("authority %s: %d %v", a, code, out)
		}
	}
	if got := userCode(r, 5); got != "ffeedd" {
		t.Fatalf("user 5's code changed by a refused request: %s", got)
	}

	// The master's code sets user 5's: a digit a nibble, then the filler.
	code, out := set(5, "1357", "5678")
	if code != 200 || out["changed"] != true || out["set"] != true {
		t.Fatalf("set: %d %v", code, out)
	}
	if got := userCode(r, 5); got != "1357dd" {
		t.Errorf("stored %s", got)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "1357") || strings.Contains(string(b), "5678") {
		t.Errorf("the answer repeats a code: %s", b)
	}
	if code, out := set(5, "1357", "5678"); code != 200 || out["changed"] != false {
		t.Errorf("the same again: %d %v", code, out)
	}
	// Clashes: another user's code, or the start of one, either way round.
	for _, c := range []string{"2468", "1357"} {
		if code, out := set(6, c, "5678"); code != 409 || out["code"] != "in_use" {
			t.Errorf("clash %s: %d %v", c, code, out)
		}
	}
	// "" clears.
	for _, c := range []struct{ code, want string }{{"8642", "8642dd"}, {"97531", "7531d9"}, {"864209", "420986"}, {"", "ffeedd"}} {
		if code, out := set(6, c.code, "5678"); code != 200 || userCode(r, 6) != c.want {
			t.Errorf("code %q: %d %v, stored %s", c.code, code, out, userCode(r, 6))
		}
	}

	// A code the panel already holds (as if set at the keypad) is left alone.
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Mem[0x4190+3*7:], []byte{0x86, 0x53, 0xDD}) })
	if code, out := set(7, "8653", "5678"); code != 200 || out["changed"] != false || out["same_layout"] != true {
		t.Errorf("held already: %d %v, stored %s", code, out, userCode(r, 7))
	}

	// The journal has the code before and after, marked secret, so it can be undone.
	_, wr := r.get(t, "/v1/writes")
	writes, _ := wr["writes"].([]any)
	var codeWrite map[string]any
	for _, w := range writes {
		if e := w.(map[string]any); slices.Contains(e["fields"].([]any), any("code")) {
			codeWrite = e
			break
		}
	}
	if codeWrite == nil || codeWrite["secret"] != true || codeWrite["old"] != "420986" || codeWrite["new"] != "ffeedd" || codeWrite["by"] != "Alex" {
		t.Fatalf("journal: %v", writes)
	}
	if code, out := r.call(t, "POST", fmt.Sprintf("/v1/writes/%v/undo", codeWrite["id"]), map[string]any{}, token); code != 200 || userCode(r, 6) != "420986" {
		t.Errorf("undo a code: %d %v, stored %s", code, out, userCode(r, 6))
	}
	// Not once someone else has the old code: user 6's goes to user 8 before the undo.
	set(6, "", "5678")
	_, wr = r.get(t, "/v1/writes")
	cleared := wr["writes"].([]any)[0].(map[string]any)
	if code, out := set(8, "864209", "5678"); code != 200 {
		t.Fatalf("user 8: %d %v", code, out)
	}
	if code, out := r.call(t, "POST", fmt.Sprintf("/v1/writes/%v/undo", cleared["id"]), map[string]any{}, token); code != 409 || out["code"] != "in_use" || userCode(r, 6) != "ffeedd" {
		t.Errorf("undo onto a code in use: %d %v", code, out)
	}

	// The new code works where codes are checked: user 5 (Standard, area A) can omit.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x4352+2*5] |= 0x04 }) // Omitting
	if code, out := r.call(t, "POST", "/v1/zones/10/omit", map[string]any{"code": "1357"}, token); code != 200 {
		t.Errorf("omit with the new code: %d %v", code, out)
	}

	// Users' areas and options are writable now; the code field still isn't (only this path).
	if code, out := r.call(t, "PATCH", "/v1/config/users/5", map[string]any{"values": map[string]any{"areas": []any{1, 2}}}, token); code != 200 {
		t.Errorf("areas: %d %v", code, out)
	}
	if code, _ := r.call(t, "PATCH", "/v1/config/users/5", map[string]any{"values": map[string]any{"code": true}}, token); code != 403 {
		t.Errorf("code through PATCH: %d", code)
	}
}
