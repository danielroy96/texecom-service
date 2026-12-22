package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
)

// Settings are read for the dashboard in one of three ways (GET /v1/config):
//
//   - ?fresh=1: from the panel, now.
//   - by default: from the cache when it was read less than CacheAge ago, else from the panel.
//   - ?stale=1: from the cache however old, at once, so a page shows straight away. When what's
//     cached is older than CacheAge, or from before a change was made or logged, the resource is
//     read again from the panel behind the answer ("checking": true), and a "config" event on
//     /v1/events says when that's done and which items changed.
//
// Every answer says when its oldest bytes were read ("read_at"). Stale bytes are only ever shown:
// writes, expect checks and code checks always read within their own age.

// readMode is a config GET's maxAge: 0 for ?fresh=1, panelmem.AnyAge for ?stale=1, else CacheAge.
func readMode(r *http.Request) time.Duration {
	q := r.URL.Query()
	switch {
	case q.Get("fresh") != "":
		return 0
	case q.Get("stale") != "":
		return panelmem.AnyAge
	}
	return CacheAge
}

// readItems decodes the items at indexes idx, reading every field of all of them in one planned
// read (panelmem.ReadSpans), each field's bytes cached up to age.
func (s *Server) readItems(ctx context.Context, res memmap.Resource, idx []int, age time.Duration, p link.Priority) ([]map[string]any, panelmem.ReadInfo, error) {
	var spans []panelmem.Span
	for _, i := range idx {
		for _, f := range res.Fields {
			if f.Stored() {
				spans = append(spans, panelmem.Span{Lo: f.Addr(i), Hi: f.Addr(i) + f.Size})
			}
		}
	}
	data, info, err := s.mem.ReadSpans(ctx, p, spans, age)
	if err != nil {
		return nil, panelmem.ReadInfo{}, err
	}
	items := make([]map[string]any, 0, len(idx))
	k := 0
	for _, i := range idx {
		values := map[string]any{}
		for _, f := range res.Fields {
			if f.Stored() {
				values[f.Key] = f.Decode(data[k])
				if f.Kind == memmap.Secret && s.overlapsProtected(f.Addr(i), f.Size) {
					values[f.Key] = values[f.Key] != "" // never read out: only whether one is set
				}
				k++
			}
		}
		for _, f := range res.Fields {
			if !f.Stored() {
				values[f.Key] = f.Derive(values)
			}
		}
		item := map[string]any{"number": res.First + i, "values": values}
		if res.Key == "users" {
			item["available"] = availableUser(res.First+i, values)
		}
		items = append(items, item)
	}
	return items, info, nil
}

// readItem decodes item i, reading each field's bytes (cached up to age).
func (s *Server) readItem(ctx context.Context, res memmap.Resource, i int, age time.Duration, p link.Priority) (map[string]any, error) {
	items, _, err := s.readItems(ctx, res, []int{i}, age, p)
	if err != nil {
		return nil, err
	}
	return items[0], nil
}

// allIndexes is 0..n-1.
func allIndexes(n int) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	return idx
}

// freshness is what a config answer says about its bytes, and starts a read again behind a
// stale (?stale=1) answer that's out of date.
func (s *Server) freshness(res memmap.Resource, info panelmem.ReadInfo, age time.Duration) map[string]any {
	out := map[string]any{}
	if !info.Oldest.IsZero() {
		out["read_at"] = info.Oldest
	}
	if age == panelmem.AnyAge {
		stale := info.Invalidated || time.Since(info.Oldest) >= CacheAge
		out["stale"] = stale
		out["checking"] = stale && s.cache.queue(res.Key)
	}
	s.cache.viewed(res.Key)
	return out
}

// ------------------------------------------------------------------------ reading again behind

// configCache reads resources again behind stale answers, one at a time, and says what changed.
type configCache struct {
	mu       sync.Mutex
	queued   []string
	inFlight string
	seen     map[string]time.Time // when each resource was last asked for
	failed   map[string]time.Time // when reading each again last failed
	wake     chan struct{}
	subs     map[chan panel.Event]struct{}
	watchers int // /v1/events streams open: someone has the dashboard open
}

func newConfigCache() *configCache {
	return &configCache{seen: map[string]time.Time{}, failed: map[string]time.Time{}, wake: make(chan struct{}, 1), subs: map[chan panel.Event]struct{}{}}
}

// RetryFailed is how long after reading a resource again failed (not for the panel being busy,
// which waits its turn) it isn't tried again: the app reads again on the failure's event, and
// would otherwise ask again at once.
const RetryFailed = 30 * time.Second

// queue asks for key to be read again (once, if it's already waiting or being read). It reports
// whether the answer that asked for it is being checked: not for a while after a failed check.
func (c *configCache) queue(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.failed[key]) < RetryFailed {
		return false
	}
	if c.inFlight != key && !slices.Contains(c.queued, key) {
		c.queued = append(c.queued, key)
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}

func (c *configCache) viewed(key string) {
	c.mu.Lock()
	c.seen[key] = time.Now()
	c.mu.Unlock()
}

// next takes the first queued resource, marking it in flight ("" if none).
func (c *configCache) next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight = ""
	if len(c.queued) == 0 {
		return ""
	}
	c.inFlight, c.queued = c.queued[0], c.queued[1:]
	return c.inFlight
}

