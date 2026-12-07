package api

import (
	"context"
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
)

// The panel's own tests from the app (alarm roadmap 16), behind gateway.tests.
//
//	GET  /v1/tests                what can run, what's running, recent runs, and soak test
//	POST /v1/tests/{test}/start   {"code": "1234", "seconds": 60, "by": "<who>"}
//	POST /v1/tests/stop           {"by": "<who>"}
//
// Connect has no command for these (docs/connect-protocol.md), so the service runs them from the
// user menu at the virtual keypad, as the user guide (INS555) describes: a code with System Tests,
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

// sysTest is one of the panel's tests.
type sysTest struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Help  string `json:"help"`
	// Outside: heard or seen outside the house (bell, strobe). Loud ones only run outside
	// QuietHours.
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
}

// SystemTests are the tests the app can run, in the order it lists them.
var SystemTests = []sysTest{
	{Key: "bell", Label: "Bell test", Outside: true, Loud: true, Default: 15, Max: 60, Item: "4", Want: "test", Seek: "bell", Flag: -1,
		Help: "Sounds the external bell. It's loud and heard by the neighbours: only with you there, at a sensible time."},
	{Key: "strobe", Label: "Strobe test", Outside: true, Default: 30, Max: 120, Item: "4", Want: "test", Seek: "strobe", Flag: -1,
		Help: "Flashes the bell box's strobe. Seen from the street."},
	{Key: "speaker", Label: "Speaker test", Loud: true, Default: 15, Max: 60, Item: "4", Want: "test", Seek: "speaker", Flag: -1,
		Help: "Sounds the panel's loudspeakers indoors."},
	{Key: "walk", Label: "Walk test", Default: 600, Max: 1800, Item: "5", Want: "walk", Flag: connect.FlagWalkTest,
		Help: "The panel's own walk test: each zone chimes the first time it opens, and the panel logs the start and end. The app's Walk test page does the same without the tones."},
}

// QuietHours are when loud tests (bell, speaker) are refused, in the panel's time zone: from
// QuietFrom o'clock to QuietTo.
var (
	QuietFrom = 21
	QuietTo   = 8
)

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
	User      string       `json:"user,omitempty"` // whose code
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
}

func findTest(key string) (sysTest, bool) {
	for _, t := range SystemTests {
		if t.Key == key {
			return t, true
		}
	}
	return sysTest{}, false
}

// quiet reports whether t falls in the quiet hours.
func quiet(t time.Time) bool {
	h := t.Hour()
	if QuietFrom > QuietTo {
		return h >= QuietFrom || h < QuietTo
	}
	return h >= QuietFrom && h < QuietTo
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
	out := map[string]any{"enabled": s.tests, "tests": SystemTests, "running": running, "runs": runs,
		"quiet_hours": map[string]int{"from": QuietFrom, "to": QuietTo}, "quiet_now": quiet(time.Now().In(s.Location))}
	if err != nil {
		out["soak"] = map[string]any{"error": errText(err)}
	} else {
		out["soak"] = soak
	}
	writeJSON(w, http.StatusOK, out)
	return nil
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
	if !s.tests {
		return httpError{http.StatusForbidden, "tests from the app are turned off (gateway.tests)", nil}
	}
	def, ok := findTest(r.PathValue("test"))
	if !ok {
		return httpError{http.StatusNotFound, "no such test", nil}
	}
	var body struct {
		Code    string `json:"code"`
		Seconds int    `json:"seconds"`
		By      string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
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
	if s.display == nil {
		return httpError{http.StatusServiceUnavailable, "the keypad's screen can't be read", nil}
	}
	if def.Loud && quiet(time.Now().In(s.Location)) {
		return httpError{http.StatusConflict, fmt.Sprintf("%s isn't run between %02d:00 and %02d:00", strings.ToLower(def.Label), QuietFrom, QuietTo),
			map[string]any{"code": "quiet_hours"}}
	}
	by := who(body.By)
	if wait := s.guard.wait(); wait > 0 {
		return httpError{http.StatusTooManyRequests, "too many wrong codes: wait before trying again",
			map[string]any{"code": "locked_out", "retry_after": int(wait.Seconds() + 0.999)}}
	}
	s.testMu.Lock()
	busy := s.testRun != nil
	s.testMu.Unlock()
	if busy {
		return httpError{http.StatusConflict, "a test is already running: stop it first", map[string]any{"code": "running"}}
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	ctx := r.Context()
	if idle, err := s.panel.PanelIdle(ctx); err != nil {
		return err
	} else if !idle {
		return httpError{http.StatusLocked, "tests only run while every area is unset", map[string]any{"code": "not_unset"}}
	}
	user, err := s.checkCodeFor(ctx, body.Code, nil, "config", configSystemTests, "test")
	if errors.Is(err, errWrongCode) {
		left := s.guard.wrongCode()
		s.log.Warn("test from the app refused: code not accepted", "test", def.Key, "by", by)
		extra := map[string]any{"code": "wrong_code"}
		if left == 0 {
			extra = map[string]any{"code": "locked_out", "retry_after": int(Lockout.Seconds())}
		}
		return httpError{http.StatusForbidden, "that code can't run system tests", extra}
	}
	if err != nil {
		return err
	}
	s.guard.reset()

	now := time.Now()
	tr := &testRun{def: def, stop: make(chan string, 1), done: make(chan struct{}),
		run: TestRun{Test: def.Key, Label: def.Label, By: by, User: user.name, Started: now.UTC().Format(time.RFC3339),
			Running: true, Screens: []TestScreen{}}}
	before, err := s.display.Read(ctx)
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't read the keypad's screen: " + err.Error(), nil}
	}
	tr.idle = before.Lines[0]

	if err := s.testSequence(ctx, tr, body.Code); err != nil {
		tr.run.Running = false
		tr.run.Result = "not_started"
		tr.run.Message = err.Error()
		left := s.leaveTestMenu(tr)
		tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
		if !left {
			tr.run.Message += "; the keypad didn't go back to its idle screen"
		}
		s.keepRun(tr.run)
		s.log.Warn("test from the app didn't start", "test", def.Key, "err", err, "by", by)
		code := http.StatusConflict
		if !errors.Is(err, errTestStep) {
			code = http.StatusServiceUnavailable
		}
		return httpError{code, "the test didn't start: " + err.Error(),
			map[string]any{"code": "not_started", "run": tr.run}}
	}
	tr.run.Ends = now.Add(time.Duration(seconds) * time.Second).UTC().Format(time.RFC3339)
	s.testMu.Lock()
	s.testRun = tr
	s.testMu.Unlock()
	s.log.Info("test started from the app", "test", def.Key, "seconds", seconds, "user", user.number, "user_name", user.name, "by", by)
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
	s.controlMu.Lock()
	ok := s.leaveTestMenu(tr)
	if ok && tr.def.Flag >= 0 {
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
	s.controlMu.Unlock()
	s.testMu.Lock()
	tr.run.Running = false
	tr.run.Result = result
	tr.run.StoppedBy = by
	tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
	if !ok {
		tr.run.Result = "stop_failed"
		tr.run.Message = "the keypad didn't go back to its idle screen: check the keypad (" + result + ")"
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
	if !s.tests {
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
		return httpError{http.StatusConflict, "no test is running", map[string]any{"code": "not_running"}}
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
