package panel

import (
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// entry is a log entry stamped with the panel's clock, here the server's time read as UTC.
func entry(code, group, parameter, areas int, at time.Time) connect.LogEvent {
	return connect.LogEvent{Code: code, Group: group, Parameter: parameter, Areas: areas, Timestamp: at.UTC().Format(time.DateTime)}
}

func TestLogEntriesMatchTheCommandsSent(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	l := newSentLog()
	l.note(Sent{Action: SentArm, Areas: AreaBit(1), By: "Alex", At: t0})
	check := func(what string, ev connect.LogEvent, at time.Time, want bool) {
		t.Helper()
		c, ok := l.live(ev, at)
		if ok != want || (ok && c.By != "Alex") {
			t.Errorf("%s: matched %v (%+v), want %v", what, ok, c, want)
		}
	}
	at := t0.Add(time.Second)
	check("Remote Command", entry(113, 0, 1, 0, at), at, true)
	check("Exit Started, another area", entry(32, 16, 0, 2, at), at, false)
	check("Exit Started", entry(32, 16, 0, 1, at), at, true)
	// The exit delay runs past the window: Armed still matches the arm that started it.
	at = t0.Add(45 * time.Second)
	check("Open/Close armed", entry(37, 6, 0, 1, at), at, true)
	check("REMOTE Armed", entry(42, 6, 0, 1, at), at, true)
	check("a keypad user's arm", entry(37, 6, 3, 1, at), at, false)
	check("a user code", entry(31, 0, 3, 1, at), at, false)
	// Unset at a keypad, then set by the engineer (user 0): no longer the app's.
	check("a keypad user's unset", entry(37, 5, 3, 1, at), at, false)
	at = t0.Add(70 * time.Second)
	check("the engineer's arm", entry(37, 6, 0, 1, at), at, false)
	check("Remote Command, long after", entry(113, 0, 1, 0, at), at, false)

	// Another arm from the app, then set again at a keypad without an unset in the log.
	t1 := t0.Add(5 * time.Minute)
	l.note(Sent{Action: SentArm, Areas: AreaBit(1), By: "Alex", At: t1})
	check("Exit Started", entry(32, 16, 0, 1, t1), t1, true)
	at = t1.Add(time.Minute)
	check("Exit Started at a keypad", entry(32, 16, 0, 1, at), at, false)
	check("the engineer's arm", entry(37, 6, 0, 1, at.Add(time.Second)), at.Add(time.Second), false)
	// An arm whose Armed never came: matched no longer than MaxExit.
	t2 := t1.Add(time.Hour)
	l.note(Sent{Action: SentArm, Areas: AreaBit(1), By: "Alex", At: t2})
	check("Exit Started", entry(32, 16, 0, 1, t2), t2, true)
	at = t2.Add(MaxExit + time.Second)
	check("Armed after MaxExit", entry(37, 6, 0, 1, at), at, false)
}

func TestLogEntriesOfEachCommand(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		sent Sent
		ev   connect.LogEvent
		want bool
	}{
		{"unset", Sent{Action: SentDisarm, Areas: 1}, entry(42, 5, 0, 1, t0), true},
		{"unset, part armed", Sent{Action: SentDisarm, Areas: 1}, entry(208, 5, 0, 1, t0), true},
		{"unset after an alarm resets first", Sent{Action: SentDisarm, Areas: 1}, entry(45, 5, 0, 1, t0), true},
		{"a keypad user's unset", Sent{Action: SentDisarm, Areas: 1}, entry(42, 5, 2, 1, t0), false},
		{"unset isn't an arm", Sent{Action: SentDisarm, Areas: 1}, entry(32, 16, 0, 1, t0), false},
		{"part arm", Sent{Action: SentArm, Areas: 1}, entry(207, 6, 0, 1, t0), true},
		{"arm failed", Sent{Action: SentArm, Areas: 1}, entry(85, 0, 0, 1, t0), true},
		{"reset", Sent{Action: SentReset, Areas: 1}, entry(45, 5, 0, 1, t0), true},
		{"omit", Sent{Action: SentOmit, Areas: 1, Zone: 5}, entry(3, 7, 5, 1, t0), true},
		{"omit, another zone", Sent{Action: SentOmit, Areas: 1, Zone: 5}, entry(3, 7, 6, 1, t0), false},
		{"reinstate", Sent{Action: SentReinstate, Areas: 1, Zone: 5}, entry(3, 8, 5, 1, t0), true},
		{"reinstate isn't omit", Sent{Action: SentReinstate, Areas: 1, Zone: 5}, entry(3, 7, 5, 1, t0), false},
		{"clock", Sent{Action: SentClock}, entry(57, 0, 0, 0, t0), true},
		{"PC output", Sent{Action: SentOutput}, entry(113, 0, 1, 0, t0), true},
		{"a zone alarm", Sent{Action: SentArm, Areas: 1}, entry(3, 1, 5, 1, t0), false},
		{"too early", Sent{Action: SentDisarm, Areas: 1, At: t0.Add(5 * time.Second)}, entry(42, 5, 0, 1, t0), false},
		{"too late", Sent{Action: SentDisarm, Areas: 1, At: t0.Add(-SentWindow - time.Second)}, entry(42, 5, 0, 1, t0), false},
	} {
		l := newSentLog()
		if c.sent.At.IsZero() {
			c.sent.At = t0
		}
		l.note(c.sent)
		if _, ok := l.live(c.ev, t0); ok != c.want {
			t.Errorf("%s: matched %v", c.name, ok)
		}
	}
}

func TestReadLogEntriesMatchByPanelTime(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	l := newSentLog()
	l.note(Sent{Action: SentDisarm, Areas: 1, By: "Alex", At: t0})
	// The panel's clock is an hour and 20 seconds ahead of the server's.
	panelAt := func(t time.Time) time.Time { return t.Add(time.Hour + 20*time.Second) }
	ev := entry(42, 5, 0, 1, panelAt(t0.Add(time.Second)))
	if _, ok := l.read(ev); ok {
		t.Error("matched before the panel's clock was known")
	}
	l.live(entry(31, 0, 2, 1, panelAt(t0)), t0) // any live entry shows the clock
	if c, ok := l.read(ev); !ok || c.By != "Alex" {
		t.Errorf("read entry: %v %+v", ok, c)
	}
	if _, ok := l.read(entry(42, 5, 0, 1, panelAt(t0.Add(time.Minute)))); ok {
		t.Error("an unset a minute later matched")
	}
}

func TestOldCommandsAreDropped(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	l := newSentLog()
	l.note(Sent{Action: SentArm, At: t0})
	l.note(Sent{Action: SentArm, At: t0.Add(sentKeep + time.Minute)})
	if len(l.sent) != 1 {
		t.Errorf("%d kept", len(l.sent))
	}
	for i := range sentMax + 10 {
		l.note(Sent{Action: SentArm, At: t0.Add(sentKeep + time.Duration(i)*time.Second)})
	}
	if len(l.sent) != sentMax {
		t.Errorf("%d kept, want %d", len(l.sent), sentMax)
	}
}
