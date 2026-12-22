package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
)

// Panel is what the keeper needs from the panel service.
type Panel interface {
	Info() (connect.PanelInfo, bool)
	Subscribe() (<-chan panel.Event, func())
}

type Timing struct {
	Every       time.Duration // read the logs and take a snapshot this often (daily)
	Retry       time.Duration // after a failed read (the panel ignoring UDL, no session)
	AfterChange time.Duration // wait this long after a programming session or site data change
}

func DefaultTiming() Timing {
	return Timing{Every: 24 * time.Hour, Retry: 30 * time.Second, AfterChange: 20 * time.Second}
}

// Keeper archives the event log and takes config snapshots: on start, daily, and (snapshots)
// after the panel logs a settings change.
type Keeper struct {
	Logs      *Logs
	Snapshots *Snapshots
	Writes    *Writes   // the write journal
	Tests     *TestRuns // panel tests run from the app
	// OnConfig, if set before Run, gets config memory (the ignored ranges zeroed) each time a snapshot reads it.
	OnConfig  func(m *memmap.Map, config []byte)
	panel     Panel
	mem       Reader
	protected [][2]int // config ranges never kept (gateway.protected)
	timing    Timing
	log       *slog.Logger

	// Log reads and snapshots each go one at a time, but don't wait for each other: a snapshot
	// takes about a minute, and the link puts a log someone asked for between its reads.
	work     sync.Mutex           // one log read at a time
	images   map[string]*logImage // each log as last read (under work)
	snapping sync.Mutex           // one snapshot at a time
	mu       sync.Mutex
	logsAt   time.Time // next log read due
	snapAt   time.Time // next snapshot due
	reason   string    // why the next snapshot is being taken
	askedAt  time.Time // when settings first changed outside the app since a snapshot; zero once one's taken
	wake     chan struct{}
}

// Open opens the archive and the snapshots in dir.
func Open(dir string, p Panel, mem Reader, protected [][2]int, timing Timing) (*Keeper, error) {
	logs, err := OpenLogs(dir)
	if err != nil {
		return nil, fmt.Errorf("log archive: %w", err)
	}
	snaps, err := OpenSnapshots(dir)
	if err != nil {
		return nil, fmt.Errorf("snapshots: %w", err)
	}
	writes, err := OpenWrites(dir)
	if err != nil {
		return nil, fmt.Errorf("write journal: %w", err)
	}
	tests, err := OpenTestRuns(dir)
	if err != nil {
		return nil, fmt.Errorf("test runs: %w", err)
	}
	now := time.Now()
	return &Keeper{Logs: logs, Snapshots: snaps, Writes: writes, Tests: tests, panel: p, mem: mem, protected: protected, timing: timing,
		log: slog.With("component", "history"), logsAt: now, snapAt: now, reason: "service started",
		wake: make(chan struct{}, 1)}, nil
}

func (k *Keeper) memmap() (*memmap.Map, connect.PanelInfo, error) {
	info, ok := k.panel.Info()
	if !ok {
		return nil, info, panel.ErrNoSession
	}
	m := memmap.For(info.Model, info.Firmware)
	if m == nil {
		return nil, info, fmt.Errorf("no memory map for a %q", info.Model)
	}
	return m, info, nil
}

// Ignored are the config ranges that snapshots zero and diffs skip: the logs, and gateway.protected.
// Codes and passwords are kept, so a snapshot is a whole backup.
func (k *Keeper) Ignored(m *memmap.Map) [][2]int {
	return memmap.Ranges(slices.Concat(k.protected, m.LogRanges()))
}

