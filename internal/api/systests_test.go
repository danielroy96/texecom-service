package api_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// fastTests shortens the system tests' waits for one test.
func fastTests(t *testing.T) {
	t.Helper()
	wait, every, retry := api.TestWait, api.TestCheckEvery, api.TestStopRetry
	api.TestWait, api.TestCheckEvery, api.TestStopRetry = 500*time.Millisecond, 100*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { api.TestWait, api.TestCheckEvery, api.TestStopRetry = wait, every, retry })
}

func runOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	run, ok := out["run"].(map[string]any)
	if !ok {
		t.Fatalf("no run in %v", out)
	}
	return run
}

// panelTesting is the area-1 test flags the panel's test command has set.
func panelTesting(r *rig) (n int) {
	r.panel.Lock(func(p *fakepanel.Panel) {
		for _, on := range p.PanelTests {
			if on {
				n++
			}
		}
	})
	return
}

// The panel's own tests, with its test command: no code and no keys, the area flag confirms the
// start and the stop, a second test waits, and setting an area stops a test.
func TestSystemTests(t *testing.T) {
	fastTests(t)
	off := start(t, false)
	if code, _ := off.call(t, "POST", "/v1/tests/strobe/start", map[string]any{}, token); code != 403 {
		t.Errorf("tests off: %d", code)
	}

	r := start(t, false, "  tests: true")
	// Zone 10 goes on soak test.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Mem[0x141+2*9] |= 0x04 })
	code, info := r.get(t, "/v1/tests")
	if code != 200 || info["enabled"] != true {
		t.Fatalf("GET /v1/tests: %d %v", code, info)
	}
	var keys []string
	for _, x := range info["tests"].([]any) {
		keys = append(keys, x.(map[string]any)["key"].(string))
	}
	if !slices.Equal(keys, []string{"bell", "strobe", "speaker", "panel_outputs", "digi_outputs"}) {
		t.Errorf("tests offered: %v", keys)
	}
	soak := info["soak"].(map[string]any)
	zones := soak["zones"].([]any)
	if len(zones) != 1 || zones[0].(map[string]any)["name"] != "Living Room" || soak["days"] == nil {
		t.Errorf("soak: %v", soak)
	}

	startTest := func(test string, body map[string]any) (int, map[string]any) {
		return r.call(t, "POST", "/v1/tests/"+test+"/start", body, token)
	}
	sent := func() (tests [][]byte, keys int) {
		r.panel.Lock(func(p *fakepanel.Panel) { tests, keys = slices.Clone(p.Tests), len(p.Keys)+len(p.ConnectKeys) })
		return
	}
	for _, test := range []string{"fire", "walk"} {
		if code, _ := startTest(test, map[string]any{}); code != 404 {
			t.Errorf("%s: %d", test, code)
		}
	}
	if code, _ := startTest("bell", map[string]any{"seconds": 600}); code != 400 {
		t.Errorf("too long: %d", code)
	}
	if tests, _ := sent(); len(tests) != 0 {
		t.Fatalf("sent before the checks passed: %v", tests)
	}

	before := time.Now().Truncate(time.Second)
	code, out := startTest("strobe", map[string]any{"by": "Alex", "seconds": 30})
	if code != 200 {
		t.Fatalf("start strobe: %d %v", code, out)
	}
	run := runOf(t, out)
	started, _ := time.Parse(time.RFC3339, run["started"].(string))
	ends, _ := time.Parse(time.RFC3339, run["ends"].(string))
	if started.Before(before) || ends.Sub(started) != 30*time.Second || run["by"] != "Alex" || run["user"] != nil {
		t.Errorf("run: %v", run)
	}
	if tests, keys := sent(); !slices.EqualFunc(tests, [][]byte{{1, 1}}, slices.Equal) || keys != 0 {
		t.Errorf("sent %v and %d keys", tests, keys)
	}
	if panelTesting(r) != 1 {
		t.Fatal("the panel isn't testing the strobe")
	}
	if code, out := startTest("bell", map[string]any{}); code != 409 || out["code"] != "running" {
		t.Errorf("a second test: %d %v", code, out)
	}
	_, info = r.get(t, "/v1/tests")
	if running := info["running"].(map[string]any); running["test"] != "strobe" || running["by"] != "Alex" {
		t.Errorf("running: %v", running)
	}
	b, _ := json.Marshal(info)
	if strings.Contains(string(b), "Fake Panel") {
		t.Errorf("the banner was served: %s", b)
	}

	code, out = r.call(t, "POST", "/v1/tests/stop", map[string]any{"by": "Alex"}, token)
	if code != 200 || runOf(t, out)["result"] != "stopped" || runOf(t, out)["stopped_by"] != "Alex" {
		t.Fatalf("stop: %d %v", code, out)
	}
	if tests, _ := sent(); len(tests) != 2 || !slices.Equal(tests[1], []byte{0, 0}) || panelTesting(r) != 0 {
		t.Errorf("sent %v", tests)
	}
	if code, out := r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token); code != 409 || out["code"] != "not_running" {
		t.Errorf("stop again: %d %v", code, out)
	}

	// A test ends by itself when its time is up.
	if code, out := startTest("bell", map[string]any{"seconds": 5}); code != 200 {
		t.Fatalf("start bell: %d %v", code, out)
	}
	testutil.Eventually(t, 10*time.Second, "bell test timed out", func() bool {
		_, info := r.get(t, "/v1/tests")
		return info["running"] == nil
	})
	_, info = r.get(t, "/v1/tests")
	runs := info["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["result"] != "timed_out" || runs[1].(map[string]any)["test"] != "strobe" || panelTesting(r) != 0 {
		t.Errorf("runs: %v", runs)
	}

	// A test is stopped when an area is set.
	if code, out := startTest("speaker", map[string]any{}); code != 200 {
		t.Fatalf("start speaker: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	testutil.Eventually(t, 10*time.Second, "run recorded", func() bool {
		_, info := r.get(t, "/v1/tests")
		runs := info["runs"].([]any)
		return info["running"] == nil && runs[0].(map[string]any)["result"] == "area_set"
	})
	if panelTesting(r) != 0 {
		t.Error("the speaker test wasn't stopped")
	}
	if code, out := startTest("strobe", map[string]any{}); code != 423 || out["code"] != "not_unset" {
		t.Errorf("start while set: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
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
	if !slices.Equal(keys, []string{"bell", "speaker", "panel_outputs", "digi_outputs"}) {
		t.Errorf("tests offered: %v", keys)
	}
	if code, _ := r.call(t, "POST", "/v1/tests/strobe/start", map[string]any{}, token); code != 404 {
		t.Errorf("strobe: %d", code)
	}
}

// The stop isn't sent while an area is in alarm: it would silence the alarm too.
func TestSystemTestAlarm(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true")
	if code, out := r.call(t, "POST", "/v1/tests/speaker/start", map[string]any{}, token); code != 200 {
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
	var tests [][]byte
	r.panel.Lock(func(p *fakepanel.Panel) { tests = slices.Clone(p.Tests) })
	if len(tests) != 1 || !slices.Equal(tests[0], []byte{2, 5}) { // the advisory volume, 6
		t.Errorf("sent %v", tests)
	}
	// No test starts while the last one is still to be stopped.
	if code, out := r.call(t, "POST", "/v1/tests/strobe/start", map[string]any{}, token); code != 409 || out["code"] != "running" {
		t.Errorf("start before the stop: %d %v", code, out)
	}
	// Once the alarm is dealt with, the stop is sent: the panel never stops a test by itself.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Alarm = false })
	testutil.Eventually(t, 10*time.Second, "test stopped", func() bool { return panelTesting(r) == 0 })
	testutil.Eventually(t, 10*time.Second, "tests can start again", func() bool {
		code, _ := r.call(t, "POST", "/v1/tests/strobe/start", map[string]any{}, token)
		return code == 200
	})
	r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token)
}

// The speaker test sends the advisory volume, and the stop puts the advisory volume back into
// the speaker's live volume (the V6.06.03 firmware's test sets it).
func TestSpeakerTestVolume(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true")
	volume := func() (v byte) { r.panel.Lock(func(p *fakepanel.Panel) { v = p.Live[0x3909] }); return }
	_, info := r.get(t, "/v1/tests")
	for _, x := range info["tests"].([]any) {
		if x := x.(map[string]any); x["key"] == "speaker" && (x["volume"] != nil || x["default_volume"] != nil) {
			t.Errorf("speaker: %v", x)
		}
	}
	code, out := r.call(t, "POST", "/v1/tests/speaker/start", map[string]any{}, token)
	if code != 200 || runOf(t, out)["volume"] != nil {
		t.Fatalf("start: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Live[0x3909] = 0 })
	if code, out := r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token); code != 200 || out["ok"] != true {
		t.Fatalf("stop: %d %v", code, out)
	}
	if v := volume(); v != 5 {
		t.Errorf("volume after: %d, want the advisory volume's 5", v)
	}
}

// Where V6.06.03 keeps the speaker's volume is known from its firmware alone, so nothing is written
// there: the test itself set the advisory volume. Where the tests show isn't known at all on the
// Elite 48's V6.06.02, so none are offered.
func TestPanelTestsByFirmware(t *testing.T) {
	fastTests(t)
	r := startPanel(t, func(p *fakepanel.Panel) { p.Identify("Elite 64     ENG->SW V6.06.03LS1") }, nil, false, "  tests: true")
	for _, c := range []struct {
		test string
		body map[string]any
	}{{"speaker", map[string]any{}}, {"digi_outputs", map[string]any{"outputs": []int{2}}}} {
		if code, out := r.call(t, "POST", "/v1/tests/"+c.test+"/start", c.body, token); code != 200 {
			t.Fatalf("%s: %d %v", c.test, code, out)
		}
		if code, out := r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token); code != 200 || out["ok"] != true {
			t.Fatalf("stop %s: %d %v", c.test, code, out)
		}
	}
	r.panel.Lock(func(p *fakepanel.Panel) {
		if v := p.Live[0x3907]; v != 5 || len(p.LiveWrites) != 0 {
			t.Errorf("volume %d, live writes %v", v, p.LiveWrites)
		}
	})

	r = startPanel(t, func(p *fakepanel.Panel) { p.Identify("Elite 48     ENG->SW V6.06.02LS1") }, nil, false, "  tests: true")
	if _, info := r.get(t, "/v1/tests"); len(info["tests"].([]any)) != 0 {
		t.Errorf("Elite 48 V6.06.02 is offered %v", info["tests"])
	}
	if code, _ := r.call(t, "POST", "/v1/tests/speaker/start", map[string]any{}, token); code != 503 {
		t.Errorf("Elite 48 V6.06.02 started a test: %d", code)
	}
}

// The output tests switch the outputs chosen, named by what they're programmed to do.
func TestOutputTests(t *testing.T) {
	fastTests(t)
	r := start(t, false, "  tests: true")
	live := func(addr int) (v byte) { r.panel.Lock(func(p *fakepanel.Panel) { v = p.Live[addr] }); return }
	_, info := r.get(t, "/v1/tests")
	for _, x := range info["tests"].([]any) {
		x := x.(map[string]any)
		if x["key"] != "panel_outputs" {
			continue
		}
		outs := x["outputs"].([]any)
		if len(outs) != 2 || outs[0].(map[string]any)["function"] != "Area: Bell SAB" || x["outside"] != true {
			t.Errorf("panel outputs: %v", x)
		}
	}
	for _, bad := range [][]int{nil, {3}, {0}, {1, 1}} {
		if code, _ := r.call(t, "POST", "/v1/tests/panel_outputs/start", map[string]any{"outputs": bad}, token); code != 400 {
			t.Errorf("outputs %v: %d", bad, code)
		}
	}
	if code, _ := r.call(t, "POST", "/v1/tests/panel_outputs/start", map[string]any{"outputs": []int{1}, "seconds": 600}, token); code != 400 {
		t.Errorf("by the keypad: %d", code)
	}
	if code, _ := r.call(t, "POST", "/v1/tests/bell/start", map[string]any{"outputs": []int{1}}, token); code != 400 {
		t.Errorf("bell with outputs: %d", code)
	}
	code, out := r.call(t, "POST", "/v1/tests/digi_outputs/start", map[string]any{"outputs": []int{8, 2}}, token)
	if code != 200 || !slices.Equal(runOf(t, out)["outputs"].([]any), []any{2.0, 8.0}) {
		t.Fatalf("start: %d %v", code, out)
	}
	if live(0x38F9) != 1 || live(0x3952) != 0x82 {
		t.Errorf("running %#x, outputs %#x", live(0x38F9), live(0x3952))
	}
	if code, out := r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token); code != 200 || out["ok"] != true {
		t.Fatalf("stop: %d %v", code, out)
	}
	if live(0x38F9) != 0 {
		t.Errorf("still running: %#x", live(0x38F9))
	}
	var tests [][]byte
	r.panel.Lock(func(p *fakepanel.Panel) { tests = slices.Clone(p.Tests) })
	if !slices.EqualFunc(tests, [][]byte{{4, 0x82}, {0, 0}}, slices.Equal) {
		t.Errorf("sent %v", tests)
	}
	if code, out := r.call(t, "POST", "/v1/tests/panel_outputs/start", map[string]any{"outputs": []int{2}}, token); code != 200 || live(0x3951) != 2 {
		t.Fatalf("panel output 2: %d %v %#x", code, out, live(0x3951))
	}
	r.call(t, "POST", "/v1/tests/stop", map[string]any{}, token)
}

