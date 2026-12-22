package history

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Write is one write to the panel's config memory, recorded before it's sent: the bytes there
// before and the bytes sent, so any write can be undone exactly.
type Write struct {
	ID       int64    `json:"id"`
	Time     string   `json:"time"` // RFC 3339, server time
	Resource string   `json:"resource"`
	Number   int      `json:"number"`
	Fields   []string `json:"fields"`
	Address  int      `json:"address"`
	Old      string   `json:"old"` // hex
	New      string   `json:"new"` // hex
	By       string   `json:"by,omitempty"`
	// ByID is the Home Assistant user ID of who asked, when the gateway checks sign-ins
	// (gateway.home_assistant); By is then their Home Assistant name.
	ByID   string `json:"by_id,omitempty"`
	UndoOf int64  `json:"undo_of,omitempty"` // the write this one undid
	// Group ties the writes of one restore together, so they can be undone as one.
	Group string `json:"group,omitempty"`
	// Secret: a code, tag or password was written, so apps hide Old and New until asked. Both are
	// empty for a code set before they were kept (2026-12-22), or one in gateway.protected: that
	// can't be undone.
	Secret bool `json:"secret,omitempty"`
	// Result is how the write went, recorded once it's done: "sent" (the panel kept it) or
	// "failed" (with Error). Empty: not known (a write from before results were kept, or one cut
	// short by a restart).
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Write results.
const (
	Sent   = "sent"
	Failed = "failed"
)

// outcome is the journal line that records a write's result, appended after the write itself.
type outcome struct {
	OutcomeOf int64  `json:"outcome_of"`
	Result    string `json:"result"`
	Error     string `json:"error,omitempty"`
}

// Writes is the write journal, writes.jsonl in data_dir.
type Writes struct {
	mu   sync.Mutex
	f    *os.File
	all  []Write
	next int64
}

func OpenWrites(dir string) (*Writes, error) {
	path := filepath.Join(dir, "writes.jsonl")
	w := &Writes{next: 1}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var o outcome
			if json.Unmarshal(sc.Bytes(), &o) == nil && o.OutcomeOf != 0 {
				for i := range w.all {
					if w.all[i].ID == o.OutcomeOf {
						w.all[i].Result, w.all[i].Error = o.Result, o.Error
					}
				}
				continue
			}
			var e Write
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				w.all = append(w.all, e)
				w.next = max(w.next, e.ID+1)
			}
		}
		f.Close()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	w.f = f
	return w, nil
}

// Add records a write and syncs it to disk before returning: a write is only sent once it's
// recorded.
func (w *Writes) Add(e Write) (Write, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e.ID = w.next
	if e.Time == "" {
		e.Time = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	if _, err := w.f.Write(append(b, '\n')); err != nil {
		return e, fmt.Errorf("write journal: %w", err)
	}
	if err := w.f.Sync(); err != nil {
		return e, fmt.Errorf("write journal: %w", err)
	}
	w.next++
	w.all = append(w.all, e)
	return e, nil
}

// Finish records how a write went: sent when err is nil, else failed with err.
func (w *Writes) Finish(id int64, err error) error {
	o := outcome{OutcomeOf: id, Result: Sent}
	if err != nil {
		o.Result, o.Error = Failed, err.Error()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	b, _ := json.Marshal(o)
	if _, err := w.f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("write journal: %w", err)
	}
	for i := range w.all {
		if w.all[i].ID == id {
			w.all[i].Result, w.all[i].Error = o.Result, o.Error
		}
	}
	return nil
}

// Get is one write by its ID.
func (w *Writes) Get(id int64) (Write, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.all {
		if e.ID == id {
			return e, true
		}
	}
	return Write{}, false
}

// List is every write, newest first.
func (w *Writes) List() []Write {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := slices.Clone(w.all)
	slices.Reverse(out)
	return out
}

func (w *Writes) Close() error { return w.f.Close() }
