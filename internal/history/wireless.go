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

// WirelessKeep is how long a wireless reading is kept: long enough to compare a winter with the last.
const WirelessKeep = 400 * 24 * time.Hour

// WirelessReading is what a wireless device's last message said: nil for what it didn't report.
type WirelessReading struct {
	// Signal is the weakest hop's, in percent.
	Signal      *int `json:"signal,omitempty"`
	Temperature *int `json:"temperature_c,omitempty"`
}

// WirelessSample is every wireless device's reading at one time, by zone.
type WirelessSample struct {
	At    time.Time               `json:"at"`
	Zones map[int]WirelessReading `json:"zones"`
}

// Wireless keeps the wireless devices' signal and temperature over time, wireless.jsonl in
// data_dir: one line a sample. The panel only holds the latest.
type Wireless struct {
	mu  sync.Mutex
	f   *os.File
	all []WirelessSample // oldest first
}

// OpenWireless loads the samples kept in dir, dropping those older than WirelessKeep.
func OpenWireless(dir string) (*Wireless, error) {
	path := filepath.Join(dir, "wireless.jsonl")
	w := &Wireless{}
	oldest, dropped := time.Now().Add(-WirelessKeep), false
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var s WirelessSample
			// A line cut short by a crash is skipped, and goes when the file is next rewritten.
			if json.Unmarshal(sc.Bytes(), &s) != nil || s.At.Before(oldest) {
				dropped = true
				continue
			}
			w.all = append(w.all, s)
		}
		err := sc.Err()
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("wireless history: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("wireless history: %w", err)
	}
	if dropped {
		if err := w.rewrite(path); err != nil {
			return nil, fmt.Errorf("wireless history: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("wireless history: %w", err)
	}
	w.f = f
	return w, nil
}

func (w *Wireless) rewrite(path string) error {
	var out []byte
	for _, s := range w.all {
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		out = append(append(out, b...), '\n')
	}
	if err := os.WriteFile(path+".tmp", out, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Add keeps a sample.
func (w *Wireless) Add(s WirelessSample) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("wireless history: %w", err)
	}
	w.all = append(w.all, s)
	return nil
}

// Last is when the newest sample was taken; zero with none.
func (w *Wireless) Last() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.all) == 0 {
		return time.Time{}
	}
	return w.all[len(w.all)-1].At
}

// Since returns the samples from t on, oldest first.
func (w *Wireless) Since(t time.Time) []WirelessSample {
	w.mu.Lock()
	defer w.mu.Unlock()
	i, _ := slices.BinarySearchFunc(w.all, t, func(s WirelessSample, t time.Time) int { return s.At.Compare(t) })
	return append([]WirelessSample{}, w.all[i:]...)
}

func (w *Wireless) Close() error { return w.f.Close() }