// recent are the resources asked for in the last while, while a dashboard is open: the ones to
// read again when the panel logs that its settings may have changed.
func (c *configCache) recent(within time.Duration) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watchers == 0 {
		return nil
	}
	var out []string
	for k, at := range c.seen {
		if time.Since(at) < within {
			out = append(out, k)
		}
	}
	return out
}

// subscribe gives the config events, for /v1/events; it counts as someone watching.
func (c *configCache) subscribe() (<-chan panel.Event, func()) {
	ch := make(chan panel.Event, 16)
	c.mu.Lock()
	c.subs[ch] = struct{}{}
	c.watchers++
	c.mu.Unlock()
	return ch, func() {
		c.mu.Lock()
		delete(c.subs, ch)
		c.watchers--
		c.mu.Unlock()
	}
}

func (c *configCache) publish(ev panel.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.subs {
		select {
		case ch <- ev:
		default: // a slow stream misses it; the app reads again when it reconnects
		}
	}
}

// RecentWithin is how long after a page last asked for a resource a change logged at the panel
// still reads it again behind (while a dashboard is open).
const RecentWithin = 30 * time.Minute

// RunConfigCache reads resources again behind stale answers until ctx ends. The reads are low
// priority, so arming and keys never wait on them; while the panel isn't taking UDL logins, they
// wait and keep the stale bytes on show.
func (s *Server) RunConfigCache(ctx context.Context) {
	for {
		key := s.cache.next()
		if key == "" {
			select {
			case <-ctx.Done():
				return
			case <-s.cache.wake:
				continue
			}
		}
		wait, err := s.recheck(ctx, key)
		if err == nil {
			continue
		}
		if wait > 0 {
			s.cache.retry(key)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			continue
		}
		s.log.Debug("couldn't read settings again", "resource", key, "err", err)
		s.cache.mu.Lock()
		s.cache.failed[key] = time.Now()
		s.cache.mu.Unlock()
		s.cache.publish(panel.Event{"type": "config", "resource": key, "error": errText(err)["error"]})
	}
}

// retry puts key, which couldn't be read just now, back at the front of the queue.
func (c *configCache) retry(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inFlight = ""
	if !slices.Contains(c.queued, key) {
		c.queued = append([]string{key}, c.queued...)
	}
}

// recheck reads a resource from the panel again and says which items changed from what was
// cached. When the panel isn't taking UDL (busy, or paused after a refused login), it returns
// how long to wait before trying again.
func (s *Server) recheck(ctx context.Context, key string) (time.Duration, error) {
	m, err := s.memmap()
	if err != nil {
		return 0, err
	}
	res, ok := m.Resource(key)
	if !ok {
		return 0, errors.New("no such resource")
	}
	idx := allIndexes(res.Count)
	before, _, err := s.readItems(ctx, res, idx, panelmem.AnyAge, link.Low)
	if err == nil {
		var after []map[string]any
		var info panelmem.ReadInfo
		if after, info, err = s.readItems(ctx, res, idx, 0, link.Low); err == nil {
			changed := []int{}
			for i := range after {
				if !reflect.DeepEqual(before[i]["values"], after[i]["values"]) {
					changed = append(changed, res.First+idx[i])
				}
			}
			if len(changed) > 0 {
				s.log.Info("settings changed on the panel", "resource", key, "items", changed)
			}
			s.cache.publish(panel.Event{"type": "config", "resource": key, "items": changed, "read_at": info.Oldest})
			return 0, nil
		}
	}
	switch {
	case errors.Is(err, panelmem.ErrBusy):
		return max(time.Until(s.mem.BusyUntil()), time.Second) + 5*time.Second, err
	case errors.Is(err, panelmem.ErrLoginPaused):
		return max(time.Until(s.mem.PausedUntil()), time.Second), err
	}
	return 0, err
}

// warmCache fills the cache from the latest snapshot once the panel says what it is, if the
// snapshot is of the same model and firmware: settings pages then show at once after a restart,
// when the panel isn't taking UDL logins for a while. Seeded bytes are stale, so they're read
// again behind the first page that shows them. Ranges the snapshot holds as zeros aren't seeded.
func (s *Server) warmCache(ctx context.Context) {
	if s.History == nil {
		return
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if _, ok := s.panel.Info(); ok {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
	info, _ := s.panel.Info()
	m, match := memmap.Resolve(info.Model, info.Firmware)
	list := s.History.Snapshots.List()
	if m == nil || match != memmap.MatchExact || len(list) == 0 {
		return
	}
	latest := list[0]
	for _, snap := range list {
		if snap.Taken.After(latest.Taken) {
			latest = snap
		}
	}
	if latest.Panel != info.Model || latest.Firmware != info.Firmware {
		return
	}
	_, data, err := s.History.Snapshots.Get(latest.ID)
	if err != nil {
		s.log.Warn("couldn't read the latest snapshot to warm the settings cache", "err", err)
		return
	}
	s.mem.Seed(data, latest.Taken, slices.Concat(s.History.Ignored(m), m.MissingSecrets(data)))
	if s.History.OnConfig != nil {
		s.History.OnConfig(m, data)
	}
	s.log.Info("settings cache warmed from a snapshot", "snapshot", latest.ID, "taken", latest.Taken)
}
