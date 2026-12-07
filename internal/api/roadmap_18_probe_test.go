package api_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
)

// Task 18: finding how the keypad stores a code, without a digit leaving the service.
func TestProbeCodes(t *testing.T) {
	off := start(t, true)
	if code, _ := off.call(t, "POST", "/v1/codes/probe", map[string]any{"codes": map[string]any{"5": "3086"}}, token); code != 403 {
		t.Errorf("codes off: %d", code)
	}

	r := startWith(t, fastHistory, true, "  codes: true")
	probe := func(codes map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/codes/probe", map[string]any{"codes": codes}, token)
	}
	for _, u := range []string{"0", "1", "2"} { // the engineer, the master, a named user
		if code, out := probe(map[string]any{u: "3086"}); code != 403 || out["code"] != "not_a_test_user" {
			t.Errorf("user %s: %d %v", u, code, out)
		}
	}
	if code, _ := r.call(t, "GET", "/v1/codes/watch", nil, token); code != 409 {
		t.Errorf("watch before it started: %d", code)
	}
	if code, out := r.call(t, "POST", "/v1/codes/watch", map[string]any{}, token); code != 200 {
		t.Fatalf("start watch: %d %v", code, out)
	}

	r.panel.Lock(func(p *fakepanel.Panel) {
		copy(p.Mem[0x4190+3*6:], []byte{0xF5, 0x90, 0x14}) // 5 digits, reversed, right-aligned behind F
		copy(p.Mem[0x7F00:], []byte{0x30, 0x86, 0xDD})     // 4 digits somewhere else; user 5 unprogrammed
		copy(p.Mem[0x4190+3*2:], []byte{0x97, 0x53, 0xDD}) // a named user's code changes
	})
	code, out := probe(map[string]any{"6": "41095", "5": "3086"})
	if code != 200 {
		t.Fatalf("probe: %d %v", code, out)
	}
	b, _ := json.Marshal(out)
	for _, digits := range []string{"41095", "3086", "59014"} {
		if strings.Contains(string(b), digits) {
			t.Errorf("digits came back: %s", b)
		}
	}
	users := out["users"].([]any)
	u5, u6 := users[0].(map[string]any), users[1].(map[string]any)
	if places, _ := u6["digit_places"].([]any); len(places) != 1 || places[0] != "F 5 4 3 2 1" {
		t.Errorf("user 6's digit places: %v", u6["digit_places"])
	}
	if u6["stored_as"] != "Fddddd" || u6["reads_as_typed"] != false || !slices.Contains(u6["slot_matches"].([]any), any("right-aligned, pad F, zero 0, reversed")) {
		t.Errorf("user 6: %v", u6)
	}
	found, _ := u5["found"].([]any)
	if u5["set"] != false || !slices.ContainsFunc(found, func(h any) bool { return h.(map[string]any)["address"] == "0x7F00" }) {
		t.Errorf("user 5: %v", u5)
	}
	if len(out["second_table"].([]any)) != 8 {
		t.Errorf("second table: %v", out["second_table"])
	}

	_, watch := r.get(t, "/v1/codes/watch")
	changes, _ := watch["changes"].([]any)
	byUser := map[float64]map[string]any{}
	for _, c := range changes {
		c := c.(map[string]any)
		if u, ok := c["user"].(float64); ok {
			byUser[u] = c
		}
	}
	if c := byUser[6]; c == nil || c["was"] != "FFEEDD" || c["now"] != "Fddddd" || c["nibbles_changed"] != ".xxxxx" {
		t.Errorf("watch, user 6: %v", watch)
	}
	if c := byUser[2]; c == nil || c["was"] != nil || c["now"] != nil {
		t.Errorf("watch, a named user: %v", watch)
	}
	if len(byUser) != 2 {
		t.Errorf("watch: %v", watch)
	}
}