// A panel test under way when the service stopped is stopped when it starts again.
func TestLeftoverPanelTest(t *testing.T) {
	fastTests(t)
	dir := t.TempDir()
	runs, err := history.OpenTestRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := runs.SetRunning(map[string]any{"key": "speaker", "restore_volume": 5,
		"run": map[string]any{"test": "speaker", "label": "Speaker test", "method": "panel", "running": true, "screens": []any{}}}); err != nil {
		t.Fatal(err)
	}
	runs.Close()
	rigDataDir = dir
	t.Cleanup(func() { rigDataDir = "" })
	// The test left the speaker quiet.
	r := startPanel(t, func(p *fakepanel.Panel) { p.Live[0x3909] = 0 }, fastHistory, false, "  tests: true")
	testutil.Eventually(t, 10*time.Second, "leftover stopped", func() bool {
		_, info := r.get(t, "/v1/tests")
		list, _ := info["runs"].([]any)
		return len(list) == 1 && list[0].(map[string]any)["result"] == "interrupted"
	})
	var tests [][]byte
	var vol byte
	r.panel.Lock(func(p *fakepanel.Panel) { tests, vol = slices.Clone(p.Tests), p.Live[0x3909] })
	if !slices.EqualFunc(tests, [][]byte{{0, 0}}, slices.Equal) || vol != 5 {
		t.Errorf("sent %v, volume %d", tests, vol)
	}
	if again, _ := history.OpenTestRuns(dir); again.Running() != nil {
		t.Error("the record wasn't cleared")
	}
}
