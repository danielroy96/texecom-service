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
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// The panel's own tests from the app, behind gateway.tests.
//
//	GET  /v1/tests                what can run, what's running, recent runs, and soak test
//	POST /v1/tests/{test}/start   {"seconds": 60, "by": "<who>", "outputs": [1, 2]}
//	POST /v1/tests/stop           {"by": "<who>"}
//
// The bell, strobe, speaker, panel outputs and digi outputs tests run with the panel's own test
// command (udl.TestRequest: UDL T, which sets what the keypad's System Tests sets), offered where
// the memory map knows where the panel shows them (memmap.PanelTestsLive). No code is asked for:
// the command needs none, and the dashboard's sign-in is the check. A test starts only while
// every area is unset, and once the panel shows it running (the test's area flag for area 1, or
// its output test bit). It stops with the command's stop, which the service has to send: the
// panel never stops it. That stop clears every area's bell, strobe and speaker flags and the
// output tests, so it isn't sent while an area is in alarm: it would silence the alarm too.
//
// The speaker test's argument is the advisory volume, and its stop writes the advisory volume
// back to the speaker's live volume: in the V6.06.03 firmware the argument sets that, and the
// stop doesn't put it back (on the test panel it changed nothing, and no volume
// sounded different, so there's no volume to choose).
//
// A run stops when asked, when its time is up (default and most per test), or when any area
// stops being unset. A stop that doesn't work (the link is down, or an alarm started) is tried
// again every few seconds until the panel shows the test stopped, and no test starts meanwhile.
// A run under way is kept on disk (history.TestRuns), and a service that restarts sends the stop
// when it comes back.
//
// Not offered: the walk test (the panel has no command for it; the app's Walk test page does
// the same without the tones), and the Redcare outputs test (T sub-code 5) and digi channels test
// (keypad only), which both signal the alarm receiving centre.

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
	// Panel is the panel's test command for it (sub-code, argument). PanelFlag is the area flag
	// (area 1's) that shows it running, or -1: RunningBit in memmap.PanelTestsLive.Running does.
	Panel      []byte `json:"-"`
	PanelFlag  int    `json:"-"`
	RunningBit byte   `json:"-"`
	// Volume: the panel test command's argument is the advisory volume, written back at the stop
	// (the speaker).
	Volume bool `json:"-"`
	// Outputs: an output test, of these outputs (items of the outputs resource).
	Outputs *outputSet `json:"-"`
}

// outputSet is a run of outputs: First is the first one's item in the outputs resource.
type outputSet struct {
	Label        string
	First, Count int
}

// SystemTests are the tests the app can run, in the order it lists them.
var SystemTests = []sysTest{
	{Key: "bell", Label: "Bell test", Outside: true, Loud: true, Default: 15, Max: 60,
		Panel: []byte{udl.TestBell, 0}, PanelFlag: connect.FlagBellSAB,
		Help: "Sounds the external bell. It's loud and heard by the neighbours."},
	{Key: "strobe", Label: "Strobe test", Outside: true, Default: 30, Max: 120,
		Panel: []byte{udl.TestBell, 1}, PanelFlag: connect.FlagStrobe,
		Help: "Flashes the bell box's strobe. Seen from the street."},
	{Key: "speaker", Label: "Speaker test", Loud: true, Default: 15, Max: 60,
		Panel: []byte{udl.TestSpeaker, 0}, PanelFlag: connect.FlagInternalAlarm, Volume: true,
		Help: "Sounds the panel's loudspeakers indoors."},
	{Key: "panel_outputs", Label: "Panel outputs test", Outside: true, Loud: true, Default: 10, Max: 60,
		Panel: []byte{udl.TestPanelOutputs, 0}, PanelFlag: -1, RunningBit: 1 << 1, Outputs: &outputSet{"Panel output", 1, 2},
		Help: "Switches on the panel's own outputs you choose, whatever they're programmed for. Output 1 drives the bell."},
	{Key: "digi_outputs", Label: "Digi outputs test", Default: 30, Max: 300,
		Panel: []byte{udl.TestDigiOutputs, 0}, PanelFlag: -1, RunningBit: 1 << 0, Outputs: &outputSet{"Digi output", 3, 8},
		Help: "Switches on the digi outputs you choose, whatever they're programmed for: anything wired to them (a communicator, a relay) acts as if they'd triggered."},
}

