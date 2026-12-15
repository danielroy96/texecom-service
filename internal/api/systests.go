package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/display"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// The panel's own tests from the app (alarm roadmap 16), behind gateway.tests.
//
//	GET  /v1/tests                what can run, what's running, recent runs, and soak test
//	POST /v1/tests/{test}/start   {"code": "1234", "seconds": 60, "by": "<who>", "method": "panel",
//	                              "volume": 6, "outputs": [1, 2]}
//	POST /v1/tests/stop           {"by": "<who>"}
//
// The bell, strobe, speaker, panel outputs and digi outputs tests run with the panel's own test
// command (udl.TestRequest: UDL T, as the keypad's System Tests sets the same RAM), the default
// where the memory map knows where the panel shows them (memmap.PanelTestsLive). The checks come
// first (the code, every area unset). A run starts once the panel shows it running
// (the test's area flag for area 1, or its output test bit) and stops with the command's stop,
// which the service has to send: the panel never stops it. That stop clears every area's bell,
// strobe and speaker flags and the output tests, so it isn't sent while an area is in alarm: it
// would silence the alarm too. The speaker test plays at a chosen volume (1-8, by default the
// advisory volume), which the panel keeps for every advisory tone until an area is unset, so the
// stop writes the advisory volume back. A run under way is kept on disk (history.TestRuns), and a
// service that restarts sends the stop when it comes back.
//
// The walk test (and, with {"method": "keypad"}, the bell, strobe and speaker) runs from the user
// menu at the virtual keypad, as the user guide (INS555) describes: a code with System Tests,
// Menu, Yes for the user menu, then 4 (System Tests) or 5 (Walk Test) and Yes. Inside System
// Tests it presses Down until the screen names the test (Bell, Strobe, Speaker), then Yes.
//
// Every key after the code waits on the screen: the service reads it back and only goes on when
// it shows what's expected, so a sequence that's wrong on the real panel stops at the first
// surprise instead of pressing Yes on the wrong screen. Yes is never pressed unless the screen
// names the user menu or the test. What each screen showed is kept with the run (the screens,
// never the keys), so the sequence can be fixed from a failed try.
//
// A run stops when asked, when its time is up (default and most per test), or when any area
// stops being unset. Stopping presses Menu until the keypad is back at its idle screen (the
// banner, compared but never logged), then Reset, which the user guide uses to return.
//
// The panel's Redcare outputs test (T sub-code 5) and its digi channels test (keypad only) aren't
// offered: both signal the alarm receiving centre.

// sysTest is one of the panel's tests.
type sysTest struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Help  string `json:"help"`
	// Outside: heard or seen outside the house (bell, strobe). Loud: heard (bell, speaker).
	Outside bool `json:"outside"`
	Loud    bool `json:"loud"`
	// Default and Max are how long it runs, in seconds.
	Default int `json:"default_seconds"`
	Max     int `json:"max_seconds"`
	// Item is the user menu item, and Want what the screen shows once it's chosen.
	Item string `json:"-"`
	Want string `json:"-"`
	// Seek, inside System Tests: press Down until the screen shows it.
	Seek string `json:"-"`
	// Flag is the area flag that shows it running, or -1 when there isn't one.
	Flag int `json:"-"`
	// Panel is the panel's test command for it (sub-code, argument), when it has one. PanelFlag
	// is the area flag (area 1's) that shows it running, or -1: RunningBit in
	// memmap.PanelTestsLive.Running does.
	Panel      []byte `json:"-"`
	PanelFlag  int    `json:"-"`
	RunningBit byte   `json:"-"`
	// Volume: it takes a volume, 1-8 (the speaker).
	Volume bool `json:"volume"`
	// Outputs: an output test, of these outputs (items of the outputs resource).
	Outputs *outputSet `json:"-"`
	// Methods are how it can run: "panel" when it has Panel, "keypad" when it has Item.
	Methods []string `json:"methods"`
}

// outputSet is a run of outputs: First is the first one's item in the outputs resource.
type outputSet struct {
	Label        string
	First, Count int
}

