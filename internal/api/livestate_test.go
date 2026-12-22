package api_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// shown is what the state reads say, without the parts that change by themselves.
func shown(t *testing.T, r *rig) string {
	t.Helper()
	_, alerts := r.get(t, "/v1/alerts")
	_, chime := r.get(t, "/v1/chime")
	_, clock := r.get(t, "/v1/clock")
	_, tests := r.get(t, "/v1/tests")
	_, screen := r.get(t, "/v1/display")
	return fmt.Sprint(alerts["areas"], alerts["area_flags"], alerts["system_flags"], alerts["system"], chime["areas"],
		clock["drift_seconds"], tests["soak"].(map[string]any)["areas"], screen["lines"].([]any)[0])
}

var stateReads = []int{connect.CmdGetAreaFlags, connect.CmdGetSystemFlags, connect.CmdGetDateTime, connect.CmdGetLCDDisplay}

func stateCommands(r *rig) int {
	n := 0
	for _, c := range stateReads {
		n += sent(r, c)
	}
	return n
}

// With a UDL login up, the reads that only show the panel's state come from live memory, not
// Connect (300 ms each on the real panel), and say exactly what Connect says.
func TestStateIsReadOverUDLWhenItsUp(t *testing.T) {
	for name, setup := range map[string]func(*fakepanel.Panel){
		"quiet":   func(p *fakepanel.Panel) { p.Chime = 1 },
		"armed":   func(p *fakepanel.Panel) { p.Armed = true },
		"alarm":   func(p *fakepanel.Panel) { p.Alarm, p.ResetRequired, p.ClockOffset = true, true, 5*time.Minute },
		"trouble": func(p *fakepanel.Panel) { p.SystemFlags, p.Testing = []int{connect.SysMainsOff}, "walk" },
	} {
		t.Run(name, func(t *testing.T) {
			r := startPanel(t, setup, nil, false, "  tests: true")
			r.get(t, "/v1/display") // finds out that Connect can read the screen
			// The same model with another firmware has no checked addresses: Connect's answers.
			c := startPanel(t, func(p *fakepanel.Panel) { setup(p); p.Identity = "Elite 64     ENG->SW V6.06.03LS1" }, nil, false, "  tests: true")
			if err := r.mem.Ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := stateCommands(r)
			got, want := shown(t, r), shown(t, c)
			if got != want {
				t.Errorf("over UDL\n%s\nover Connect\n%s", got, want)
			}
			if n := stateCommands(r) - before; n != 0 {
				t.Errorf("%d Connect commands with UDL up", n)
			}
			if stateCommands(c) == 0 {
				t.Error("V6.06.03 wasn't read over Connect")
			}
		})
	}
}

// Showing the state never logs in to UDL. A lost reply falls back to Connect without ending the
// login (someone may be typing, when the panel takes no new one); a login that's really gone is
// noticed by the heartbeat, and then nothing waits for it.
func TestStateFallsBackToConnect(t *testing.T) {
	r := start(t, false)
	for _, path := range []string{"/v1/alerts", "/v1/chime", "/v1/clock"} {
		if code, body := r.get(t, path); code != 200 {
			t.Errorf("%s: %d %v", path, code, body)
		}
	}
	if n := r.mem.Logins(); n != 0 {
		t.Errorf("%d UDL logins to show the state", n)
	}
	if err := r.mem.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.LoseReplies = map[byte]int{'R': 2} }) // the read and its resend
	before := sent(r, connect.CmdGetAreaFlags)
	if code, body := r.get(t, "/v1/chime"); code != 200 {
		t.Errorf("chime with a lost reply: %d %v", code, body)
	}
	if sent(r, connect.CmdGetAreaFlags) == before {
		t.Error("the lost reply wasn't made up for over Connect")
	}
	if up, _ := r.mem.Status(); !up {
		t.Error("one lost reply ended the login")
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.LoseReplies = map[byte]int{'R': 100, 'P': 100} })
	testutil.Eventually(t, 5*time.Second, "the heartbeat noticing", func() bool { up, _ := r.mem.Status(); return !up })
	asked := time.Now()
	if code, body := r.get(t, "/v1/chime"); code != 200 || time.Since(asked) > 400*time.Millisecond {
		t.Errorf("chime with UDL gone: %d %v after %v", code, body, time.Since(asked))
	}
}

// Commands and the checks around them stay on Connect, UDL up or not.
func TestCommandsCheckOverConnect(t *testing.T) {
	r := start(t, false, "  control: true", "  chime: true", "  clock: true")
	if err := r.mem.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		cmd  int
	}{{"/v1/clock", connect.CmdGetDateTime}, {"/v1/areas/1/chime", connect.CmdGetAreaFlags}, {"/v1/areas/1/arm", connect.CmdGetAreaFlags}} {
		path, cmd := c.path, c.cmd
		before := sent(r, cmd)
		body := map[string]any{"on": true, "mode": "full"}
		if code, out := r.call(t, "POST", path, body, token); !slices.Contains([]int{200, 409}, code) {
			t.Errorf("%s: %d %v", path, code, out)
		}
		if sent(r, cmd) == before {
			t.Errorf("%s was checked without Connect", path)
		}
	}
}
