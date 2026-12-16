package api

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// ActionWait is how long a request waits for an action already under way (a write, a test, a key
// sequence) before it's answered busy. Most actions take a second or two; a restore can take
// minutes, and nobody should be left looking at a spinner that long.
var ActionWait = 5 * time.Second

// actionLock is held by anything that changes the panel or drives its virtual keypad (writes,
// codes, arming, omits, chime, resets, the clock, tests, keypresses), so those never interleave.
// It knows what holds it, to say so when it answers busy.
type actionLock struct {
	sem  chan struct{}
	mu   sync.Mutex
	what string
}

func newActionLock() *actionLock { return &actionLock{sem: make(chan struct{}, 1)} }

// try takes the lock for `what`, waiting up to wait (0: not at all) or until ctx ends. Busy is an
// errBusy naming what holds it.
func (a *actionLock) try(ctx context.Context, what string, wait time.Duration) (release func(), err error) {
	select {
	case a.sem <- struct{}{}:
		return a.took(what), nil
	default:
	}
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case a.sem <- struct{}{}:
			return a.took(what), nil
		case <-t.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a.mu.Lock()
	holder := a.what
	a.mu.Unlock()
	return nil, busy(holder)
}

// lock takes the lock for `what`, waiting as long as it takes: for the service's own background
// work (the clock, stopping a test), never for a person's request.
func (a *actionLock) lock(what string) (release func()) {
	a.sem <- struct{}{}
	return a.took(what)
}

func (a *actionLock) took(what string) func() {
	a.mu.Lock()
	a.what = what
	a.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			a.what = ""
			a.mu.Unlock()
			<-a.sem
		})
	}
}

// busy answers a request that would interleave with an action already under way.
func busy(holder string) httpError {
	msg := "the panel is busy with another action from the app: try again in a moment"
	if holder != "" {
		msg = "the panel is busy (" + holder + "): try again in a moment"
	}
	return httpError{http.StatusConflict, msg, map[string]any{"code": CodeBusy, "busy_with": holder}}
}
