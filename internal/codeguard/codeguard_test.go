package codeguard

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func wrong() (bool, error)               { return false, nil }
func right() (bool, error)               { return true, nil }
func guard(t *testing.T, path string) (*Guard, *clock) {
	t.Helper()
	c := &clock{time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	g := New(Defaults("test", path))
	g.SetClock(c.now)
	return g, c
}

func TestLockoutsDoubleUntilARightCode(t *testing.T) {
	g, c := guard(t, "")
	for _, want := range []time.Duration{90 * time.Second, 3 * time.Minute, 6 * time.Minute} {
		for i := range 2 {
			if r, _ := g.Check(wrong); r.Locked || r.Left != 2-i {
				t.Fatalf("wrong code %d: %+v", i+1, r)
			}
		}
		r, _ := g.Check(wrong)
		if !r.Started || r.Wait != want {
			t.Fatalf("third wrong code: %+v, want a %s lockout", r, want)
		}
		if r, _ := g.Check(right); !r.Locked || r.OK {
			t.Fatalf("a right code while locked out was checked: %+v", r)
		}
		c.advance(want)
	}
	if r, _ := g.Check(right); !r.OK {
		t.Fatalf("right code: %+v", r)
	}
	g.Check(wrong)
	g.Check(wrong)
	if r, _ := g.Check(wrong); r.Wait != 90*time.Second {
		t.Errorf("after a right code the lockouts start again from 90 s, got %s", r.Wait)
	}
}

func TestLockoutsStopAtTheMax(t *testing.T) {
	g, c := guard(t, "")
	var last time.Duration
	for range 12 {
		g.Check(wrong)
		g.Check(wrong)
		r, _ := g.Check(wrong)
		last = r.Wait
		c.advance(r.Wait)
	}
	if last != time.Hour {
		t.Errorf("longest lockout %s, want 1h", last)
	}
}

// Checks sent together are counted one at a time: no more than Tries are compared.
func TestConcurrentChecksCountOneAtATime(t *testing.T) {
	g, _ := guard(t, "")
	var compared atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			g.Check(func() (bool, error) {
				compared.Add(1)
				time.Sleep(time.Millisecond)
				return false, nil
			})
		})
	}
	wg.Wait()
	if n := compared.Load(); n != 3 {
		t.Errorf("%d codes compared, want 3", n)
	}
}

func TestTheCountSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codeguard-test.json")
	g, c := guard(t, path)
	g.Check(wrong)
	g.Check(wrong)
	g.Check(wrong)
	g2 := New(Defaults("test", path))
	g2.SetClock(c.now)
	if w := g2.Wait(); w != 90*time.Second {
		t.Fatalf("after a restart: locked for %s, want 90s", w)
	}
	c.advance(90 * time.Second)
	g2.Check(wrong)
	g2.Check(wrong)
	if r, _ := g2.Check(wrong); r.Wait != 3*time.Minute {
		t.Errorf("the second lockout after a restart: %s, want 3m", r.Wait)
	}
}

func TestLockoutsAreReported(t *testing.T) {
	got := make(chan Lockout, 1)
	opts := Defaults("app", "")
	opts.OnLockout = func(l Lockout) { got <- l }
	g := New(opts)
	g.Check(wrong)
	g.Check(wrong)
	g.Check(wrong)
	select {
	case l := <-got:
		if l.Name != "app" || l.Count != 1 || l.For != 90*time.Second {
			t.Errorf("reported %+v", l)
		}
	case <-time.After(time.Second):
		t.Fatal("no lockout reported")
	}
}

func TestSetKeepsAGuardPerPerson(t *testing.T) {
	dir := t.TempDir()
	s := NewSet(Defaults("app", ""), func(id string) string { return filepath.Join(dir, "codeguard-app-"+id+".json") })
	dan, other := s.For("dan"), s.For("other")
	if s.For("dan") != dan {
		t.Fatal("a second guard for the same person")
	}
	wrong := func() (bool, error) { return false, nil }
	for range 3 {
		dan.Check(wrong)
	}
	if dan.Wait() == 0 {
		t.Fatal("Dan's guard isn't locked")
	}
	if other.Wait() != 0 {
		t.Fatal("someone else's guard is locked")
	}
	// Kept across a restart.
	again := NewSet(Defaults("app", ""), func(id string) string { return filepath.Join(dir, "codeguard-app-"+id+".json") })
	if again.For("dan").Wait() == 0 {
		t.Fatal("Dan's lockout was forgotten")
	}
}