// Timings: how long the panel has to show a test started or stopped, how often a running test is
// checked, and how often a stop that didn't work is tried again.
var (
	TestWait       = 3 * time.Second
	TestCheckEvery = 2 * time.Second
	TestStopRetry  = 5 * time.Second
)

// TestScreen is one keypad screen seen during a run: only in runs from before the tests used the
// panel's test command.
type TestScreen struct {
	Step  string    `json:"step"`
	Lines [2]string `json:"lines"`
	At    string    `json:"at"`
}

// TestRun is one run of a test: what's served, and kept in tests.jsonl. Method, User and Screens
// are only in runs from before the tests used the panel's test command alone.
type TestRun struct {
	Test      string       `json:"test"`
	Label     string       `json:"label"`
	By        string       `json:"by,omitempty"`
	Method    string       `json:"method,omitempty"`
	Outputs   []int        `json:"outputs,omitempty"` // an output test's outputs
	User      string       `json:"user,omitempty"`
	Started   string       `json:"started"`
	Ends      string       `json:"ends,omitempty"` // when it times out
	Ended     string       `json:"ended,omitempty"`
	Running   bool         `json:"running"`
	Result    string       `json:"result,omitempty"` // "stopped", "timed_out", "area_set", "not_started", "stop_failed", "interrupted"
	Message   string       `json:"message,omitempty"`
	Screens   []TestScreen `json:"screens,omitempty"`
	StoppedBy string       `json:"stopped_by,omitempty"`
}

