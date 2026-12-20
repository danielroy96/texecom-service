// Package codeguard limits guessing codes, as a keypad does but harder: after a few wrong codes in
// a row, codes are refused for a while, and each lockout after that is twice as long as the one
// before (up to a limit) until a right code is given. The count survives a restart when there's
// somewhere to keep it, and every lockout is reported so it can raise an alert.
//
// Checks go one at a time: Check holds the guard while it compares a code, so requests sent
// together can't each get a try in before the first wrong one is counted.
package codeguard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Options sets how a guard counts.
type Options struct {
	// Name says whose codes these are in the log and in lockout reports ("app", "home_assistant").
	Name string
	// Tries is how many wrong codes in a row start a lockout.
	Tries int
	// First is the first lockout; each one after it doubles, up to Max.
	First, Max time.Duration
	// Path is the file the count is kept in across restarts; empty keeps it in memory only.
	Path string
	// OnLockout is told about each lockout as it starts (in its own goroutine).
	OnLockout func(Lockout)
}

// Defaults: three wrong codes, then 90 s, 3 min, 6 min ... up to an hour, so at most a few dozen
// guesses a day once someone is guessing.
func Defaults(name, path string) Options {
	return Options{Name: name, Tries: 3, First: 90 * time.Second, Max: time.Hour, Path: path}
}

// Lockout describes a lockout that has just started.
type Lockout struct {
	Name string `json:"source"`
	// User is the Home Assistant user whose own wrong codes started it, for a per-user lockout
	// (Set); empty for a service-wide one.
	User  string        `json:"user,omitempty"`
	Count int           `json:"lockouts"` // lockouts in a row, this one included
	For   time.Duration `json:"-"`
	Until time.Time     `json:"until"`
}

// Result is what a check found.
type Result struct {
	// OK: the code was right.
	OK bool
	// Locked: codes are refused for Wait, either from before (the check didn't run) or because
	// this wrong code started a lockout (Started).
	Locked  bool
	Started bool
	Wait    time.Duration
	// Lockouts is how many lockouts in a row this one makes (Started only).
	Lockouts int
	// Left is how many more wrong codes start a lockout.
	Left int
}

type state struct {
	Wrong    int       `json:"wrong"`
	Lockouts int       `json:"lockouts"`
	Until    time.Time `json:"locked_until"`
}

// Guard counts wrong codes for one set of codes.
type Guard struct {
	mu    sync.Mutex
	opts  Options
	state state
	log   *slog.Logger
	now   func() time.Time
}

// New makes a guard, picking up the count kept at opts.Path, if any.
func New(opts Options) *Guard {
	g := &Guard{opts: opts, log: slog.With("component", "codeguard", "codes", opts.Name), now: time.Now}
	if opts.Tries < 1 {
		g.opts.Tries = 1
	}
	if opts.Path != "" {
		data, err := os.ReadFile(opts.Path)
		switch {
		case err == nil:
			if err := json.Unmarshal(data, &g.state); err != nil {
				g.log.Warn("ignoring an unreadable lockout file", "err", err)
				g.state = state{}
			}
		case !errors.Is(err, os.ErrNotExist):
			g.log.Warn("couldn't read the lockout file", "err", err)
		}
	}
	return g
}

// SetClock replaces the guard's clock (tests).
func (g *Guard) SetClock(now func() time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = now
}

// Wait is how long codes are still refused for (0: not locked out). It's a quick look for
// refusing early; Check is what decides.
func (g *Guard) Wait() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(0, g.state.Until.Sub(g.now()))
}

// Check runs check, which compares a code and says whether it was right, while holding the guard:
// one check at a time, and none while locked out. An error from check isn't counted either way.
func (g *Guard) Check(check func() (bool, error)) (Result, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if wait := g.state.Until.Sub(now); wait > 0 {
		return Result{Locked: true, Wait: wait}, nil
	}
	ok, err := check()
	if err != nil {
		return Result{}, err
	}
	if ok {
		if g.state.Wrong != 0 || g.state.Lockouts != 0 {
			g.state = state{}
			g.save()
		}
		return Result{OK: true, Left: g.opts.Tries}, nil
	}
	g.state.Wrong++
	if g.state.Wrong < g.opts.Tries {
		g.save()
		return Result{Left: g.opts.Tries - g.state.Wrong}, nil
	}
	g.state.Wrong = 0
	g.state.Lockouts++
	d := g.opts.First
	for i := 1; i < g.state.Lockouts && d < g.opts.Max; i++ {
		d *= 2
	}
	d = min(d, g.opts.Max)
	g.state.Until = now.Add(d)
	g.save()
	l := Lockout{Name: g.opts.Name, Count: g.state.Lockouts, For: d, Until: g.state.Until}
	g.log.Warn("too many wrong codes: locked out", "lockouts", l.Count, "for", d.String())
	if g.opts.OnLockout != nil {
		go g.opts.OnLockout(l)
	}
	return Result{Locked: true, Started: true, Wait: d, Lockouts: g.state.Lockouts}, nil
}

// save keeps the count (under g.mu). A count that can't be saved is still kept in memory.
func (g *Guard) save() {
	if g.opts.Path == "" {
		return
	}
	data, _ := json.Marshal(g.state)
	tmp := g.opts.Path + ".tmp"
	err := os.MkdirAll(filepath.Dir(g.opts.Path), 0o700)
	if err == nil {
		err = os.WriteFile(tmp, data, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, g.opts.Path)
	}
	if err != nil {
		g.log.Warn("couldn't keep the wrong-code count", "err", err)
	}
}

// Set keeps a guard per person: the Home Assistant user who sent the codes. A person's guard
// counts only their own wrong codes, and only their own right code clears it, so someone else's
// right code doesn't wipe the slate for a token that's been guessing. It's used alongside the
// service-wide guard, never instead of it.
type Set struct {
	mu     sync.Mutex
	opts   Options
	path   func(id string) string
	guards map[string]*Guard
}

// NewSet makes a set of guards counting as opts does. path gives the file a person's count is
// kept in (nil: memory only). The guards don't report lockouts themselves (OnLockout is
// ignored): the caller knows whether the service-wide guard reported the same one.
func NewSet(opts Options, path func(id string) string) *Set {
	opts.OnLockout = nil
	return &Set{opts: opts, path: path, guards: map[string]*Guard{}}
}

// For is the guard for the person with this ID.
func (s *Set) For(id string) *Guard {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, ok := s.guards[id]; ok {
		return g
	}
	o := s.opts
	o.Path = ""
	if s.path != nil {
		o.Path = s.path(id)
	}
	g := New(o)
	s.guards[id] = g
	return g
}
