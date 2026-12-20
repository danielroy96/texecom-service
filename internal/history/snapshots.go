package history

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Snapshot is one copy of the panel's config memory, secrets and logs zeroed.
type Snapshot struct {
	ID       int       `json:"id"`
	Taken    time.Time `json:"taken"`
	Reason   string    `json:"reason"`
	Panel    string    `json:"panel"`    // the model, for the memory map that decodes it
	Firmware string    `json:"firmware"` // as the panel reported it
	Hash     string    `json:"hash"`     // sha256 of the stored bytes
}

var ErrNoSnapshot = errors.New("no such snapshot")

// Snapshots keeps config snapshots: an index (JSON lines) and one 32 KB file each.
type Snapshots struct {
	mu   sync.Mutex
	dir  string
	list []Snapshot // oldest first
}

func OpenSnapshots(dir string) (*Snapshots, error) {
	dir = filepath.Join(dir, "snapshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Snapshots{dir: dir}
	data, err := os.ReadFile(filepath.Join(dir, "index.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var snap Snapshot
		if json.Unmarshal(sc.Bytes(), &snap) == nil && snap.ID > 0 {
			if _, err := os.Stat(s.file(snap.ID)); err == nil {
				s.list = append(s.list, snap)
			}
		}
	}
	return s, nil
}

func (s *Snapshots) file(id int) string { return filepath.Join(s.dir, fmt.Sprintf("%06d.bin", id)) }

// Add stores data (already masked) unless it's the same as the latest snapshot. It returns the
// snapshot that now holds these settings, and whether it's a new one.
func (s *Snapshots) Add(data []byte, reason, panel, firmware string) (Snapshot, bool, error) {
	return s.AddAt(data, time.Now(), reason, panel, firmware)
}

// AddAt is Add for a read of the panel that began at taken. A snapshot's time is when its read
// began, not when it ended: a backup compare lays the app's writes since a snapshot over it, and a
// write made while the read was under way may or may not be in what was read.
func (s *Snapshots) AddAt(data []byte, taken time.Time, reason, panel, firmware string) (Snapshot, bool, error) {
	// A snapshot is the model's whole config memory (memmap.Map.ConfigBytes): 32 KB on most
	// panels, up to 256 KB on the Elite 640.
	if len(data) == 0 || len(data) > udl.MaxConfigSize {
		return Snapshot{}, false, fmt.Errorf("a snapshot is 1 to %d bytes, not %d", udl.MaxConfigSize, len(data))
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.list); n > 0 && s.list[n-1].Hash == hash {
		return s.list[n-1], false, nil
	}
	id := 1
	if n := len(s.list); n > 0 {
		id = s.list[n-1].ID + 1
	}
	snap := Snapshot{ID: id, Taken: taken.UTC(), Reason: reason, Panel: panel, Firmware: firmware, Hash: hash}
	if err := os.WriteFile(s.file(id), data, 0o600); err != nil {
		return Snapshot{}, false, err
	}
	line, _ := json.Marshal(snap)
	f, err := os.OpenFile(filepath.Join(s.dir, "index.jsonl"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return Snapshot{}, false, err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return Snapshot{}, false, err
	}
	if err := f.Sync(); err != nil {
		return Snapshot{}, false, err
	}
	s.list = append(s.list, snap)
	return snap, true, nil
}

// List is every snapshot, newest first.
func (s *Snapshots) List() []Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Snapshot{}, s.list...)
	slices.Reverse(out)
	return out
}

// Get returns a snapshot and its bytes.
func (s *Snapshots) Get(id int) (Snapshot, []byte, error) {
	s.mu.Lock()
	i := slices.IndexFunc(s.list, func(x Snapshot) bool { return x.ID == id })
	s.mu.Unlock()
	if i < 0 {
		return Snapshot{}, nil, ErrNoSnapshot
	}
	data, err := os.ReadFile(s.file(id))
	if err != nil {
		return Snapshot{}, nil, err
	}
	return s.list[i], data, nil
}

// Mask zeroes the given [start, end) ranges of data in place.
func Mask(data []byte, ranges [][2]int) {
	for _, r := range ranges {
		lo, hi := max(r[0], 0), min(r[1], len(data))
		if lo < hi {
			clear(data[lo:hi])
		}
	}
}

// ------------------------------------------------------------------------------- the diff

// FieldChange is one setting that differs between two snapshots.
type FieldChange struct {
	Resource string `json:"resource"`
	Number   int    `json:"number"`
	Item     string `json:"item"` // the item's name, if it has one (as in the newer snapshot)
	Field    string `json:"field"`
	Old      any    `json:"old"`
	New      any    `json:"new"`
}

// RawChange is a run of changed bytes no field of the memory map covers yet.
type RawChange struct {
	Address int    `json:"address"`
	Old     string `json:"old"` // hex
	New     string `json:"new"`
}

type Diff struct {
	Changes  []FieldChange `json:"changes"`
	Unmapped []RawChange   `json:"unmapped"`
}

// Compare decodes the differences between two snapshots through the memory map. Bytes in
// ignore (secrets, logs) never count.
func Compare(m *memmap.Map, ignore [][2]int, a, b []byte) Diff {
	d := Diff{Changes: []FieldChange{}, Unmapped: []RawChange{}}
	if len(b) < len(a) {
		a = a[:len(b)] // snapshots of one model are the same size; never read past the shorter
	}
	covered := make([]bool, len(a))
	for _, r := range ignore {
		for x := max(r[0], 0); x < min(r[1], len(a)); x++ {
			covered[x] = true
		}
	}
	for _, res := range m.Resources {
		for i := range res.Count {
			changed := false
			for _, f := range res.Fields {
				if !f.Stored() {
					continue
				}
				lo, hi := f.Addr(i), f.Addr(i)+f.Size
				for x := lo; x < hi && x < len(covered); x++ {
					covered[x] = true
				}
				if hi <= len(a) && !bytes.Equal(a[lo:hi], b[lo:hi]) {
					changed = true
				}
			}
			if !changed {
				continue
			}
			old, cur := decodeItem(res, i, a), decodeItem(res, i, b)
			name, _ := cur["name"].(string)
			for _, f := range res.Fields {
				if !same(old[f.Key], cur[f.Key]) {
					d.Changes = append(d.Changes, FieldChange{Resource: res.Key, Number: res.First + i,
						Item: name, Field: f.Key, Old: old[f.Key], New: cur[f.Key]})
				}
			}
		}
	}
	for x := 0; x < len(a); {
		if covered[x] || a[x] == b[x] {
			x++
			continue
		}
		end := x
		for end < len(a) && !covered[end] && a[end] != b[end] {
			end++
		}
		d.Unmapped = append(d.Unmapped, RawChange{x, hex.EncodeToString(a[x:end]), hex.EncodeToString(b[x:end])})
		x = end
	}
	return d
}

func decodeItem(res memmap.Resource, i int, mem []byte) map[string]any {
	v := map[string]any{}
	for _, f := range res.Fields {
		if f.Stored() && f.Addr(i)+f.Size <= len(mem) {
			v[f.Key] = f.Decode(mem[f.Addr(i) : f.Addr(i)+f.Size])
		}
	}
	for _, f := range res.Fields {
		if !f.Stored() {
			v[f.Key] = f.Derive(v)
		}
	}
	return v
}

// same compares decoded values, which can be lists or maps.
func same(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}
