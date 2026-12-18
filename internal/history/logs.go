// Package history keeps what the panel itself forgets: every event-log entry, after the panel
// has overwritten it (the system log holds 500, the alarm log 20), and snapshots of the panel's
// settings, so a change can be shown as "what changed since…".
//
// Both live in the service's data directory (config data_dir), a volume in the container.
// Snapshots have every secret zeroed, but they're still the whole configuration: keep them off
// Git.
package history

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
)

// Reader reads config memory (panelmem.Memory).
type Reader interface {
	Read(ctx context.Context, p link.Priority, addr, length int, maxAge time.Duration) ([]byte, error)
}

// Record is one entry of a log as the panel holds it, with its slot.
type Record struct {
	Slot int
	connect.LogEvent
}

// LogSource reads the system log over Connect (panel.Service): the slot written next, and n
// 8-byte entries from a slot on.
type LogSource interface {
	LogPointer(ctx context.Context, p link.Priority) (int, error)
	LogEvents(ctx context.Context, p link.Priority, slot, n int) ([]byte, error)
}

// ReadLog reads one of the panel's logs, oldest first. A log the panel serves over Connect
// (memmap.Log.Connect) is read that way when src isn't nil, so no UDL login is needed; if that
// fails, or for the other logs, it's read over UDL (ReadPanelLog).
func ReadLog(ctx context.Context, src LogSource, mem Reader, lg memmap.Log, p link.Priority, maxAge time.Duration) ([]Record, error) {
	if src != nil && lg.Connect {
		records, err := readLogConnect(ctx, src, lg, p)
		if err == nil {
			return records, nil
		}
		if ctx.Err() != nil || errors.Is(err, panel.ErrNoSession) { // UDL needs the session too
			return nil, err
		}
		slog.Warn("couldn't read the log over Connect: reading it over UDL", "log", lg.Key, "err", err)
	}
	return ReadPanelLog(ctx, mem, lg, p, maxAge)
}

func readLogConnect(ctx context.Context, src LogSource, lg memmap.Log, p link.Priority) ([]Record, error) {
	next, err := src.LogPointer(ctx, p)
	if err != nil {
		return nil, err
	}
	if next < 0 || next >= lg.Entries {
		return nil, fmt.Errorf("log pointer %d out of range", next)
	}
	size := lg.EntrySize()
	data := make([]byte, 0, lg.Entries*size)
	for slot := 0; slot < lg.Entries; slot += connect.MaxLogEvents {
		n := min(connect.MaxLogEvents, lg.Entries-slot)
		b, err := src.LogEvents(ctx, p, slot, n)
		if err != nil {
			return nil, err
		}
		if len(b) != n*size {
			return nil, fmt.Errorf("log entries from slot %d: %d bytes, want %d", slot, len(b), n*size)
		}
		data = append(data, b...)
	}
	lg.RecordSize = size
	return orderLog(lg, next, data), nil
}

// ReadPanelLog reads one of the panel's logs over UDL, oldest first: in the order the panel wrote
// them when the log has a pointer, else in slot order.
func ReadPanelLog(ctx context.Context, mem Reader, lg memmap.Log, p link.Priority, maxAge time.Duration) ([]Record, error) {
	next := 0
	if lg.Pointer != 0 {
		ptr, err := mem.Read(ctx, p, lg.Pointer, lg.PointerLen(), maxAge)
		if err != nil {
			return nil, err
		}
		for i, b := range ptr {
			next |= int(b) << (8 * i)
		}
	}
	data, err := mem.Read(ctx, p, lg.Base, lg.Entries*lg.RecordSize, maxAge)
	if err != nil {
		return nil, err
	}
	if lg.HighAreas != 0 && lg.RecordSize == 8 {
		// Put each entry's second area byte after its record, as a LOG message has it.
		high, err := mem.Read(ctx, p, lg.HighAreas, lg.Entries, maxAge)
		if err != nil {
			return nil, err
		}
		nine := make([]byte, 0, lg.Entries*9)
		for i := range lg.Entries {
			nine = append(append(nine, data[i*8:(i+1)*8]...), high[i])
		}
		data, lg.RecordSize = nine, 9
	}
	return orderLog(lg, next, data), nil
}

