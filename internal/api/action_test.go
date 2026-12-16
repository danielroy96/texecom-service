package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A request waits a little for an action under way, then is told what's running instead of
// hanging until it ends (a restore can take minutes).
func TestActionLockAnswersBusy(t *testing.T) {
	a := newActionLock()
	release := a.lock("restoring a backup")
	began := time.Now()
	_, err := a.try(context.Background(), "setting an area", 30*time.Millisecond)
	var he httpError
	if !errors.As(err, &he) || he.status != 409 || he.extra["busy_with"] != "restoring a backup" {
		t.Fatalf("while busy: %v", err)
	}
	if took := time.Since(began); took < 30*time.Millisecond || took > time.Second {
		t.Errorf("waited %v", took)
	}
	if _, err := a.try(context.Background(), "pressing a key", 0); err == nil {
		t.Error("a keypress got in during the restore")
	}
	// Free again once released; a waiting request gets in when the action ends.
	go func() { time.Sleep(20 * time.Millisecond); release() }()
	r2, err := a.try(context.Background(), "setting an area", time.Second)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	r2()
	r2() // releasing twice is harmless
	r3, err := a.try(context.Background(), "x", 0)
	if err != nil {
		t.Fatalf("after double release: %v", err)
	}
	r3()
}

// A group that isn't a restore's is ignored.
func TestRestoreTakesOnlyARestoreGroup(t *testing.T) {
	if restoreGroup.MatchString("undo-5") || restoreGroup.MatchString("restore-1; x") || !restoreGroup.MatchString("restore-1765000000000") {
		t.Error("restoreGroup")
	}
}
