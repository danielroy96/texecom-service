package api_test

import (
	"bytes"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/haauth/hafake"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

var (
	haDan    = hafake.User{ID: "a1b2c3d4", Name: "Dan", Admin: true}
	haGuest  = hafake.User{ID: "e5f6a7b8", Name: "Guest", Admin: false}
	haClaude = hafake.User{ID: "c1a0de00", Name: "Claude", Admin: true}
)

// everything on, so it's the sign-in that refuses and not a switch.
var allOn = []string{"  keypad: true", "  control: true", "  reset: true", "  clock: true", "  chime: true", "  tests: true", "  codes: true"}

// startSignedIn is a rig whose gateway checks Home Assistant sign-ins against a fake Home
// Assistant; extra is more of the gateway section.
func startSignedIn(t *testing.T, users string, extra ...string) (*rig, *hafake.Server) {
	t.Helper()
	ha := hafake.New()
	t.Cleanup(ha.Close)
	yaml := "  home_assistant: {url: '" + ha.URL + "'" + users + "}"
	r := startWith(t, fastHistory, true, append(slices.Clone(extra), yaml)...)
	return r, ha
}

// changeRoutes reads every route but a GET from the gateway's Handler, so a new one can't be
// added without the sign-in test covering it.
func changeRoutes(t *testing.T) [][2]string {
	t.Helper()
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, m := range regexp.MustCompile(`mux\.HandleFunc\("([A-Z]+) (/v1/[^"]*)"`).FindAllStringSubmatch(string(src), -1) {
		if m[1] != "GET" {
			out = append(out, [2]string{m[1], m[2]})
		}
	}
	if len(out) < 20 {
		t.Fatalf("found only %d routes that change things: has Handler changed shape?", len(out))
	}
	return out
}

// request is a route with its path values filled in and a body that would do something.
func request(method, pattern string) (string, string, map[string]any) {
	path := strings.NewReplacer("{res}", "zones", "{n}", "1", "{id}", "1", "{test}", "bell").Replace(pattern)
	bodies := map[string]map[string]any{
		"/v1/config/zones/1":    {"values": map[string]any{"name": "Front door"}, "by": "Mallory"},
		"/v1/keypad":            {"key": "chime"},
		"/v1/keypad/message":    {"text": "Hello"},
		"/v1/writes/undo-group": {"group": "restore-1"},
		"/v1/backups/restore":   {"plan": []any{map[string]any{"resource": "zones", "number": 1}}},
		"/v1/areas/1/arm":       {"mode": "full"},
		"/v1/areas/1/disarm":    {"code": "2468"},
		"/v1/zones/1/omit":      {"code": "2468"},
		"/v1/zones/1/reinstate": {"code": "2468"},
		"/v1/areas/1/chime":     {"on": true},
		"/v1/outputs/pc/1":      {"on": true},
		"/v1/timers/1":          {"on": true},
		"/v1/tests/bell/start":  {"seconds": 5},
		"/v1/users/1/code":      {"code": "135790", "authority": "2468"},
		"/v1/raw/read":          {"region": "config", "address": 0x5518, "length": 16},
	}
	body := bodies[path]
	if body == nil {
		body = map[string]any{}
	}
	return method, path, body
}

// changing lists the Connect commands that change the panel or press its keys. Reads aren't
// counted: the service keeps polling the panel (area flags, power) while a test runs.
var changing = []int{
	connect.CmdBypassZone, connect.CmdUnbypassZone, connect.CmdArmAreas, connect.CmdDisarmAreas,
	connect.CmdResetAreas, connect.CmdKeyPress, connect.CmdSetLCDDisplay, connect.CmdSetPCOutputs,
	connect.CmdSetDateTime,
}

// panelState is everything a request could have changed on the fake panel.
func panelState(r *rig) (changes, keys, connectKeys int, mem []byte) {
	r.panel.Lock(func(p *fakepanel.Panel) {
		for _, c := range p.Received {
			if slices.Contains(changing, c) {
				changes++
			}
		}
		keys, connectKeys, mem = len(p.Keys), len(p.ConnectKeys), slices.Clone(p.Mem)
	})
	return
}

// Every request that changes anything is refused without a Home Assistant admin's own sign-in,
// even with the gateway token, before it reaches the panel.
func TestChangesNeedAHomeAssistantAdmin(t *testing.T) {
	r, ha := startSignedIn(t, "", allOn...)
	expired := ha.Add(haDan, time.Now().Add(-time.Minute)) // Dan's, but past its time
	guest := ha.Add(haGuest, time.Now().Add(30*time.Minute))
	time.Sleep(200 * time.Millisecond) // let the history's first reads settle
	rec0, keys0, ck0, mem0 := panelState(r)
	cases := []struct {
		name, token, code string
		status            int
	}{
		{"missing", "", "signin_required", 401},
		{"not a token", "let-me-in", "signin_required", 401},
		{"expired", expired, "signin_required", 401},
		{"not an admin", guest, "not_admin", 403},
	}
	for _, rt := range changeRoutes(t) {
		method, path, body := request(rt[0], rt[1])
		for _, c := range cases {
			r.haToken = c.token
			status, out := r.call(t, method, path, body, token)
			if status != c.status || out["code"] != c.code {
				t.Errorf("%s %s, %s sign-in: %d %v", method, path, c.name, status, out)
			}
		}
	}
	rec1, keys1, ck1, mem1 := panelState(r)
	if rec1 != rec0 || keys1 != keys0 || ck1 != ck0 || !bytes.Equal(mem0, mem1) {
		t.Errorf("a refused request reached the panel: changing commands %d→%d, keys %d→%d, connect keys %d→%d, memory changed %v",
			rec0, rec1, keys0, keys1, ck0, ck1, !bytes.Equal(mem0, mem1))
	}
	// The expired and malformed tokens never reached Home Assistant: only the guest's was asked
	// about, once.
	if n := ha.Asked.Load(); n != 1 {
		t.Errorf("Home Assistant asked %d times, want 1", n)
	}
	// Reads still need only the gateway token.
	r.haToken = ""
	if status, _ := r.get(t, "/v1/state"); status != 200 {
		t.Errorf("a read without a sign-in: %d", status)
	}
	// And the gateway token is still needed with a good sign-in.
	r.haToken = ha.Add(haDan, time.Now().Add(30*time.Minute))
	if status, _ := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, "wrong"); status != 401 {
		t.Errorf("a good sign-in with the wrong gateway token: %d", status)
	}
}