// orderLog turns a log's slots into records, oldest first, given the slot written next.
func orderLog(lg memmap.Log, next int, data []byte) []Record {
	out := []Record{}
	for k := lg.Entries; k >= 1; k-- {
		i := ((next-k)%lg.Entries + lg.Entries) % lg.Entries // oldest is the one at the pointer
		if lg.Pointer == 0 {
			i = lg.Entries - k
		}
		rec := data[i*lg.RecordSize : (i+1)*lg.RecordSize]
		if blank(rec[:8]) { // the record proper: a stored area byte or mask may be filled apart
			continue
		}
		out = append(out, Record{i, connect.DecodeLogRecord(rec)})
	}
	return out
}

func blank(b []byte) bool {
	ff, zero := true, true
	for _, x := range b {
		ff = ff && x == 0xFF
		zero = zero && x == 0
	}
	return ff || zero
}

// Entry is one archived log entry.
type Entry struct {
	ID        int64     `json:"id"`
	Log       string    `json:"log"`
	Code      int       `json:"code"`
	Group     int       `json:"group"`
	Parameter int       `json:"parameter"`
	Areas     int       `json:"areas"`
	PanelTime string    `json:"panel_time"`
	Source    string    `json:"source"` // "pushed" (Connect, as it happened) or "read" (from the panel's log)
	Stored    time.Time `json:"stored"`
	// FromApp: the entry records a command this service sent (from the app or Home Assistant),
	// matched when it was archived (panel.Service.NoteCommand). AppUser is who asked, if known.
	FromApp bool   `json:"from_app,omitempty"`
	AppUser string `json:"app_user,omitempty"`
}

// SentBy says whether a log entry records a command this service sent, and who asked for it
// (panel.Service.SentBy).
type SentBy func(connect.LogEvent) (by string, ok bool)

// Sources of an entry.
const (
	Pushed = "pushed"
	Read   = "read"
)

// key is what makes two entries the same event. The panel can log the same thing twice in a
// second, so entries are matched by count, not as a set.
func (e Entry) key() string {
	return fmt.Sprintf("%s|%s|%d|%d|%d", e.Log, e.PanelTime, e.Code, e.Parameter, e.Areas)
}

func entryOf(log string, ev connect.LogEvent, source string, now time.Time) Entry {
	return Entry{Log: log, Code: ev.Code, Group: ev.Group, Parameter: ev.Parameter, Areas: ev.Areas,
		PanelTime: ev.Timestamp, Source: source, Stored: now.UTC()}
}

// Logs is the archive: an append-only JSON-lines file, held in memory (a few thousand entries a
// year).
type Logs struct {
	mu      sync.Mutex
	f       *os.File
	entries []Entry
	nextID  int64
	read    map[string]*readState // per log, after it's been read from the panel since we started
	log     *slog.Logger
}

type readState struct {
	at     time.Time
	lastID int64          // entries after this came later than the read, so the panel still has them
	held   map[int64]bool // entries the read found on the panel
}

// OpenLogs opens (or creates) the archive in dir.
func OpenLogs(dir string) (*Logs, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "log.jsonl")
	l := &Logs{nextID: 1, read: map[string]*readState{}, log: slog.With("component", "history")}
	if data, err := os.ReadFile(path); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		bad := 0
		for sc.Scan() {
			var e Entry
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil || e.ID == 0 {
				bad++ // a line cut short by a crash: skip it
				continue
			}
			l.entries = append(l.entries, e)
			l.nextID = max(l.nextID, e.ID+1)
		}
		if bad > 0 {
			l.log.Warn("skipped unreadable lines in the log archive", "lines", bad)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	l.f = f
	return l, nil
}

func (l *Logs) Close() error { return l.f.Close() }