// Run keeps the archive and snapshots up to date until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	events, stop := k.panel.Subscribe()
	defer stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-events:
				k.onEvent(ev)
			}
		}
	}()
	for {
		k.mu.Lock()
		due := k.logsAt
		if k.snapAt.Before(due) {
			due = k.snapAt
		}
		k.mu.Unlock()
		t := time.NewTimer(max(time.Until(due), 0))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-k.wake:
			t.Stop()
			continue
		case <-t.C:
		}
		k.mu.Lock()
		now := time.Now()
		doLogs, doSnap, reason := !now.Before(k.logsAt), !now.Before(k.snapAt), k.reason
		k.mu.Unlock()
		if doLogs {
			err := k.syncLogs(ctx, doSnap) // the snapshot logs UDL in anyway: read over it
			k.mu.Lock()
			k.logsAt = time.Now().Add(k.next(err))
			k.mu.Unlock()
		}
		if doSnap {
			_, _, err := k.Snapshot(ctx, reason)
			k.mu.Lock()
			if !k.snapAt.After(now) { // unless a newer trigger came in meanwhile
				k.snapAt = time.Now().Add(k.next(err))
				if err == nil {
					k.reason = "daily"
				}
			}
			k.mu.Unlock()
		}
	}
}

func (k *Keeper) next(err error) time.Duration {
	if err == nil {
		return k.timing.Every
	}
	wait := k.timing.Retry
	if errors.Is(err, panel.ErrNoSession) || errors.Is(err, panelmem.ErrNoSession) {
		wait = min(wait, 5*time.Second) // the panel session is still starting
	}
	if !errors.Is(err, context.Canceled) {
		k.log.Info("will try again", "in", wait, "err", err)
	}
	return wait
}

func (k *Keeper) onEvent(ev panel.Event) {
	if ev["type"] != "log" {
		return
	}
	le := connect.LogEvent{}
	le.Code, _ = ev["code"].(int)
	le.Group, _ = ev["group"].(int)
	le.Parameter, _ = ev["parameter"].(int)
	le.Areas, _ = ev["areas"].(int)
	le.Timestamp, _ = ev["panel_time"].(string)
	fromApp, _ := ev["from_app"].(bool) // panel.Service matched it to a command it sent
	appUser, _ := ev["app_user"].(string)
	if err := k.Logs.Add("system", le, fromApp, appUser); err != nil {
		k.log.Error("couldn't archive a log event", "err", err)
	}
	m, _, _ := k.memmap()
	if memmap.RulesFor(m).OutsideChange(le.Code) {
		reason := map[int]string{59: "engineer left programming", 100: "site data changed"}[le.Code]
		if reason == "" {
			reason = strings.ToLower(connect.LogEvents[le.Code])
		}
		k.changedOutside(reason)
	}
}

