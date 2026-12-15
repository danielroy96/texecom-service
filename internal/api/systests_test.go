package api_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// fastTests shortens the system tests' waits, and opens the quiet hours, for one test.
func fastTests(t *testing.T) {
	t.Helper()
	wait, every, from, to := api.TestScreenWait, api.TestCheckEvery, api.QuietFrom, api.QuietTo
	api.TestScreenWait, api.TestCheckEvery, api.QuietFrom, api.QuietTo = 500*time.Millisecond, 100*time.Millisecond, 0, 0
	t.Cleanup(func() { api.TestScreenWait, api.TestCheckEvery, api.QuietFrom, api.QuietTo = wait, every, from, to })
}

func testing16(r *rig) (running string, menuIdle bool) {
	r.panel.Lock(func(p *fakepanel.Panel) {
		running = p.Testing
		menuIdle = strings.HasPrefix(string(p.Screen()), "Fake Panel")
	})
	return
}

func runOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	run, ok := out["run"].(map[string]any)
	if !ok {
		t.Fatalf("no run in %v", out)
	}
	return run
}

// The panel's own tests, from the user menu at the virtual keypad.
func TestSystemTests(t *testing.T) {
	fastTests(t)
	off := start(t, false)
	if code, _ := off.call(t, "POST", "/v1/tests/strobe/start", map[string]any{"code": "2468"}, token); code != 403 {
		t.Errorf("tests off: %d", code)
	}

	r := start(t, false, "  tests: true")
	// Zone 10 goes on soak test.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x141+2*9] |= 0x04 })
	code, info := r.get(t, "/v1/tests")
	if code != 200 || info["enabled"] != true || len(info["tests"].([]any)) != 4 {
		t.Fatalf("GET /v1/tests: %d %v", code, info)
	}
	soak := info["soak"].(map[string]any)
	zones := soak["zones"].([]any)
	if len(zones) != 1 || zones[0].(map[string]any)["name"] != "Living Room" || soak["days"] == nil {
		t.Errorf("soak: %v", soak)
	}

	startTest := func(test string, body map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/tests/"+test+"/start", body, token)
	}
	// Refused before any key: an unknown test, a code that isn't a user's, the engineer's.
	if code, _ := startTest("fire", map[string]any{"code": "2468"}); code != 404 {
		t.Errorf("unknown test: %d", code)
	}
	for _, c := range []string{"1111", "1234"} {
		if code, out := startTest("strobe", map[string]any{"code": c}); code != 403 || out["code"] != "wrong_code" {
			t.Errorf("code %s: %d %v", c, code, out)
		}
	}
	if code, _ := startTest("bell", map[string]any{"code": "2468", "seconds": 600}); code != 400 {
		t.Errorf("too long: %d", code)
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Fatalf("keys pressed before the checks passed: %d", len(k))
	}

	// Strobe: code, Menu, Menu (past the arming menu), Yes, 4, Yes, Down to Strobe, Yes.
	code, out := startTest("strobe", map[string]any{"code": "2468", "by": "Dan"})
	if code != 200 {
		t.Fatalf("start strobe: %d %v", code, out)
	}
	if want := keys("2", "4", "6", "8", "menu", "menu", "yes", "4", "yes", "down", "yes"); !slices.Equal(connectKeys(r), want) {
		t.Errorf("keys % x, want % x", connectKeys(r), want)
	}
	if running, _ := testing16(r); running != "strobe" {
		t.Fatalf("the panel isn't testing the strobe: %q", running)
	}
	if code, out := startTest("bell", map[string]any{"code": "2468"}); code != 409 || out["code"] != "running" {
		t.Errorf("a second test: %d %v", code, out)
	}
	_, info = r.get(t, "/v1/tests")
	running := info["running"].(map[string]any)
	if running["test"] != "strobe" || running["user"] != "Dan" || running["by"] != "Dan" {
		t.Errorf("running: %v", running)
	}
	b, _ := json.Marshal(info)
	if strings.Contains(string(b), "Fake Panel") || strings.Contains(string(b), "2468") {
		t.Errorf("the banner or the code was served: %s", b)
	}

	code, out = r.call(t, "POST", "/v1/tests/stop", map[string]any{"by": "Dan"}, token)
	if code != 200 || runOf(t, out)["result"] != "stopped" || runOf(t, out)["stopped_by"] != "Dan" {
		t.Fatalf("stop: %d %v", code, out)
	}
	if running, idle := testing16(r); running != "" || !idle {
		t.Errorf("after stopping: testing %q, idle %v", running, idle)
	}
	if code, out := r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token); code != 409 || out["code"] != "not_running" {
		t.Errorf("stop again: %d %v", code, out)
	}

	// The walk test: the panel's flag confirms it, and it ends by itself.
	code, out = startTest("walk", map[string]any{"code": "2468", "seconds": 5})
	if code != 200 {
		t.Fatalf("start walk: %d %v", code, out)
	}
	if running, _ := testing16(r); running != "walk" {
		t.Fatalf("not walk testing: %q", running)
	}
	_, info = r.get(t, "/v1/tests")
	if !info["soak"].(map[string]any)["areas"].(map[string]any)["1"].(map[string]any)["walk_test"].(bool) {
		t.Error("walk test flag not shown")
	}
	testutil.Eventually(t, 10*time.Second, "walk test timed out", func() bool {
		_, info := r.get(t, "/v1/tests")
		return info["running"] == nil
	})
	_, info = r.get(t, "/v1/tests")
	runs := info["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["result"] != "timed_out" || runs[1].(map[string]any)["test"] != "strobe" {
		t.Errorf("runs: %v", runs)
	}
	if running, idle := testing16(r); running != "" || !idle {
		t.Errorf("after the walk test: testing %q, idle %v", running, idle)
	}

	// A test is stopped when an area is set.
	if code, out := startTest("speaker", map[string]any{"code": "2468"}); code != 200 {
		t.Fatalf("start speaker: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	testutil.Eventually(t, 10*time.Second, "speaker stopped", func() bool {
		running, _ := testing16(r)
		return running == ""
	})
	testutil.Eventually(t, 5*time.Second, "run recorded", func() bool {
		_, info := r.get(t, "/v1/tests")
		runs := info["runs"].([]any)
		return info["running"] == nil && runs[0].(map[string]any)["result"] == "area_set"
	})
	if code, out := startTest("strobe", map[string]any{"code": "2468"}); code != 423 || out["code"] != "not_unset" {
		t.Errorf("start while set: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
}

// A key sequence that's wrong on the real panel stops before Yes, and the keypad is left idle.
func TestSystemTestUnexpectedScreen(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.NoUserMenu = true })
	code, out := r.call(t, "POST", "/v1/tests/bell/start", map[string]any{"code": "2468"}, token)
	if code != 409 || out["code"] != "not_started" {
		t.Fatalf("start: %d %v", code, out)
	}
	if slices.Contains(connectKeys(r), api.Keys["yes"]) {
		t.Error("Yes was pressed on a screen that didn't offer the user menu")
	}
	run := runOf(t, out)
	if run["result"] != "not_started" || len(run["screens"].([]any)) == 0 {
		t.Errorf("run: %v", run)
	}
	if running, idle := testing16(r); running != "" || !idle {
		t.Errorf("testing %q, idle %v", running, idle)
	}
}

