package history

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Activity counts each zone's activations from the panel's live zone events, and when it was last
// active or in tamper: the keypad's "View Act. Counts" without reading the panel (where the
// Elite 64 keeps its own counts isn't mapped yet). A zone that hasn't been active for weeks is a
// hint of a dead detector. With a data_dir it's kept in zone-activity.json across restarts;
// without one, it counts from when the service started.
type Activity struct {
	mu     sync.Mutex
	path   string // "" keeps it in memory only
	since  time.Time
	zones  map[int]*ZoneActivity
	active map[int]bool // last known, to count only the start of each activation
	dirty  bool
	log    *slog.Logger
}

// ZoneActivity is one zone's record.
type ZoneActivity struct {
	Count      int        `json:"count"`
	LastActive *time.Time `json:"last_active"`
	LastTamper *time.Time `json:"last_tamper"`
}

type activityFile struct {
	Since time.Time                `json:"since"`
	Zones map[string]*ZoneActivity `json:"zones"`
}

// SaveEvery is how often changed activity is written out.
const SaveEvery = 30 * time.Second

// OpenActivity loads the record from dir, or starts one now ("" for memory only).
func OpenActivity(dir string) (*Activity, error) {
	a := &Activity{since: time.Now().UTC(), zones: map[int]*ZoneActivity{}, active: map[int]bool{},
		log: slog.With("component", "activity")}
	if dir == "" {
		return a, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a.path = filepath.Join(dir, "zone-activity.json")
	data, err := os.ReadFile(a.path)
	if os.IsNotExist(err) {
		a.dirty = true // write it, so "since" survives a restart
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	var f activityFile
	if err := json.Unmarshal(data, &f); err != nil {
		a.log.Warn("zone activity file unreadable: starting again", "err", err)
		a.dirty = true
		return a, nil
	}
	if !f.Since.IsZero() {
		a.since = f.Since
	}
	for k, z := range f.Zones {
		if n, err := strconv.Atoi(k); err == nil && z != nil {
			a.zones[n] = z
		}
	}
	return a, nil
}

// Record takes a zone event: active, or its condition (secure, active, tamper, short).
func (a *Activity) Record(zone int, active bool, condition string, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	z := a.zones[zone]
	if z == nil {
		z = &ZoneActivity{}
		a.zones[zone] = z
	}
	t := at.UTC()
	if active && !a.active[zone] {
		z.Count++
		z.LastActive = &t
		a.dirty = true
	}
	if condition == "tamper" || condition == "short" {
		z.LastTamper = &t
		a.dirty = true
	}
	a.active[zone] = active
}

// Get returns when counting started and a copy of every zone's record.
func (a *Activity) Get() (time.Time, map[int]ZoneActivity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[int]ZoneActivity, len(a.zones))
	for k, z := range a.zones {
		out[k] = *z
	}
	return a.since, out
}

// Persisted reports whether the record survives a restart.
func (a *Activity) Persisted() bool { return a.path != "" }

// Save writes the record if it's changed.
func (a *Activity) Save() error {
	a.mu.Lock()
	if !a.dirty || a.path == "" {
		a.mu.Unlock()
		return nil
	}
	f := activityFile{Since: a.since, Zones: map[string]*ZoneActivity{}}
	for k, z := range a.zones {
		c := *z
		f.Zones[strconv.Itoa(k)] = &c
	}
	a.dirty = false
	a.mu.Unlock()
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

// Run records the panel's zone events until ctx ends, saving every SaveEvery and at the end.
func (a *Activity) Run(ctx context.Context, p Panel) {
	events, stop := p.Subscribe()
	defer stop()
	tick := time.NewTicker(SaveEvery)
	defer tick.Stop()
	save := func() {
		if err := a.Save(); err != nil {
			a.log.Error("couldn't save zone activity", "err", err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			save()
			return
		case <-tick.C:
			save()
		case ev := <-events:
			if ev["type"] != "zone" {
				continue
			}
			zone, _ := ev["zone"].(int)
			active, _ := ev["active"].(bool)
			condition, _ := ev["condition"].(string)
			a.Record(zone, active, condition, time.Now())
		}
	}
}