// testRun is the running test.
type testRun struct {
	def  sysTest
	run  TestRun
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
		running = s.testRun.run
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

// testView is a test as GET /v1/tests serves it, with an output test's outputs.
type testView struct {
	sysTest
	Outputs []testOutput `json:"outputs,omitempty"`
}

// testOutput is one output an output test can switch: its number in the test, and what it's
// programmed to do.
type testOutput struct {
	Number   int    `json:"number"`
	Label    string `json:"label"`
	Function string `json:"function,omitempty"`
}

// panelTests is where live memory shows the panel's own tests, or nil when it isn't known (then
// no test is offered).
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

func (s *Server) testViews(ctx context.Context) []testView {
	out := []testView{}
	if s.panelTests() == nil {
		return out
	}
	var outputs map[int]map[string]any
	for _, def := range SystemTests {
		if slices.Contains(s.gw.TestsNotFitted, def.Key) {
			continue
		}
		v := testView{sysTest: def}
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

// errTestStep is a test the panel didn't show running.
var errTestStep = errors.New("the panel didn't show the test running")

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
	if s.panelTests() == nil {
		return httpError{http.StatusServiceUnavailable, "this panel's tests aren't known", nil}
	}
	var body struct {
		Seconds int    `json:"seconds"`
		By      string `json:"by"`
		Outputs []int  `json:"outputs"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	arg := def.Panel[1]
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
	seconds := def.Default
	if body.Seconds != 0 {
		seconds = body.Seconds
	}
	if seconds < 5 || seconds > def.Max {
		return httpError{http.StatusBadRequest, fmt.Sprintf("seconds must be 5 to %d", def.Max), nil}
	}
	by := who(r, body.By)
	s.testMu.Lock()
	busy := s.testRun != nil
	s.testMu.Unlock()
	if busy {
		return httpError{http.StatusConflict, "a test is already running: stop it first", map[string]any{"code": CodeRunning}}
	}
	if s.leftover.Load() {
		return httpError{http.StatusConflict, "the last test is still being stopped: try again shortly", map[string]any{"code": CodeRunning}}
	}
	release, err := s.actions.try(r.Context(), "starting a test", ActionWait)
	if err != nil {
		return err
	}
	defer release()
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

	now := time.Now()
	tr := &testRun{def: def, stop: make(chan string, 1), done: make(chan struct{}), arg: arg, restore: -1,
		run: TestRun{Test: def.Key, Label: def.Label, By: by, Started: now.UTC().Format(time.RFC3339), Running: true}}
	if def.Outputs != nil {
		tr.run.Outputs = slices.Sorted(slices.Values(body.Outputs))
	}
	if def.Volume {
		vol, err := s.advisoryVolume(ctx)
		if err != nil {
			return httpError{http.StatusServiceUnavailable, "couldn't read the advisory volume, which the speaker test puts back: " + err.Error(), nil}
		}
		tr.restore = vol
		tr.arg = byte(vol)
	}
	if err := s.startPanelTest(ctx, tr); err != nil {
		tr.run.Running = false
		tr.run.Result = "not_started"
		tr.run.Message = err.Error()
		if ok, why := s.stopPanelTest(tr); !ok {
			s.log.Warn("panel test not stopped", "test", def.Key, "why", why)
			tr.run.Message += "; the stop wasn't confirmed: check the test isn't still running"
		}
		tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
		s.keepRun(tr.run)
		s.log.Warn("test from the app didn't start", "test", def.Key, "err", err, "by", by)
		code := http.StatusConflict
		if !errors.Is(err, errTestStep) {
			code = http.StatusServiceUnavailable
		}
		return httpError{code, "the test didn't start: " + err.Error(),
			map[string]any{"code": CodeNotStarted, "run": tr.run}}
	}
	// Its time runs from when the panel shows it running, not from the request.
	now = time.Now()
	ends := now.Add(time.Duration(seconds) * time.Second)
	tr.run.Started = now.UTC().Format(time.RFC3339)
	tr.run.Ends = ends.UTC().Format(time.RFC3339)
	s.testMu.Lock()
	s.testRun = tr
	s.testMu.Unlock()
	s.log.Info("test started from the app", "test", def.Key, "seconds", seconds, "by", by)
	go s.watchTest(tr, ends)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "run": tr.run})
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
	for deadline := time.Now().Add(TestWait); ; {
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
	for deadline := time.Now().Add(TestWait); ; {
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
		if !s.retryStop(ctx, def, p.Restore, "left from before the restart") {
			return
		}
		run := p.Run
		run.Running, run.Result, run.Ended = false, "interrupted", time.Now().UTC().Format(time.RFC3339)
		run.Message = "the service restarted during the test, and stopped it when it came back"
		s.keepRun(run)
		s.forgetPending()
		s.log.Info("stopped a panel test left from before the restart", "test", def.Key)
	}()
}

// retryStop sends a test's stop every TestStopRetry until the panel shows it stopped (true), or
// ctx ends (false). The panel never stops a test by itself: a bell test whose stop failed would
// sound until someone stopped it at the keypad. Call it with s.leftover set, so no test starts
// meanwhile.
func (s *Server) retryStop(ctx context.Context, def sysTest, restore int, what string) bool {
	for {
		release := s.actions.lock("stopping a test")
		stopped, why := s.sendPanelStop(def, restore)
		release()
		if stopped {
			return true
		}
		s.log.Warn("couldn't stop the panel test "+what+" yet", "test", def.Key, "why", why)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(TestStopRetry):
		}
	}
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
	release := s.actions.lock("stopping a test")
	ok, why := s.stopPanelTest(tr)
	release()
	s.testMu.Lock()
	tr.run.Running = false
	tr.run.Result = result
	tr.run.StoppedBy = by
	tr.run.Ended = time.Now().UTC().Format(time.RFC3339)
	if !ok {
		tr.run.Result = "stop_failed"
		tr.run.Message = why + " (" + result + "). The service keeps trying to stop it"
		// Before the run is let go, so no test starts until this one has stopped.
		s.leftover.Store(true)
	}
	s.testRun = nil
	s.testMu.Unlock()
	s.keepRun(tr.run)
	s.log.Info("test from the app ended", "test", tr.def.Key, "result", tr.run.Result, "by", by)
	if !ok {
		go func() {
			defer s.leftover.Store(false)
			if s.retryStop(context.Background(), tr.def, tr.restore, "whose stop failed") {
				s.forgetPending()
				s.log.Info("stopped the panel test whose stop had failed", "test", tr.def.Key)
			}
		}()
	}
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
	case tr.stop <- who(r, body.By):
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
