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
// before and the bytes sent, so any write can be undone exactly (alarm roadmap 12). Only
// writable fields are ever written, so neither holds a secret.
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
	UndoOf   int64    `json:"undo_of,omitempty"` // the write this one undid
	// Secret: a user code was set or cleared. Old and New are left empty (the bytes are the code),
	// so it can't be undone.
	Secret bool `json:"secret,omitempty"`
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
