package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// TestRuns keeps the panel tests run from the app (alarm roadmap 16), tests.jsonl in data_dir: one
// line a run, written when it ends. A run holds what the keypad showed, never which keys were
// pressed (digits are codes).
type TestRuns struct {
	mu  sync.Mutex
	f   *os.File
	all []json.RawMessage
	dir string
}

// MaxTestRuns is how many runs List returns.
const MaxTestRuns = 50

func OpenTestRuns(dir string) (*TestRuns, error) {
	path := filepath.Join(dir, "tests.jsonl")
	t := &TestRuns{dir: dir}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if json.Valid(sc.Bytes()) {
				t.all = append(t.all, slices.Clone(sc.Bytes()))
			}
		}
		f.Close()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	t.f = f
	return t, nil
}

// Add records a finished run.
func (t *TestRuns) Add(run any) error {
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, err := t.f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("test runs: %w", err)
	}
	t.all = append(t.all, b)
	return nil
}

// List is the newest runs, newest first.
func (t *TestRuns) List() []json.RawMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]json.RawMessage{}, t.all[max(0, len(t.all)-MaxTestRuns):]...)
	slices.Reverse(out)
	return out
}

func (t *TestRuns) Close() error { return t.f.Close() }

// SetRunning keeps a run that's under way, so a service that restarts can stop it: the panel's
// own test command never stops by itself. ClearRunning forgets it once it's stopped.
func (t *TestRuns) SetRunning(run any) error {
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	path := filepath.Join(t.dir, "test-running.json")
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return fmt.Errorf("test runs: %w", err)
	}
	return os.Rename(path+".tmp", path)
}

// Running is the run SetRunning kept, or nil.
func (t *TestRuns) Running() json.RawMessage {
	b, err := os.ReadFile(filepath.Join(t.dir, "test-running.json"))
	if err != nil || !json.Valid(b) {
		return nil
	}
	return b
}

func (t *TestRuns) ClearRunning() error {
	err := os.Remove(filepath.Join(t.dir, "test-running.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
