package haauth_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/haauth"
	"github.com/danielroy96/texecom-service/internal/haauth/hafake"
)

var (
	dan    = hafake.User{ID: "a1b2c3", Name: "Dan", Admin: true}
	guest  = hafake.User{ID: "d4e5f6", Name: "Guest", Admin: false}
	claude = hafake.User{ID: "c1a0de", Name: "Claude", Admin: true}
)

func newChecker(t *testing.T, users ...string) (*haauth.Checker, *hafake.Server) {
	t.Helper()
	ha := hafake.New()
	t.Cleanup(ha.Close)
	c, err := haauth.New(haauth.Defaults(ha.URL, users))
	if err != nil {
		t.Fatal(err)
	}
	return c, ha
}

func TestCheckAsksHomeAssistant(t *testing.T) {
	c, ha := newChecker(t)
	tok := ha.Add(dan, time.Now().Add(30*time.Minute))
	u, err := c.Check(context.Background(), tok)
	if err != nil || u.Name != "Dan" || u.ID != "a1b2c3" || !u.Admin {
		t.Fatalf("got %+v, %v", u, err)
	}
	// Kept: Home Assistant is asked once.
	if _, err := c.Check(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	if n := ha.Asked.Load(); n != 1 {
		t.Fatalf("Home Assistant asked %d times, want 1", n)
	}
}

func TestCheckRefuses(t *testing.T) {
	c, ha := newChecker(t)
	good := time.Now().Add(30 * time.Minute)
	cases := []struct {
		name  string
		token string
		want  func(error) bool
	}{
		{"missing", "", func(err error) bool { return errors.Is(err, haauth.ErrMissing) }},
		{"not a token", "letmein", func(err error) bool { return errors.Is(err, haauth.ErrRejected) }},
		{"expired", ha.Add(dan, time.Now().Add(-time.Minute)), func(err error) bool { return errors.Is(err, haauth.ErrRejected) }},
		{"unknown", hafake.Token("nobody", good), func(err error) bool { return errors.Is(err, haauth.ErrRejected) }},
		{"not admin", ha.Add(guest, good), func(err error) bool { var e haauth.NotAdminError; return errors.As(err, &e) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.Check(context.Background(), tc.token); !tc.want(err) {
				t.Fatalf("got %v", err)
			}
		})
	}
	// Only the unknown token and the guest's reached Home Assistant: the malformed and expired
	// ones were refused here, so they never count as failed logins.
	if n := ha.Asked.Load(); n != 2 {
		t.Fatalf("Home Assistant asked %d times, want 2", n)
	}
}

func TestAllowList(t *testing.T) {
	c, ha := newChecker(t, "dan")
	good := time.Now().Add(30 * time.Minute)
	if _, err := c.Check(context.Background(), ha.Add(dan, good)); err != nil {
		t.Fatalf("Dan: %v", err)
	}
	var e haauth.NotAllowedError
	if _, err := c.Check(context.Background(), ha.Add(claude, good)); !errors.As(err, &e) {
		t.Fatalf("Claude: got %v, want not allowed", err)
	}
	// By user ID as well as name.
	c2, err := haauth.New(haauth.Defaults(ha.URL, []string{"C1A0DE"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Check(context.Background(), ha.Add(claude, good)); err != nil {
		t.Fatalf("Claude by ID: %v", err)
	}
}

func TestKeptNoLongerThanTheTokenLasts(t *testing.T) {
	c, ha := newChecker(t)
	now := time.Now()
	c.SetClock(func() time.Time { return now })
	tok := ha.Add(dan, now.Add(20*time.Second)) // expires before the minute an answer is kept
	if _, err := c.Check(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	if _, err := c.Check(context.Background(), tok); !errors.Is(err, haauth.ErrRejected) {
		t.Fatalf("after expiry: got %v", err)
	}
}

func TestRevokedTokenRefusedOnceTheAnswerLapses(t *testing.T) {
	c, ha := newChecker(t)
	now := time.Now()
	c.SetClock(func() time.Time { return now })
	tok := ha.Add(dan, now.Add(30*time.Minute))
	if _, err := c.Check(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	ha.Revoke(tok)
	now = now.Add(61 * time.Second)
	if _, err := c.Check(context.Background(), tok); !errors.Is(err, haauth.ErrRejected) {
		t.Fatalf("got %v", err)
	}
}

// Home Assistant bans an address after too many failed logins, and this machine may be its
// proxy: a run of bad tokens must stop reaching it.
func TestRejectionsArePaused(t *testing.T) {
	c, ha := newChecker(t)
	now := time.Now()
	c.SetClock(func() time.Time { return now })
	good := now.Add(3 * time.Hour)
	dansToken := ha.Add(dan, good)
	if _, err := c.Check(context.Background(), dansToken); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		bad := hafake.Token("junk"+string(rune('a'+i)), good)
		if _, err := c.Check(context.Background(), bad); !errors.Is(err, haauth.ErrRejected) {
			t.Fatalf("bad %d: got %v", i, err)
		}
		// The same bad token again is refused without asking.
		if _, err := c.Check(context.Background(), bad); !errors.Is(err, haauth.ErrRejected) {
			t.Fatalf("bad %d again: got %v", i, err)
		}
	}
	var paused haauth.PausedError
	_, err := c.Check(context.Background(), hafake.Token("junk-c", good))
	if !errors.As(err, &paused) || paused.Wait <= 0 || paused.Wait > time.Hour {
		t.Fatalf("third bad token: got %v", err)
	}
	if n := ha.Rejected.Load(); n != 2 {
		t.Fatalf("Home Assistant rejected %d, want 2", n)
	}
	// A token already checked keeps working; a new good one waits too.
	if _, err := c.Check(context.Background(), dansToken); err != nil {
		t.Fatalf("Dan's checked token: %v", err)
	}
	claudes := ha.Add(claude, good)
	if _, err := c.Check(context.Background(), claudes); !errors.As(err, &paused) {
		t.Fatalf("a new token while paused: got %v", err)
	}
	now = now.Add(time.Hour + time.Second)
	if _, err := c.Check(context.Background(), claudes); err != nil {
		t.Fatalf("after the hour: %v", err)
	}
}

func TestUnreachable(t *testing.T) {
	ha := hafake.New()
	url := ha.URL
	ha.Close()
	c, err := haauth.New(haauth.Defaults(url, nil))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Check(context.Background(), hafake.Token("x", time.Now().Add(time.Hour)))
	if !errors.Is(err, haauth.ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
}

func TestOneAskAtATime(t *testing.T) {
	c, ha := newChecker(t)
	var asks atomic.Int32
	release := make(chan struct{})
	tok := ha.Add(dan, time.Now().Add(time.Hour))
	c.SetAsk(func(ctx context.Context, token string) (*haauth.User, error) {
		asks.Add(1)
		<-release
		return &haauth.User{ID: dan.ID, Name: dan.Name, Admin: true}, nil
	})
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Check(context.Background(), tok); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := asks.Load(); n != 1 {
		t.Fatalf("asked %d times, want 1", n)
	}
}

func TestBadURL(t *testing.T) {
	for _, u := range []string{"", "192.168.0.11", "ftp://ha"} {
		if _, err := haauth.New(haauth.Defaults(u, nil)); err == nil {
			t.Errorf("%q: no error", u)
		}
	}
}