// Loud tests aren't run in the quiet hours.
func TestSystemTestQuietHours(t *testing.T) {
	fastTests(t)
	api.QuietFrom, api.QuietTo = 0, 24
	r := start(t, false, "  tests: true")
	if code, out := r.call(t, "POST", "/v1/tests/bell/start", map[string]any{"code": "2468"}, token); code != 409 || out["code"] != "quiet_hours" {
		t.Errorf("bell at night: %d %v", code, out)
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Errorf("keys pressed: %d", len(k))
	}
	// The strobe isn't heard, and the speakers are indoors.
	for _, test := range []string{"strobe", "speaker"} {
		if code, out := r.call(t, "POST", "/v1/tests/"+test+"/start", map[string]any{"code": "2468"}, token); code != 200 {
			t.Errorf("%s at night: %d %v", test, code, out)
		}
		r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token)
	}
}

// Tests of sounders the house doesn't have aren't offered or run.
func TestSystemTestNotFitted(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true", "  tests_not_fitted: [strobe]")
	_, info := r.get(t, "/v1/tests")
	var keys []string
	for _, x := range info["tests"].([]any) {
		keys = append(keys, x.(map[string]any)["key"].(string))
	}
	if !slices.Equal(keys, []string{"bell", "speaker", "walk"}) {
		t.Errorf("tests offered: %v", keys)
	}
	for _, method := range []string{"keypad", "panel"} {
		if code, _ := r.call(t, "POST", "/v1/tests/strobe/start", map[string]any{"code": "2468", "method": method}, token); code != 404 {
			t.Errorf("strobe by %s: %d", method, code)
		}
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Errorf("keys pressed: %d", len(k))
	}
}