// append stores entries (with l.mu held).
func (l *Logs) append(es []Entry) error {
	if len(es) == 0 {
		return nil
	}
	var buf bytes.Buffer
	for i := range es {
		es[i].ID = l.nextID
		l.nextID++
		line, _ := json.Marshal(es[i])
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if _, err := l.f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := l.f.Sync(); err != nil {
		return err
	}
	l.entries = append(l.entries, es...)
	return nil
}

// Add archives an event Connect pushed as it happened (they're system log entries). fromApp and
// appUser say whether it records a command this service sent, and who asked for it.
func (l *Logs) Add(log string, ev connect.LogEvent, fromApp bool, appUser string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := entryOf(log, ev, Pushed, time.Now())
	e.FromApp, e.AppUser = fromApp, appUser
	return l.append([]Entry{e})
}

// Merge adds what a read of the panel's log found that the archive doesn't have yet, and
// returns how many that was. Records are oldest first. sent (which may be nil) marks the new
// entries that record a command this service sent.
func (l *Logs) Merge(log string, records []Record, sent SentBy) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	byKey := map[string][]int64{} // archived entries' IDs per key, oldest first
	for _, e := range l.entries {
		if e.Log == log {
			byKey[e.key()] = append(byKey[e.key()], e.ID)
		}
	}
	now := time.Now()
	seen := map[string]int{}
	var add []Entry
	for _, r := range records {
		e := entryOf(log, r.LogEvent, Read, now)
		k := e.key()
		seen[k]++
		if seen[k] > len(byKey[k]) {
			if sent != nil {
				e.AppUser, e.FromApp = sent(r.LogEvent)
			}
			add = append(add, e)
		}
	}
	if err := l.append(add); err != nil {
		return 0, err
	}
	for _, e := range add {
		byKey[e.key()] = append(byKey[e.key()], e.ID)
	}
	// What's on the panel now: per key, the newest as many as the read found.
	st := &readState{at: now, lastID: l.nextID - 1, held: map[int64]bool{}}
	for k, n := range seen {
		ids := byKey[k]
		for _, id := range ids[max(0, len(ids)-n):] {
			st.held[id] = true
		}
	}
	l.read[log] = st
	return len(add), nil
}

// ReadAt is when the log was last read from the panel (zero: not since the service started).
func (l *Logs) ReadAt(log string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.read[log]; st != nil {
		return st.at
	}
	return time.Time{}
}

// Query picks out entries.
type Query struct {
	Log    string
	From   string // panel time, inclusive: "2026-12-01" or "2026-12-01 08:00:00"
	To     string // panel time, inclusive; a date alone means the whole day
	Codes  []int  // only these event codes (none: all)
	Cursor string // carry on after this (Page.Next)
	Limit  int
}

// Item is an entry as the API serves it.
type Item struct {
	Entry
	Name string `json:"name"`
	// GroupWord is what the keypad puts after the event's text for its group ("Armed", "Alarm",
	// "Restore"), or "".
	GroupWord string `json:"group_word"`
	// OnPanel: whether the panel still holds it, as of the last read (null before one).
	OnPanel *bool `json:"on_panel"`
}

// Page is one page of a query, newest first.
type Page struct {
	Entries []Item `json:"entries"`
	Next    string `json:"next"` // the cursor for older entries; "" when there are none
	Total   int    `json:"total"`
}

func cursorOf(e Entry) string { return e.PanelTime + "|" + strconv.FormatInt(e.ID, 10) }

// newer orders entries newest first: by panel time, then as archived.
func newer(a, b Entry) int {
	if c := strings.Compare(b.PanelTime, a.PanelTime); c != 0 {
		return c
	}
	return int(b.ID - a.ID)
}

// Find runs a query.
func (l *Logs) Find(q Query) Page {
	l.mu.Lock()
	defer l.mu.Unlock()
	to := q.To
	if len(to) == len("2006-01-02") {
		to += " 23:59:59"
	}
	var match []Entry
	for _, e := range l.entries {
		if e.Log != q.Log || (q.From != "" && e.PanelTime < q.From) || (to != "" && e.PanelTime > to) {
			continue
		}
		if len(q.Codes) > 0 && !slices.Contains(q.Codes, e.Code) {
			continue
		}
		match = append(match, e)
	}
	slices.SortFunc(match, newer)
	start := 0
	if q.Cursor != "" {
		t, idStr, _ := strings.Cut(q.Cursor, "|")
		id, _ := strconv.ParseInt(idStr, 10, 64)
		at := Entry{PanelTime: t, ID: id}
		start = len(match)
		for i, e := range match {
			if newer(at, e) < 0 { // e comes after the cursor
				start = i
				break
			}
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = len(match)
	}
	end := min(len(match), start+limit)
	page := Page{Entries: []Item{}, Total: len(match)}
	st := l.read[q.Log]
	for _, e := range match[start:end] {
		it := Item{Entry: e, Name: connect.LogEventName(e.Code), GroupWord: connect.LogGroupWords[e.Group]}
		if st != nil {
			on := st.held[e.ID] || e.ID > st.lastID
			it.OnPanel = &on
		}
		page.Entries = append(page.Entries, it)
	}
	if end < len(match) && end > start {
		page.Next = cursorOf(match[end-1])
	}
	return page
}