// SystemTests are the tests the app can run, in the order it lists them.
var SystemTests = []sysTest{
	{Key: "bell", Label: "Bell test", Outside: true, Loud: true, Default: 15, Max: 60, Item: "4", Want: "test", Seek: "bell", Flag: -1,
		Panel: []byte{udl.TestBell, 0}, PanelFlag: connect.FlagBellSAB, Methods: []string{"keypad", "panel"},
		Help: "Sounds the external bell. It's loud and heard by the neighbours: only with you there, at a sensible time."},
	{Key: "strobe", Label: "Strobe test", Outside: true, Default: 30, Max: 120, Item: "4", Want: "test", Seek: "strobe", Flag: -1,
		Panel: []byte{udl.TestBell, 1}, PanelFlag: connect.FlagStrobe, Methods: []string{"keypad", "panel"},
		Help: "Flashes the bell box's strobe. Seen from the street."},
	{Key: "speaker", Label: "Speaker test", Loud: true, Default: 15, Max: 60, Item: "4", Want: "test", Seek: "speaker", Flag: -1,
		Panel: []byte{udl.TestSpeaker, 0}, PanelFlag: connect.FlagInternalAlarm, Volume: true, Methods: []string{"keypad", "panel"},
		Help: "Sounds the panel's loudspeakers indoors, at the volume you choose."},
	{Key: "panel_outputs", Label: "Panel outputs test", Outside: true, Loud: true, Default: 10, Max: 60, Flag: -1,
		Panel: []byte{udl.TestPanelOutputs, 0}, PanelFlag: -1, RunningBit: 1 << 1, Outputs: &outputSet{"Panel output", 1, 2}, Methods: []string{"panel"},
		Help: "Switches on the panel's own outputs you choose, whatever they're programmed for. Output 1 drives the bell."},
	{Key: "digi_outputs", Label: "Digi outputs test", Default: 30, Max: 300, Flag: -1,
		Panel: []byte{udl.TestDigiOutputs, 0}, PanelFlag: -1, RunningBit: 1 << 0, Outputs: &outputSet{"Digi output", 3, 8}, Methods: []string{"panel"},
		Help: "Switches on the digi outputs you choose, whatever they're programmed for: anything wired to them (a communicator, a relay) acts as if they'd triggered."},
	{Key: "walk", Label: "Walk test", Default: 600, Max: 1800, Item: "5", Want: "walk", Flag: connect.FlagWalkTest, Methods: []string{"keypad"},
		Help: "The panel's own walk test: each zone chimes the first time it opens, and the panel logs the start and end. The app's Walk test page does the same without the tones."},
}

// Timings for the keypad: how long a screen has to show what's expected, and how often a running
// test is checked.
var (
	TestScreenWait = 3 * time.Second
	TestCheckEvery = 2 * time.Second
	// SeekMax is how many times Down is pressed looking for a test in System Tests.
	SeekMax = 12
)

// TestScreen is one keypad screen seen during a run.
type TestScreen struct {
	Step  string    `json:"step"`
	Lines [2]string `json:"lines"`
	At    string    `json:"at"`
}

// TestRun is one run of a test: what's served, and kept in tests.jsonl.
type TestRun struct {
	Test      string       `json:"test"`
	Label     string       `json:"label"`
	By        string       `json:"by,omitempty"`
	Method    string       `json:"method,omitempty"`  // "panel" for the panel's test command; empty, the keypad
	Volume    int          `json:"volume,omitempty"`  // the speaker test's volume, 1-8
	Outputs   []int        `json:"outputs,omitempty"` // an output test's outputs
	User      string       `json:"user,omitempty"`    // whose code
	Started   string       `json:"started"`
	Ends      string       `json:"ends,omitempty"` // when it times out
	Ended     string       `json:"ended,omitempty"`
	Running   bool         `json:"running"`
	Result    string       `json:"result,omitempty"` // "stopped", "timed_out", "area_set", "not_started", "stop_failed"
	Message   string       `json:"message,omitempty"`
	Screens   []TestScreen `json:"screens"`
	StoppedBy string       `json:"stopped_by,omitempty"`
}

// testRun is the running test.
type testRun struct {
	def  sysTest
	run  TestRun
	idle string // the idle screen's first line (the banner): compared, never logged or served
	stop chan string
	done chan struct{}
	// arg is the panel test command's argument, and restore the speaker volume (0-7) to write
	// back once it stops, or -1.
	arg     byte
	restore int
}

// pendingTest is a panel test under way, as kept on disk (history.TestRuns.SetRunning).
type pendingTest struct {
	Run     TestRun `json:"run"`
	Key     string  `json:"key"`
	Restore int     `json:"restore_volume"`
}

func findTest(key string) (sysTest, bool) {
	for _, t := range SystemTests {
		if t.Key == key {
			return t, true
		}
	}
	return sysTest{}, false
}