// The bell, strobe and speaker tests with the panel's test command: no keys, the area flag
// confirms it, and the stop isn't sent while an area is in alarm.
func TestSystemTestsByPanelCommand(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true")
	startTest := func(test string, body map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/tests/"+test+"/start", body, token)
	}
	sent := func() (tests [][]byte, keys int) {
		r.panel.Lock(func(p *fakepanel.Panel) { tests, keys = slices.Clone(p.Tests), len(p.Keys)+len(p.ConnectKeys) })
		return
	}
	if code, _ := startTest("walk", map[string]any{"code": "2468", "method": "panel"}); code != 400 {
		t.Errorf("walk by the panel's command: %d", code)
	}
	if code, _ := startTest("strobe", map[string]any{"code": "2468", "method": "radio"}); code != 400 {
		t.Errorf("unknown method: %d", code)
	}
	if code, out := startTest("strobe", map[string]any{"code": "1111", "method": "panel"}); code != 403 || out["code"] != "wrong_code" {
		t.Errorf("wrong code: %d %v", code, out)
	}
	if tests, _ := sent(); len(tests) != 0 {
		t.Fatalf("sent before the checks passed: %v", tests)
	}

	code, out := startTest("strobe", map[string]any{"code": "2468", "method": "panel", "by": "Dan"})
	if code != 200 || runOf(t, out)["method"] != "panel" {
		t.Fatalf("start strobe: %d %v", code, out)
	}
	if tests, keys := sent(); !slices.EqualFunc(tests, [][]byte{{1, 1}}, slices.Equal) || keys != 0 {
		t.Errorf("sent %v and %d keys", tests, keys)
	}
	code, out = r.call(t, "POST", "/v1/tests/stop", map[string]any{"by": "Dan"}, token)
	if code != 200 || runOf(t, out)["result"] != "stopped" {
		t.Fatalf("stop: %d %v", code, out)
	}
	if tests, _ := sent(); len(tests) != 2 || !slices.Equal(tests[1], []byte{0, 0}) {
		t.Errorf("sent %v", tests)
	}

	// An alarm stops the run, but not the test: the stop would silence the alarm.
	if code, out := startTest("speaker", map[string]any{"code": "2468", "method": "panel"}); code != 200 {
		t.Fatalf("start speaker: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Alarm = true })
	testutil.Eventually(t, 10*time.Second, "run ended", func() bool {
		_, info := r.get(t, "/v1/tests")
		return info["running"] == nil
	})
	_, info := r.get(t, "/v1/tests")
	run := info["runs"].([]any)[0].(map[string]any)
	if run["result"] != "stop_failed" || !strings.Contains(run["message"].(string), "alarm") {
		t.Errorf("run: %v", run)
	}
	if tests, _ := sent(); len(tests) != 3 || !slices.Equal(tests[2], []byte{2, 0}) {
		t.Errorf("sent %v", tests)
	}
}