// SnapshotSoon takes a snapshot shortly (the panel ignores UDL for a while after a keypad's
// been used).
func (k *Keeper) SnapshotSoon(reason string) {
	k.mu.Lock()
	k.snapAt, k.reason = time.Now().Add(k.timing.AfterChange), reason
	k.mu.Unlock()
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// changedOutside: the panel's settings were changed other than from the app (at a keypad, or by
// Wintex), so the latest snapshot is behind until the next one (SnapshotDue).
func (k *Keeper) changedOutside(reason string) {
	k.mu.Lock()
	if k.askedAt.IsZero() {
		k.askedAt = time.Now()
	}
	k.mu.Unlock()
	k.SnapshotSoon(reason)
}

// SnapshotDue says when the settings were changed outside the app with no snapshot since; ok is
// false when the latest snapshot (with the app's own writes, from the journal) is current.
func (k *Keeper) SnapshotDue() (asked time.Time, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.askedAt, !k.askedAt.IsZero()
}

// SyncLogs reads every log from the panel and archives what's new.
func (k *Keeper) SyncLogs(ctx context.Context) error { return k.syncLogs(ctx, false) }

// syncLogs: with udl, logs read whole go over UDL even when it isn't logged in yet.
func (k *Keeper) syncLogs(ctx context.Context, udl bool) error {
	m, _, err := k.memmap()
	if err != nil {
		return err
	}
	for _, lg := range m.Logs {
		if err := k.syncLog(ctx, lg, link.Low, udl); err != nil {
			return err
		}
	}
	return nil
}

// LogWholeEvery is how often a log is read whole: between, a sync reads only the slots written
// since the last read (updateLog), and the whole log only when it's been rewritten.
const LogWholeEvery = 12 * time.Hour

// SyncLog reads what's new in one log from the panel and archives it.
func (k *Keeper) SyncLog(ctx context.Context, lg memmap.Log, p link.Priority) error {
	return k.syncLog(ctx, lg, p, false)
}

func (k *Keeper) syncLog(ctx context.Context, lg memmap.Log, p link.Priority, udl bool) error {
	k.work.Lock()
	defer k.work.Unlock()
	src, _ := k.panel.(LogSource)
	img := k.images[lg.Key]
	var err error
	if img == nil || lg.Pointer == 0 || time.Since(img.whole) >= LogWholeEvery {
		img, err = readLogImage(ctx, src, k.mem, lg, p, 0, udl || k.udlUp())
	} else {
		udlWhole := udl || img.udl
		img, err = updateLog(ctx, src, k.mem, lg, p, img)
		if errors.Is(err, errLogRewritten) {
			img, err = readLogImage(ctx, src, k.mem, lg, p, 0, udlWhole || k.udlUp())
		}
	}
	if err != nil {
		delete(k.images, lg.Key) // read it whole next time
		return err
	}
	if k.images == nil {
		k.images = map[string]*logImage{}
	}
	k.images[lg.Key] = img
	records := img.records(lg)
	var sent SentBy
	if m, ok := k.panel.(interface {
		SentBy(connect.LogEvent) (string, bool)
	}); ok {
		sent = m.SentBy
	}
	added, err := k.Logs.Merge(lg.Key, records, sent)
	if err != nil {
		return err
	}
	if added > 0 {
		k.log.Info("archived log entries", "log", lg.Key, "new", added, "on_panel", len(records))
	}
	return nil
}

// udlUp: UDL is logged in, so reading over it adds no login to the panel's log.
func (k *Keeper) udlUp() bool {
	m, ok := k.mem.(interface{ Status() (bool, string) })
	if !ok {
		return false
	}
	up, _ := m.Status()
	return up
}

// Snapshot reads the whole of config memory (low priority, so arming never waits) and keeps
// it if anything's changed since the last one.
func (k *Keeper) Snapshot(ctx context.Context, reason string) (Snapshot, bool, error) {
	m, info, err := k.memmap()
	if err != nil {
		return Snapshot{}, false, err
	}
	k.snapping.Lock()
	defer k.snapping.Unlock()
	began := time.Now()
	data, err := k.mem.Read(ctx, link.Low, 0, m.ConfigBytes(), 0)
	if err != nil {
		return Snapshot{}, false, err
	}
	defer func() { // a change asked for before this read began is in it
		k.mu.Lock()
		if !k.askedAt.IsZero() && !k.askedAt.After(began) {
			k.askedAt = time.Time{}
		}
		k.mu.Unlock()
	}()
	Mask(data, k.Ignored(m))
	if k.OnConfig != nil {
		k.OnConfig(m, data)
	}
	snap, added, err := k.Snapshots.AddAt(data, began, reason, info.Model, info.Firmware)
	if err != nil {
		return Snapshot{}, false, err
	}
	if added {
		k.log.Info("config snapshot", "id", snap.ID, "reason", reason)
	} else {
		k.log.Info("config unchanged since the last snapshot", "id", snap.ID, "reason", reason)
	}
	return snap, added, nil
}

// Diff compares two snapshots.
func (k *Keeper) Diff(a, b int) (Snapshot, Snapshot, Diff, error) {
	sa, da, err := k.Snapshots.Get(a)
	if err != nil {
		return Snapshot{}, Snapshot{}, Diff{}, err
	}
	sb, db, err := k.Snapshots.Get(b)
	if err != nil {
		return Snapshot{}, Snapshot{}, Diff{}, err
	}
	m := memmap.For(sb.Panel, sb.Firmware)
	if m == nil || sa.Panel != sb.Panel {
		return Snapshot{}, Snapshot{}, Diff{}, fmt.Errorf("can't compare: no memory map for %q, or the panels differ", sb.Panel)
	}
	return sa, sb, Compare(m, k.Ignored(m), da, db), nil
}