func (s *Server) getTests(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s.testMu.Lock()
	var running any
	if s.testRun != nil {
		run := s.testRun.run
		run.Screens = slices.Clone(run.Screens)
		running = run
	}
	var runs any = append([]TestRun{}, s.testRuns...)
	s.testMu.Unlock()
	if s.History != nil && s.History.Tests != nil {
		runs = s.History.Tests.List()
	} else {
		list := runs.([]TestRun)
		slices.Reverse(list)
		runs = list
	}
	soak, err := s.soakStatus(ctx)
	out := map[string]any{"enabled": s.gw.Tests, "tests": s.testViews(ctx), "running": running, "runs": runs}
	if err != nil {
		out["soak"] = map[string]any{"error": errText(err)}
	} else {
		out["soak"] = soak
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// testView is a test as GET /v1/tests serves it: the methods this panel has, an output test's
// outputs, and the speaker's default volume.
type testView struct {
	sysTest
	Outputs       []testOutput `json:"outputs,omitempty"`
	DefaultVolume int          `json:"default_volume,omitempty"`
}

// testOutput is one output an output test can switch: its number in the test, and what it's
// programmed to do.
type testOutput struct {
	Number   int    `json:"number"`
	Label    string `json:"label"`
	Function string `json:"function,omitempty"`
}

// panelTests is where live memory shows the panel's own tests, or nil when it isn't known (then
// the service doesn't send them).
func (s *Server) panelTests() *memmap.PanelTestsLive {
	if s.mem == nil {
		return nil
	}
	m, err := s.memmap()
	if err != nil {
		return nil
	}
	return m.PanelTests
}

// methods are the ways def can run on this panel.
func (s *Server) methods(def sysTest) []string {
	if s.panelTests() != nil {
		return def.Methods
	}
	return slices.DeleteFunc(slices.Clone(def.Methods), func(m string) bool { return m == "panel" })
}

func (s *Server) testViews(ctx context.Context) []testView {
	out := []testView{}
	var outputs map[int]map[string]any
	for _, def := range SystemTests {
		if slices.Contains(s.gw.TestsNotFitted, def.Key) {
			continue
		}
		v := testView{sysTest: def}
		v.Methods = s.methods(def)
		if len(v.Methods) == 0 {
			continue
		}
		if def.Outputs != nil {
			if outputs == nil {
				outputs, _ = s.configItems(ctx, "outputs")
			}
			for i := range def.Outputs.Count {
				o := testOutput{Number: i + 1, Label: fmt.Sprintf("%s %d", def.Outputs.Label, i+1)}
				o.Function, _ = outputs[def.Outputs.First+i]["function"].(string)
				v.Outputs = append(v.Outputs, o)
			}
		}
		if def.Volume {
			if vol, err := s.advisoryVolume(ctx); err == nil {
				v.DefaultVolume = vol + 1
			}
		}
		out = append(out, v)
	}
	return out
}

// advisoryVolume is the panel's advisory volume as the speaker's live volume holds it, 0-7.
func (s *Server) advisoryVolume(ctx context.Context) (int, error) {
	opts, err := s.configItems(ctx, "system_options")
	if err != nil {
		return 0, err
	}
	switch v := opts[1]["advisory_volume"].(type) {
	case int:
		return min(max(v-1, 0), 7), nil
	case float64:
		return min(max(int(v)-1, 0), 7), nil
	}
	return 0, errors.New("the advisory volume isn't known")
}

// soakStatus says which zones go on soak test (the On test attribute), for how long, whether
// each area has zones on test or a failure now (area flags), each zone's failed-test state, and
// the recent soak test and walk test events from the archive.
func (s *Server) soakStatus(ctx context.Context) (map[string]any, error) {
	zones, err := s.configItems(ctx, "zones")
	if err != nil {
		return nil, err
	}
	_, states := s.panel.Zones()
	onTest := []map[string]any{}
	for _, n := range numbers(zones) {
		v := zones[n]
		attrs, _ := v["attributes_2"].([]int)
		if t, _ := v["type"].(int); t == 0 || !slices.Contains(attrs, 3) { // On test
			continue
		}
		z := map[string]any{"number": n, "name": v["name"]}
		if st, ok := states[n]; ok {
			z["failed"] = st.FailedTest()
		}
		onTest = append(onTest, z)
	}
	out := map[string]any{"zones": onTest}
	if timers, err := s.configItems(ctx, "system_timers"); err == nil {
		out["days"] = timers[1]["soak_test"]
	}
	if flags, err := s.panel.AreaFlagsNow(ctx, link.Normal); err == nil && flags.Complete() {
		areas := map[string]any{}
		for a := 1; a <= s.panel.AreaCount(); a++ {
			areas[fmt.Sprint(a)] = map[string]bool{"on_test": flags.Has(connect.FlagOnTest, a),
				"test_fail": flags.Has(connect.FlagTestFail, a), "walk_test": flags.Has(connect.FlagWalkTest, a)}
		}
		out["areas"] = areas
	}
	if s.History != nil {
		page := s.History.Logs.Find(history.Query{Codes: []int{71, 74}, Limit: 20})
		out["events"] = page.Entries
	}
	return out, nil
}

func numbers[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// errTestStep is a keypad screen that wasn't what the sequence expected.
var errTestStep = errors.New("the keypad didn't show what was expected")

func (s *Server) startTest(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Tests {
		return httpError{http.StatusForbidden, "tests from the app are turned off (gateway.tests)", nil}
	}
	def, ok := findTest(r.PathValue("test"))
	if !ok {
		return httpError{http.StatusNotFound, "no such test", nil}
	}
	if slices.Contains(s.gw.TestsNotFitted, def.Key) {
		return httpError{http.StatusNotFound, strings.ToLower(def.Label) + ": not fitted here (gateway.tests_not_fitted)", nil}
	}
	var body struct {
		Code    string `json:"code"`
		Seconds int    `json:"seconds"`
		By      string `json:"by"`
		Method  string `json:"method"`
		Volume  int    `json:"volume"`
		Outputs []int  `json:"outputs"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	// The panel's test command when this panel has it, else the keypad.
	methods := s.methods(def)
	if body.Method == "" && len(methods) > 0 {
		body.Method = methods[0]
		if slices.Contains(methods, "panel") {
			body.Method = "panel"
		}
	}
	if body.Method != "keypad" && body.Method != "panel" {
		return httpError{http.StatusBadRequest, `method is "keypad" or "panel"`, nil}
	}
	if !slices.Contains(methods, body.Method) {
		return httpError{http.StatusBadRequest, fmt.Sprintf("%s doesn't run with the %s on this panel", def.Label, map[string]string{"keypad": "keypad", "panel": "panel's test command"}[body.Method]), nil}
	}
	panelMethod := body.Method == "panel"
	var arg byte
	if panelMethod {
		arg = def.Panel[1]
	}
	if body.Volume != 0 && (!def.Volume || !panelMethod) {
		return httpError{http.StatusBadRequest, "only the speaker test, with the panel's test command, takes a volume", nil}
	}
	if body.Volume != 0 && (body.Volume < 1 || body.Volume > 8) {
		return httpError{http.StatusBadRequest, "volume is 1 to 8", nil}
	}
	if def.Outputs == nil && len(body.Outputs) > 0 {
		return httpError{http.StatusBadRequest, def.Label + " doesn't take outputs", nil}
	}
	if def.Outputs != nil {
		if len(body.Outputs) == 0 {
			return httpError{http.StatusBadRequest, "choose the outputs to test", nil}
		}
		for _, o := range body.Outputs {
			if o < 1 || o > def.Outputs.Count || arg&(1<<(o-1)) != 0 {
				return httpError{http.StatusBadRequest, fmt.Sprintf("outputs are 1 to %d, each once", def.Outputs.Count), nil}
			}
			arg |= 1 << (o - 1)
		}
	}
	if !codeFormat.MatchString(body.Code) {
		return httpError{http.StatusBadRequest, "a code is 4 to 6 digits", nil}
	}
	seconds := def.Default
	if body.Seconds != 0 {
		seconds = body.Seconds
	}
	if seconds < 5 || seconds > def.Max {
		return httpError{http.StatusBadRequest, fmt.Sprintf("seconds must be 5 to %d", def.Max), nil}
	}
	if s.display == nil && !panelMethod {
		return httpError{http.StatusServiceUnavailable, "the keypad's screen can't be read", nil}
	}
	by := who(body.By)
	if wait := s.Guard.Wait(); wait > 0 {
		return lockedOut(wait)
	}
	s.testMu.Lock()
	busy := s.testRun != nil
	s.testMu.Unlock()
	if busy {
		return httpError{http.StatusConflict, "a test is already running: stop it first", map[string]any{"code": CodeRunning}}
	}
	if s.leftover.Load() {
		return httpError{http.StatusConflict, "a test from before the service restarted is still being stopped", map[string]any{"code": CodeRunning}}
	}
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	// Again under the action lock: another start may have got in since.
	s.testMu.Lock()
	busy = s.testRun != nil
	s.testMu.Unlock()
	if busy {
		return httpError{http.StatusConflict, "a test is already running: stop it first", map[string]any{"code": CodeRunning}}
	}
	ctx := r.Context()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle {
		return httpError{http.StatusLocked, "tests only run while every area is unset", map[string]any{"code": CodeNotUnset}}
	}
	user, err := s.guardedCode("that code can't run system tests", func() (codeUser, error) {
		return s.checkCodeFor(ctx, body.Code, nil, "config", configSystemTests, "test")
	}, func() { s.log.Warn("test from the app refused: code not accepted", "test", def.Key, "by", by) })
	if err != nil {
		return err
	}

	now := time.Now()
	tr := &testRun{def: def, stop: make(chan string, 1), done: make(chan struct{}), arg: arg, restore: -1,
		run: TestRun{Test: def.Key, Label: def.Label, By: by, User: user.name, Started: now.UTC().Format(time.RFC3339),
			Running: true, Screens: []TestScreen{}}}
	if def.Outputs != nil {
		tr.run.Outputs = slices.Sorted(slices.Values(body.Outputs))
	}
	start := func() error { return s.testSequence(ctx, tr, body.Code) }
	if panelMethod {
		tr.run.Method = "panel"
		if def.Volume {
			vol, err := s.advisoryVolume(ctx)
			if err != nil {
				return httpError{http.StatusServiceUnavailable, "couldn't read the advisory volume, which the speaker test puts back: " + err.Error(), nil}
			}
			tr.restore = vol
			tr.arg = byte(vol)
			if body.Volume != 0 {
				tr.arg = byte(body.Volume - 1)
			}
			tr.run.Volume = int(tr.arg) + 1
		}
		start = func() error { return s.startPanelTest(ctx, tr) }
	} else {
		before, err := s.display.Read(ctx)
		if err != nil {
			return httpError{http.StatusServiceUnavailable, "couldn't read the keypad's screen: " + err.Error(), nil}
		}
		tr.idle = before.Lines[0]
	}

	if err := start(); err != nil {
		tr.run.Running = false
		tr.run.Result = "not_started"
		tr.run.Message = err.Error()
		left := s.endTest(tr)
		tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
		if !left && panelMethod {
			tr.run.Message += "; the stop wasn't confirmed: check the test isn't still running"
		} else if !left {
			tr.run.Message += "; the keypad didn't go back to its idle screen"
		}
		s.keepRun(tr.run)
		s.log.Warn("test from the app didn't start", "test", def.Key, "err", err, "by", by)
		code := http.StatusConflict
		if !errors.Is(err, errTestStep) {
			code = http.StatusServiceUnavailable
		}
		return httpError{code, "the test didn't start: " + err.Error(),
			map[string]any{"code": CodeNotStarted, "run": tr.run}}
	}
	tr.run.Ends = now.Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339)
	s.testMu.Lock()
	s.testRun = tr
	s.testMu.Unlock()
	s.log.Info("test started from the app", "test", def.Key, "method", body.Method, "seconds", seconds, "user", user.number, "user_name", user.name, "by", by)
	go s.watchTest(tr, now.Add(time.Duration(seconds)*time.Second))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "run": tr.run})
	return nil
}

// testSequence takes the virtual keypad from idle to the running test, checking the screen
// after each key.
func (s *Server) testSequence(ctx context.Context, tr *testRun, code string) error {
	def := tr.def
	kctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// The code, then Menu until the screen offers the user menu (it may offer the arming menu
	// first). Yes is only pressed on that screen.
	if err := s.pressKeys(kctx, append(codeKeys(code), Keys["menu"]), nil); err != nil {
		return fmt.Errorf("couldn't press the keys: %w", err)
	}
	found := false
	for i := 0; i < 3; i++ {
		scr, err := s.testScreen(kctx, tr, "menu", func(sc string) bool { return strings.Contains(sc, "user") }, i < 2)
		if err != nil {
			return err
		}
		if strings.Contains(scr, "user") {
			found = true
			break
		}
		if i < 2 {
			if err := s.pressKeys(kctx, []byte{Keys["menu"]}, nil); err != nil {
				return fmt.Errorf("couldn't press Menu: %w", err)
			}
		}
	}
	if !found {
		return fmt.Errorf("%w: the user menu wasn't offered", errTestStep)
	}
	// Into the user menu, then the item.
	if err := s.pressKeys(kctx, []byte{Keys["yes"]}, nil); err != nil {
		return err
	}
	if _, err := s.testScreen(kctx, tr, "user menu", nil, false); err != nil {
		return err
	}
	if err := s.pressKeys(kctx, codeKeys(def.Item), nil); err != nil {
		return err
	}
	if _, err := s.testScreen(kctx, tr, "item "+def.Item, contains(def.Want), false); err != nil {
		return err
	}
	if err := s.pressKeys(kctx, []byte{Keys["yes"]}, nil); err != nil {
		return err
	}
	scr, err := s.testScreen(kctx, tr, "opened", nil, false)
	if err != nil {
		return err
	}
	if def.Seek != "" {
		for i := 0; !strings.Contains(scr, def.Seek); i++ {
			if i == SeekMax {
				return fmt.Errorf("%w: no %q in System Tests", errTestStep, def.Seek)
			}
			if err := s.pressKeys(kctx, []byte{Keys["down"]}, nil); err != nil {
				return err
			}
			if scr, err = s.testScreen(kctx, tr, "down", nil, false); err != nil {
				return err
			}
		}
		if err := s.pressKeys(kctx, []byte{Keys["yes"]}, nil); err != nil {
			return err
		}
		_, err := s.testScreen(kctx, tr, "started", nil, false)
		return err
	}
	// Walk test: the panel may ask which areas first (all of the user's, already chosen).
	if strings.Contains(scr, "area") {
		if err := s.pressKeys(kctx, []byte{Keys["yes"]}, nil); err != nil {
			return err
		}
		if _, err := s.testScreen(kctx, tr, "areas", nil, false); err != nil {
			return err
		}
	}
	if def.Flag >= 0 {
		for deadline := time.Now().Add(TestScreenWait); ; {
			if f, err := s.panel.AreaFlagsNow(kctx, link.High); err == nil && f.Complete() && f.AnyArea(def.Flag) {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%w: the panel didn't report the %s running", errTestStep, strings.ToLower(def.Label))
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	return nil
}

// startPanelTest starts a test with the panel's test command and waits for the panel to show it
// running. The run is kept on disk first, so a service that restarts stops it.
func (s *Server) startPanelTest(ctx context.Context, tr *testRun) error {
	def := tr.def
	if err := s.keepPending(tr); err != nil {
		return fmt.Errorf("couldn't keep the run, so a restart could stop it: %w", err)
	}
	if err := s.mem.Test(ctx, def.Panel[0], tr.arg); err != nil {
		return fmt.Errorf("the panel didn't take the test command: %w", err)
	}
	for deadline := time.Now().Add(TestScreenWait); ; {
		if on, err := s.panelTestOn(ctx, def); err == nil && on {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: the panel didn't report the %s running", errTestStep, strings.ToLower(def.Label))
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// panelTestOn reports whether the panel shows def running: its area flag for area 1, or its
// output test bit.
func (s *Server) panelTestOn(ctx context.Context, def sysTest) (bool, error) {
	if def.PanelFlag >= 0 {
		f, err := s.panel.AreaFlagsNow(ctx, link.High)
		if err != nil {
			return false, err
		}
		if !f.Complete() {
			return false, errors.New("the area flags weren't all read")
		}
		return f.Has(def.PanelFlag, 1), nil
	}
	live := s.panelTests()
	if live == nil {
		return false, errors.New("where the panel shows its tests isn't known")
	}
	b, err := s.mem.ReadRaw(ctx, link.High, udl.Live, live.Running, 1)
	if err != nil {
		return false, err
	}
	return b[0]&def.RunningBit != 0, nil
}

// keepPending keeps a panel test on disk while it runs (history.TestRuns.SetRunning).
func (s *Server) keepPending(tr *testRun) error {
	if s.History == nil || s.History.Tests == nil {
		return nil
	}
	return s.History.Tests.SetRunning(pendingTest{Run: tr.run, Key: tr.def.Key, Restore: tr.restore})
}

func (s *Server) forgetPending() {
	if s.History == nil || s.History.Tests == nil {
		return
	}
	if err := s.History.Tests.ClearRunning(); err != nil {
		s.log.Warn("couldn't forget the panel test under way", "err", err)
	}
}

// stopPanelTest stops a test the panel's test command started, checks the panel shows it
// stopped, and puts the speaker's volume back. While an area is in alarm it sends nothing: the
// stop would silence that alarm's bell.
func (s *Server) stopPanelTest(tr *testRun) (bool, string) {
	ok, why := s.sendPanelStop(tr.def, tr.restore)
	if ok {
		s.forgetPending()
	}
	return ok, why
}

func (s *Server) sendPanelStop(def sysTest, restore int) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if f, err := s.panel.AreaFlagsNow(ctx, link.High); err != nil || !f.Complete() {
		return false, "couldn't read the area flags, so the test wasn't stopped: stop it at the keypad (System Tests)"
	} else if f.AnyArea(connect.FlagAlarm) {
		return false, "an alarm started, so the test wasn't stopped (that would silence the alarm too): stop it at the keypad (System Tests) once the alarm is dealt with"
	}
	if err := s.mem.Test(ctx, udl.TestStop, 0); err != nil {
		return false, "the panel didn't take the stop: " + err.Error()
	}
	for deadline := time.Now().Add(TestScreenWait); ; {
		if on, err := s.panelTestOn(ctx, def); err == nil && !on {
			break
		}
		if time.Now().After(deadline) {
			return false, "the panel still shows the test running: stop it at the keypad (System Tests)"
		}
		time.Sleep(300 * time.Millisecond)
	}
	if live := s.panelTests(); restore >= 0 && live != nil {
		if err := s.mem.WriteLive(ctx, live.Volume, []byte{byte(restore)}); err != nil {
			return false, "stopped, but the speaker's volume wasn't put back (" + err.Error() + "): unsetting an area puts it back"
		}
	}
	return true, ""
}

// StopLeftoverTests stops a panel test that was under way when the service last stopped: the
// panel never stops it by itself. Tests can't start until it's done.
func (s *Server) StopLeftoverTests(ctx context.Context) {
	if s.History == nil || s.History.Tests == nil {
		return
	}
	raw := s.History.Tests.Running()
	if raw == nil {
		return
	}
	var p pendingTest
	def, ok := sysTest{}, false
	if json.Unmarshal(raw, &p) == nil {
		def, ok = findTest(p.Key)
	}
	if !ok || def.Panel == nil {
		s.log.Warn("forgetting a panel test record that can't be read")
		s.forgetPending()
		return
	}
	s.leftover.Store(true)
	go func() {
		defer s.leftover.Store(false)
		for {
			s.actionMu.Lock()
			stopped, why := s.sendPanelStop(def, p.Restore)
			s.actionMu.Unlock()
			if stopped {
				break
			}
			s.log.Warn("couldn't stop the panel test left from before the restart yet", "test", def.Key, "why", why)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		run := p.Run
		run.Running, run.Result, run.Ended = false, "interrupted", time.Now().UTC().Format(time.RFC3339)
		run.Message = "the service restarted during the test, and stopped it when it came back"
		s.keepRun(run)
		s.forgetPending()
		s.log.Info("stopped a panel test left from before the restart", "test", def.Key)
	}()
}

// endTest ends a run, by its method, reporting whether it's over.
func (s *Server) endTest(tr *testRun) bool {
	if tr.run.Method == "panel" {
		ok, why := s.stopPanelTest(tr)
		if !ok {
			s.log.Warn("panel test not stopped", "test", tr.def.Key, "why", why)
		}
		return ok
	}
	return s.leaveTestMenu(tr)
}

// contains matches a screen (lower case) holding s.
func contains(s string) func(string) bool {
	return func(sc string) bool { return strings.Contains(sc, s) }
}

// testScreen reads the keypad's screen until want matches it (or once, with no want) and records
// it. A screen want doesn't match within TestScreenWait is an errTestStep, unless soft.
func (s *Server) testScreen(ctx context.Context, tr *testRun, step string, want func(string) bool, soft bool) (string, error) {
	time.Sleep(250 * time.Millisecond)
	var last display.Screen
	for deadline := time.Now().Add(TestScreenWait); ; {
		scr, err := s.display.Read(ctx)
		if err != nil {
			return "", fmt.Errorf("couldn't read the keypad's screen: %w", err)
		}
		last = scr
		text := strings.ToLower(scr.Lines[0] + " " + scr.Lines[1])
		if want == nil || want(text) || time.Now().After(deadline) {
			s.addScreen(tr, step, scr)
			if want != nil && !want(text) && !soft {
				return text, fmt.Errorf("%w after %s: %q", errTestStep, step, strings.TrimSpace(s.safeLines(tr, last).String()))
			}
			return text, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// screenLines joins a screen's lines for messages.
type screenLines [2]string

func (l screenLines) String() string {
	return strings.TrimSpace(l[0]) + " / " + strings.TrimSpace(l[1])
}

// safeLines is the screen as it can be served: the idle banner (the address) is blanked.
func (s *Server) safeLines(tr *testRun, scr display.Screen) screenLines {
	l := screenLines(scr.Lines)
	if tr.idle != "" && strings.TrimSpace(l[0]) != "" && l[0] == tr.idle {
		l[0] = "(idle screen)"
	}
	return l
}

// leaveTestMenu presses Menu until the keypad shows its idle screen again, then Reset if it
// still doesn't. It reports whether the idle screen came back.
func (s *Server) leaveTestMenu(tr *testRun) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	atIdle := func() bool {
		scr, err := s.display.Read(ctx)
		return err == nil && tr.idle != "" && scr.Lines[0] == tr.idle
	}
	for _, k := range []string{"menu", "menu", "menu", "menu", "reset"} {
		if atIdle() {
			break
		}
		if err := s.pressKeys(ctx, []byte{Keys[k]}, nil); err != nil {
			s.log.Warn("couldn't press a key to leave the test", "err", err)
			return false
		}
		time.Sleep(400 * time.Millisecond)
	}
	ok := atIdle()
	if scr, err := s.display.Read(ctx); err == nil {
		s.addScreen(tr, "left", scr)
	}
	return ok
}

// addScreen records a screen with the run (under testMu: GET /v1/tests reads the running one).
func (s *Server) addScreen(tr *testRun, step string, scr display.Screen) {
	s.testMu.Lock()
	defer s.testMu.Unlock()
	tr.run.Screens = append(tr.run.Screens, TestScreen{Step: step, Lines: s.safeLines(tr, scr), At: time.Now().UTC().Format(time.RFC3339)})
}

// watchTest ends a running test when it's asked to, when its time is up, or when an area stops
// being unset.
func (s *Server) watchTest(tr *testRun, ends time.Time) {
	defer close(tr.done)
	tick := time.NewTicker(TestCheckEvery)
	defer tick.Stop()
	result, by := "", ""
	for result == "" {
		select {
		case by = <-tr.stop:
			result = "stopped"
		case <-tick.C:
			if time.Now().After(ends) {
				result = "timed_out"
				break
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			idle, err := s.panel.PanelIdle(ctx)
			cancel()
			if err == nil && !idle {
				result = "area_set"
			}
		}
	}
	s.actionMu.Lock()
	ok, why := true, ""
	if tr.run.Method == "panel" {
		ok, why = s.stopPanelTest(tr)
	} else {
		ok = s.leaveTestMenu(tr)
		why = "the keypad didn't go back to its idle screen: check the keypad"
	}
	if ok && tr.run.Method == "" && tr.def.Flag >= 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		for deadline := time.Now().Add(TestScreenWait); ; {
			f, err := s.panel.AreaFlagsNow(ctx, link.High)
			if err == nil && f.Complete() && !f.AnyArea(tr.def.Flag) {
				break
			}
			if time.Now().After(deadline) {
				ok = false
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		cancel()
	}
	s.actionMu.Unlock()
	s.testMu.Lock()
	tr.run.Running = false
	tr.run.Result = result
	tr.run.StoppedBy = by
	tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
	if !ok {
		tr.run.Result = "stop_failed"
		tr.run.Message = why + " (" + result + ")"
	}
	s.testRun = nil
	s.testMu.Unlock()
	s.keepRun(tr.run)
	s.log.Info("test from the app ended", "test", tr.def.Key, "result", tr.run.Result, "by", by)
}

// keepRun records a finished run.
func (s *Server) keepRun(run TestRun) {
	if s.History != nil && s.History.Tests != nil {
		if err := s.History.Tests.Add(run); err != nil {
			s.log.Warn("couldn't record the test run", "err", err)
		}
		return
	}
	s.testMu.Lock()
	defer s.testMu.Unlock()
	s.testRuns = append(s.testRuns, run)
	if len(s.testRuns) > history.MaxTestRuns {
		s.testRuns = s.testRuns[1:]
	}
}

func (s *Server) stopTest(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Tests {
		return httpError{http.StatusForbidden, "tests from the app are turned off (gateway.tests)", nil}
	}
	var body struct {
		By string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	s.testMu.Lock()
	tr := s.testRun
	s.testMu.Unlock()
	if tr == nil {
		return httpError{http.StatusConflict, "no test is running", map[string]any{"code": CodeNotRunning}}
	}
	select {
	case tr.stop <- who(body.By):
	default:
	}
	select {
	case <-tr.done:
	case <-time.After(45 * time.Second):
		return httpError{http.StatusServiceUnavailable, "the test is still stopping", nil}
	case <-r.Context().Done():
		return r.Context().Err()
	}
	s.testMu.Lock()
	run := tr.run
	s.testMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": run.Result != "stop_failed", "run": run})
	return nil
}