// An admin's sign-in gets through, and the journal and the log say who it was from Home
// Assistant, whatever the app put in "by".
func TestSignedInAdminIsWhoTheJournalNames(t *testing.T) {
	r, ha := startSignedIn(t, "")
	r.haToken = ha.Add(haDan, time.Now().Add(30*time.Minute))
	status, out := r.call(t, "PATCH", "/v1/config/zones/1", map[string]any{"values": map[string]any{"name": "Front door"}, "by": "Mallory"}, token)
	if status != 200 {
		t.Fatalf("change: %d %v", status, out)
	}
	_, journal := r.get(t, "/v1/writes")
	writes := journal["writes"].([]any)
	if len(writes) == 0 {
		t.Fatal("nothing journalled")
	}
	w := writes[0].(map[string]any)
	if w["by"] != "Dan" || w["by_id"] != haDan.ID {
		t.Errorf("journal says by %v (%v), want Dan (%s)", w["by"], w["by_id"], haDan.ID)
	}
}

func TestOnlyTheAllowedUsers(t *testing.T) {
	r, ha := startSignedIn(t, ", users: [Dan]", "  keypad: true")
	r.haToken = ha.Add(haClaude, time.Now().Add(30*time.Minute))
	if status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token); status != 403 || out["code"] != "not_allowed" {
		t.Errorf("Claude, not on the list: %d %v", status, out)
	}
	r.haToken = ha.Add(haDan, time.Now().Add(30*time.Minute))
	if status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token); status == 401 || status == 403 {
		t.Errorf("Dan, on the list: %d %v", status, out)
	}
}

// Home Assistant bans an address after too many failed logins, and the gateway's machine may be
// its proxy: past two rejected tokens, unknown ones aren't sent to it.
func TestRejectedSignInsPauseChecks(t *testing.T) {
	r, ha := startSignedIn(t, "", "  keypad: true")
	dans := ha.Add(haDan, time.Now().Add(30*time.Minute))
	r.haToken = dans
	if status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token); status == 401 || status == 403 {
		t.Fatalf("Dan: %d %v", status, out)
	}
	for i, want := range []string{"signin_required", "signin_required", "signin_paused", "signin_paused"} {
		r.haToken = hafake.Token("junk"+string(rune('a'+i)), time.Now().Add(time.Hour))
		status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token)
		if out["code"] != want || (want == "signin_paused" && (status != 503 || out["retry_after"] == nil)) {
			t.Errorf("junk token %d: %d %v", i+1, status, out)
		}
	}
	if n := ha.Rejected.Load(); n != 2 {
		t.Errorf("Home Assistant rejected %d sign-ins, want 2", n)
	}
	// Dan, already checked, carries on.
	r.haToken = dans
	if status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"clear": true}, token); status == 401 || status == 403 || status == 503 {
		t.Errorf("Dan while paused: %d %v", status, out)
	}
}

func TestHomeAssistantDown(t *testing.T) {
	r, ha := startSignedIn(t, "", "  keypad: true")
	r.haToken = ha.Add(haDan, time.Now().Add(30*time.Minute))
	ha.Close()
	if status, out := r.call(t, "POST", "/v1/keypad/message", map[string]any{"text": "Hi"}, token); status != 503 || out["code"] != "signin_unavailable" {
		t.Errorf("Home Assistant down: %d %v", status, out)
	}
}

// Each person's wrong codes are counted for them as well as for everyone: someone else's right
// code clears the service's count but not theirs.
func TestWrongCodesLockOutThePerson(t *testing.T) {
	r, ha := startSignedIn(t, "", "  control: true")
	dan := ha.Add(haDan, time.Now().Add(30*time.Minute))
	claude := ha.Add(haClaude, time.Now().Add(30*time.Minute))
	arm := func() {
		t.Helper()
		r.haToken = claude
		if status, out := r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token); status != 200 {
			t.Fatalf("arm: %d %v", status, out)
		}
		testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	}
	disarm := func(as, code string) (int, map[string]any) {
		t.Helper()
		r.haToken = as
		return r.call(t, "POST", "/v1/areas/1/disarm", map[string]any{"code": code}, token)
	}
	arm()
	for i := range 2 {
		if status, out := disarm(dan, "0000"); status != 403 || out["code"] != "wrong_code" {
			t.Fatalf("Dan's wrong code %d: %d %v", i+1, status, out)
		}
	}
	// Claude's right code clears everyone's count...
	if status, out := disarm(claude, "2468"); status != 200 {
		t.Fatalf("Claude's right code: %d %v", status, out)
	}
	testutil.Eventually(t, 5*time.Second, "disarmed", func() bool { return areaState(t, r) == "disarmed" })
	arm()
	// ...but not Dan's: his third wrong code in a row locks him out.
	if status, out := disarm(dan, "0000"); status != 403 || out["code"] != "locked_out" {
		t.Fatalf("Dan's third wrong code: %d %v", status, out)
	}
	if status, out := disarm(dan, "2468"); status != 429 || out["code"] != "locked_out" {
		t.Errorf("Dan's right code while he's locked out: %d %v", status, out)
	}
	// Claude isn't locked out: the service has seen only one wrong code since his right one.
	if status, out := disarm(claude, "2468"); status != 200 {
		t.Errorf("Claude while Dan's locked out: %d %v", status, out)
	}
	if n := r.panel.Count(connect.CmdDisarmAreas); n != 2 {
		t.Errorf("%d disarms reached the panel, want Claude's 2", n)
	}
}
