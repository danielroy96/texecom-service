// Package panelmem reads and writes the panel's memory over UDL, on the service's panel link.
//
// It logs in to UDL when first needed and keeps the login alive with heartbeats while it's in
// use: a login can add a "Download Start" entry to the panel's log (not always), so it doesn't
// log in per request. Config memory reads are cached in 16-byte blocks, kept until the service
// stops: a write or a change at the keypad marks them stale rather than dropping them.
package panelmem

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

var (
	ErrNoSession    = errors.New("no panel session")
	ErrLoginRefused = errors.New("the panel refused the UDL login: check the UDL password")
	ErrLoginPaused  = errors.New("UDL login paused after the panel refused one")
	ErrNotAcked     = errors.New("the panel didn't acknowledge the write")
	errBadLogin     = errors.New("unexpected UDL login reply")
	// ErrBusy: the panel ignored a UDL login, so for a short while every request gets this at
	// once instead of waiting on another login that won't be answered.
	ErrBusy = errors.New("the panel isn't taking UDL logins just now: it ignores them for about a minute after someone types at a keypad, while an engineer is in the menu, and just after this service restarts")
)

// block is the cache's unit: small, so scattered fields are cached without reading round them.
const block = 16

// Source gives the current panel link, or nil while there's no session.
type Source interface{ Link() *link.Link }

type Timing struct {
	Heartbeat    time.Duration // Wintex sends one every 10 s
	LoginRetry   time.Duration // the wait before asking again when a login gets no reply
	Hold         time.Duration // keep the login this long after the last use
	LoginBackoff time.Duration // after refused logins: wrong passwords can lock UDL out
	// RefusalRetry is the wait after a first refusal; a second refusal in a row waits
	// LoginBackoff. The panel has refused a right password just after a keypad was used
	// (2026-12-06), so one refusal isn't proof of a wrong one. Zero: always LoginBackoff.
	RefusalRetry time.Duration
	BusyWait     time.Duration // after an unanswered login: answer ErrBusy at once for this long
}

func DefaultTiming() Timing {
	return Timing{Heartbeat: 8 * time.Second, Hold: 5 * time.Minute, LoginBackoff: 10 * time.Minute, LoginRetry: 3 * time.Second,
		BusyWait: 15 * time.Second, RefusalRetry: 90 * time.Second}
}

type Memory struct {
	src      Source
	password string
	timing   Timing
	log      *slog.Logger

	// loginMu is held while logging in, so only one login is under way; mu guards the fields below
	// and is never held while waiting on the panel: a login the panel ignores takes seconds, and
	// Status and BusyUntil answer meanwhile. loginMu is taken first.
	loginMu     sync.Mutex
	mu          sync.Mutex
	session     *link.Link
	banner      string
	lastUsed    time.Time
	pausedUntil time.Time
	refusals    int // refused logins in a row
	busyUntil   time.Time
	logins      int

	cacheMu sync.Mutex
	cache   []byte      // config memory, grown on demand up to udl.MaxConfigSize
	fetched []time.Time // per block of cache: when the read that filled it started (zero: never)
	// invalidated is the last Invalidate: blocks fetched before it are stale (only AnyAge reads
	// use them), and a read that started before it doesn't fill the cache.
	invalidated time.Time
}

func New(src Source, password string, timing Timing) *Memory {
	return &Memory{src: src, password: password, timing: timing, log: slog.With("component", "udl")}
}

// PausedUntil is when UDL will next be tried after a refused login (zero when it isn't paused).
func (m *Memory) PausedUntil() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Now().Before(m.pausedUntil) {
		return m.pausedUntil
	}
	return time.Time{}
}

// BusyUntil is when UDL will next be tried, after an unanswered login (zero when it isn't).
func (m *Memory) BusyUntil() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Now().Before(m.busyUntil) {
		return m.busyUntil
	}
	return time.Time{}
}

// Status reports whether a UDL login is up, and the panel's UDL banner.
func (m *Memory) Status() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session != nil && m.session == m.src.Link(), m.banner
}

func (m *Memory) acquire(ctx context.Context) (*link.Link, error) {
	l := m.src.Link()
	if l == nil {
		return nil, ErrNoSession
	}
	if m.use(l) {
		return l, nil
	}
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	if m.use(l) { // another request logged in meanwhile
		return l, nil
	}
	if err := m.login(ctx, l); err != nil {
		return nil, err
	}
	m.use(l)
	return l, nil
}

// use reports whether l has a UDL login up, and if so counts as a use of it (Timing.Hold).
func (m *Memory) use(l *link.Link) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l == nil || m.session != l {
		return false
	}
	m.lastUsed = time.Now()
	return true
}

// login logs in on l. The caller holds loginMu.
func (m *Memory) login(ctx context.Context, l *link.Link) error {
	m.mu.Lock()
	paused, busy := time.Now().Before(m.pausedUntil), time.Now().Before(m.busyUntil)
	if !paused && !busy {
		m.session = nil
	}
	m.mu.Unlock()
	if paused {
		return ErrLoginPaused
	}
	if busy {
		return ErrBusy
	}
	challenge, err := l.UDL(ctx, link.Normal, []byte{udl.Login}, 0)
	if errors.Is(err, link.ErrTimeout) {
		// Seen twice (2026-12-03 and -04): the first login after the service (re)connects gets no
		// reply, and one a little later works. Try once more before giving up.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.timing.LoginRetry):
		}
		challenge, err = l.UDL(ctx, link.Normal, []byte{udl.Login}, 0)
	}
	if errors.Is(err, link.ErrTimeout) {
		// The panel ignores new UDL logins (Connect carries on) for about a minute after a key is
		// pressed at any keypad, virtual ones included, while an engineer is in the menu, and
		// just after the service reconnects. Being set doesn't stop it (checked 2026-12-04).
		// Requests meanwhile get ErrBusy at once rather than queueing behind more logins.
		if m.timing.BusyWait > 0 {
			m.mu.Lock()
			m.busyUntil = time.Now().Add(m.timing.BusyWait)
			m.mu.Unlock()
		}
		return ErrBusy
	}
	if err != nil {
		return err
	}
	if len(challenge) == 0 || challenge[0] != udl.Login {
		return fmt.Errorf("%w: % x", errBadLogin, challenge[:min(4, len(challenge))])
	}
	reply, err := l.UDL(ctx, link.Normal, append([]byte{udl.Login}, m.password...), 4*time.Second)
	if err != nil {
		return err
	}
	banner := udl.LoginBanner(reply)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logins++
	if banner == "" {
		m.refusals++
		wait := m.timing.LoginBackoff
		if m.refusals == 1 && m.timing.RefusalRetry > 0 {
			wait = m.timing.RefusalRetry
		}
		m.pausedUntil = time.Now().Add(wait)
		// The reply's first bytes, to tell a wrong password from a busy panel later. A refusal
		// carries no banner, so nothing private.
		m.log.Warn("UDL login refused", "in_a_row", m.refusals, "retry_in", wait.String(),
			"reply", fmt.Sprintf("% x", reply[:min(4, len(reply))]), "reply_len", len(reply))
		return ErrLoginRefused
	}
	m.refusals = 0
	m.session, m.banner = l, banner
	m.log.Info("UDL logged in", "banner", banner)
	return nil
}

func (m *Memory) forget(l *link.Link) {
	m.mu.Lock()
	if m.session == l {
		m.session = nil
	}
	m.mu.Unlock()
}

// Logins counts UDL logins attempted (for tests).
func (m *Memory) Logins() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.logins
}

// Ensure logs in to UDL now, if it isn't already, and counts as a use (so the login is held).
// Call it before pressing keys: while someone is part-way through typing at a keypad (about a
// minute after a digit), the panel ignores new UDL logins, though one that's already up carries
// on working.
func (m *Memory) Ensure(ctx context.Context) error {
	_, err := m.acquire(ctx)
	return err
}

// Used counts as a use of the login that's up, if one is, so it's held (Timing.Hold). It never
// logs in.
func (m *Memory) Used() { m.use(m.src.Link()) }

// Heartbeat keeps a recently used login alive and lets an idle one lapse. It doesn't hang up:
// H might also end the Connect session, which hasn't been tested.
func (m *Memory) Heartbeat(ctx context.Context) {
	t := time.NewTicker(m.timing.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.Lock()
		l, idle := m.session, time.Since(m.lastUsed)
		if l != nil && (l != m.src.Link() || idle > m.timing.Hold) {
			if idle > m.timing.Hold {
				m.log.Info("UDL idle: letting the login lapse")
			}
			m.session, l = nil, nil
		}
		m.mu.Unlock()
		if l == nil {
			continue
		}
		reply, err := l.UDL(ctx, link.Low, []byte{udl.Heartbeat}, 0)
		if err != nil || string(reply) != string(udl.HeartbeatReply) {
			m.log.Debug("UDL heartbeat failed", "err", err)
			m.forget(l)
		}
	}
}

// Key presses a key (UDL K <keypad> <key>, as Wintex's on-line keypad does, always with keypad
// 1 on the Elite 24). The panel answers with an ACK. Which key it was is never logged: a run of
// digits is a user code.
func (m *Memory) Key(ctx context.Context, keypad, code byte) error {
	l, err := m.acquire(ctx)
	if err != nil {
		return err
	}
	reply, err := l.UDL(ctx, link.High, []byte{udl.Key, keypad, code}, 0)
	if err != nil {
		m.forget(l)
		return err
	}
	if len(reply) != 1 || reply[0] != connect.ACK {
		return fmt.Errorf("the panel didn't accept the keypress (reply %d bytes)", len(reply))
	}
	return nil
}

// Test sends the panel's test command (udl.TestRequest: stop, bell, strobe or speaker). The panel
// answers with an ACK.
func (m *Memory) Test(ctx context.Context, sub, arg byte) error {
	req, err := udl.TestRequest(sub, arg)
	if err != nil {
		return err
	}
	l, err := m.acquire(ctx)
	if err != nil {
		return err
	}
	reply, err := l.UDL(ctx, link.High, req, 0)
	if err != nil {
		m.forget(l)
		return err
	}
	if len(reply) != 1 || reply[0] != udl.ACK {
		return fmt.Errorf("%w: test %d %d: % x", ErrNotAcked, sub, arg, reply[:min(4, len(reply))])
	}
	return nil
}

// ReadRaw reads [addr, addr+length) of a region straight from the panel, in MaxRead requests.
// Config reads fill the cache.
func (m *Memory) ReadRaw(ctx context.Context, p link.Priority, r udl.Region, addr, length int) ([]byte, error) {
	start := time.Now()
	out := make([]byte, 0, length)
	for _, c := range udl.Chunks(addr, length, udl.MaxRead) {
		req := udl.ReadRequest(r, c.Addr, c.Len)
		var data []byte
		for attempt := 0; ; attempt++ {
			l, err := m.acquire(ctx)
			if err != nil {
				return nil, err
			}
			reply, err := l.UDL(ctx, p, req, 0)
			if err != nil {
				return nil, err
			}
			if data, err = udl.ReadData(req, reply); err == nil {
				break
			}
			if attempt > 0 {
				return nil, err
			}
			m.forget(l) // maybe the login lapsed: log in again and retry once
		}
		out = append(out, data...)
	}
	if r == udl.Config {
		m.store(addr, out, start)
	}
	return out, nil
}

// ReadIfUp reads up to MaxRead bytes straight from the panel if a UDL login is already up, and
// otherwise says so at once (false): for callers with another way to read, which shouldn't cause a
// login or wait for one. It doesn't keep the login up either (Timing.Hold). A read with no reply
// doesn't end the login: the panel ignores a new one for a minute after a keypress, so someone
// typing would be cut off for one lost reply. Heartbeat ends it if it's really gone.
func (m *Memory) ReadIfUp(ctx context.Context, p link.Priority, r udl.Region, addr, length int) ([]byte, bool) {
	m.mu.Lock()
	l := m.session
	m.mu.Unlock()
	if l == nil || l != m.src.Link() {
		return nil, false
	}
	req := udl.ReadRequest(r, addr, length)
	reply, err := l.UDL(ctx, p, req, 0)
	if err != nil {
		return nil, false
	}
	data, err := udl.ReadData(req, reply)
	if err != nil { // a refusal: not logged in any more
		m.forget(l)
		return nil, false
	}
	return data, true
}

// Span is [Lo, Hi) of config memory.
type Span struct{ Lo, Hi int }

// AnyAge, as a read's maxAge, takes any cached block, however old, even one from before the last
// Invalidate: only blocks never read go to the panel. For showing settings at once while they're
// read again behind them (ReadInfo says how old they are); never for deciding a write or a code.
const AnyAge = time.Duration(math.MaxInt64)

// Gap: wanted bytes closer together than this are read in one request, the bytes between them
// included. Each UDL request costs about 70 ms on top of its bytes (the live panel, 2026-12-20:
// 1 byte took ~90 ms, 240 bytes ~210 ms, of which ~145 ms is the bytes at 19200 baud 8N2, about
// 1.75 bytes a millisecond), so reading through fewer than ~120 bytes is quicker than skipping them.
const Gap = 128

// ReadInfo is how fresh a read's bytes are.
type ReadInfo struct {
	// Oldest is when the read that fetched the oldest block used started (zero for no bytes).
	Oldest time.Time
	// Invalidated: some bytes are from before the last Invalidate (only with AnyAge).
	Invalidated bool
}

// Read reads config memory, using cached blocks younger than maxAge (0: always fresh).
func (m *Memory) Read(ctx context.Context, p link.Priority, addr, length int, maxAge time.Duration) ([]byte, error) {
	out, _, err := m.ReadSpans(ctx, p, []Span{{addr, addr + length}}, maxAge)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// ReadSpans reads several ranges of config memory: blocks cached less than maxAge ago (0: none;
// AnyAge: any) from the cache, the rest from the panel, merged into as few requests as Gap
// allows. It returns each span's bytes, and how fresh they are.
func (m *Memory) ReadSpans(ctx context.Context, p link.Priority, spans []Span, maxAge time.Duration) ([][]byte, ReadInfo, error) {
	outs := make([][]byte, len(spans))
	for i, s := range spans {
		if s.Lo < 0 || s.Hi < s.Lo || s.Hi > udl.MaxConfigSize {
			return nil, ReadInfo{}, fmt.Errorf("read %#x-%#x is outside config memory", s.Lo, s.Hi)
		}
		outs[i] = make([]byte, s.Hi-s.Lo)
	}
	// What's returned comes from the blocks as read here (cached or fresh), never from the cache
	// afterwards: another read or an Invalidate may change it meanwhile.
	put := func(from int, data []byte) { // data read at from
		for i, s := range spans {
			if lo, hi := max(from, s.Lo), min(from+len(data), s.Hi); lo < hi {
				copy(outs[i][lo-s.Lo:], data[lo-from:hi-from])
			}
		}
	}
	var info ReadInfo
	var missing []int
	m.cacheMu.Lock()
	for _, b := range blocksOf(spans) {
		at, ok := m.usable(b, maxAge)
		if !ok {
			missing = append(missing, b)
			continue
		}
		put(b*block, m.cache[b*block:(b+1)*block])
		if info.Oldest.IsZero() || at.Before(info.Oldest) {
			info.Oldest = at
		}
		info.Invalidated = info.Invalidated || at.Before(m.invalidated)
	}
	m.cacheMu.Unlock()
	for _, run := range runs(missing) {
		start := time.Now()
		data, err := m.ReadRaw(ctx, p, udl.Config, run.Lo, run.Hi-run.Lo)
		if err != nil {
			return nil, ReadInfo{}, err
		}
		put(run.Lo, data)
		if info.Oldest.IsZero() || start.Before(info.Oldest) {
			info.Oldest = start
		}
	}
	return outs, info, nil
}

// blocksOf is every block the spans touch, in order, once each.
func blocksOf(spans []Span) []int {
	var bs []int
	for _, s := range spans {
		for b := s.Lo / block; b*block < s.Hi; b++ {
			bs = append(bs, b)
		}
	}
	slices.Sort(bs)
	return slices.Compact(bs)
}

// runs merges sorted blocks into the ranges to read: blocks less than Gap apart share a request.
func runs(blocks []int) []Span {
	var out []Span
	for _, b := range blocks {
		lo := b * block
		if n := len(out); n > 0 && lo-out[n-1].Hi < Gap {
			out[n-1].Hi = lo + block
			continue
		}
		out = append(out, Span{lo, lo + block})
	}
	return out
}

// usable reports whether block b may be served for a read with this maxAge, and when it was
// fetched. The caller holds cacheMu.
func (m *Memory) usable(b int, maxAge time.Duration) (time.Time, bool) {
	if maxAge <= 0 || b >= len(m.fetched) || m.fetched[b].IsZero() {
		return time.Time{}, false
	}
	at := m.fetched[b]
	if maxAge == AnyAge {
		return at, true
	}
	return at, !at.Before(m.invalidated) && time.Since(at) < maxAge
}

// store caches data from a read of addr that started at start. Only whole blocks count as
// fetched. A long read (a backup's) can be overtaken: a write or a change at the keypad
// invalidates the cache, or a quicker read fetches a block again. So nothing is stored from a read
// that started before the last Invalidate, and no block is overwritten by a read that started
// before the one that filled it: older bytes would be served as fresh.
func (m *Memory) store(addr int, data []byte, start time.Time) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if addr < 0 || addr+len(data) > udl.MaxConfigSize || start.Before(m.invalidated) {
		return
	}
	m.put(addr, data, start, nil)
}

// put copies data, read at addr, into the cache as fetched at at, growing it as needed; blocks
// filled later than at, and those overlapping skip, are left alone. The caller holds cacheMu.
func (m *Memory) put(addr int, data []byte, at time.Time, skip [][2]int) {
	end := addr + len(data)
	if end > len(m.cache) {
		// Grow to whole blocks, so a model's cache is its config size (32 KB for most panels).
		n := (end + block - 1) / block
		m.cache = append(m.cache, make([]byte, n*block-len(m.cache))...)
		m.fetched = append(m.fetched, make([]time.Time, n-len(m.fetched))...)
	}
blocks:
	for b := addr / block; b*block < end; b++ {
		if m.fetched[b].After(at) {
			continue // filled by a later read
		}
		lo, hi := max(b*block, addr), min((b+1)*block, end)
		for _, s := range skip {
			if s[0] < (b+1)*block && b*block < s[1] {
				continue blocks
			}
		}
		copy(m.cache[lo:hi], data[lo-addr:hi-addr])
		if lo == b*block && hi == (b+1)*block {
			m.fetched[b] = at
		}
	}
}

// Invalidate marks the whole cache stale, after a write or a change at the keypad: a read with a
// maxAge goes back to the panel, while one with AnyAge still gets the old bytes (and is told so).
func (m *Memory) Invalidate() {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	m.invalidated = time.Now()
}

// drop forgets [addr, addr+n): even AnyAge reads go to the panel for it.
func (m *Memory) drop(addr, n int) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	for b := addr / block; b*block < addr+n && b < len(m.fetched); b++ {
		m.fetched[b] = time.Time{}
	}
}

// LogsInWith reports whether password is the one this service logs in to the panel with.
func (m *Memory) LogsInWith(password string) bool {
	return subtle.ConstantTimeCompare([]byte(m.password), []byte(password)) == 1
}

// Seed fills blocks never read with data from config memory as it was at at (the latest
// snapshot's, at startup), leaving out blocks that overlap skip (the logs and other ranges a
// snapshot holds as zeros). Seeded bytes count as stale: only AnyAge reads use
// them, until they're read again.
func (m *Memory) Seed(data []byte, at time.Time, skip [][2]int) {
	if len(data) > udl.MaxConfigSize {
		data = data[:udl.MaxConfigSize]
	}
	data = data[:len(data)/block*block]
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if !at.Before(m.invalidated) {
		m.invalidated = at.Add(time.Nanosecond)
	}
	m.put(0, data, at, skip)
}

// ErrLiveWrite is a live write WriteLive doesn't allow; nothing is sent.
var ErrLiveWrite = errors.New("live write refused")

// WriteLive writes live memory (RAM) on a panel of this model and firmware. UDL's live write puts
// any bytes anywhere in the panel's RAM (firmware 0xEBB1C), and the addresses move between firmware
// versions, so only two bytes are ever written, and only where they were confirmed on a panel with
// this exact firmware (memmap.LiveControl.Writable): the control timers' state, as Wintex's remote
// control writes it, and the speaker's live volume, put back to the advisory volume after a test.
func (m *Memory) WriteLive(ctx context.Context, model, firmware string, addr int, data []byte) error {
	if c, _ := memmap.LiveControlFor(model, firmware); !c.Writable(addr, len(data)) {
		return fmt.Errorf("%w: %d bytes at %#06x on %q %s", ErrLiveWrite, len(data), addr, model, firmware)
	}
	l, err := m.acquire(ctx)
	if err != nil {
		return err
	}
	reply, err := l.UDL(ctx, link.High, udl.WriteRequest(udl.Live, addr, data), 0)
	if err != nil {
		return err
	}
	if len(reply) != 1 || reply[0] != udl.ACK {
		return fmt.Errorf("%w at %#06x: % x", ErrNotAcked, addr, reply[:min(4, len(reply))])
	}
	return nil
}

// Write writes config memory. Callers check what's there first (see package api). Afterwards
// the written bytes are forgotten and the rest of the cache is stale: the panel may change more
// than the bytes written.
func (m *Memory) Write(ctx context.Context, addr int, data []byte) error {
	defer func() {
		m.Invalidate()
		m.drop(addr, len(data))
	}()
	for _, c := range udl.Chunks(addr, len(data), udl.MaxWrite) {
		l, err := m.acquire(ctx)
		if err != nil {
			return err
		}
		off := c.Addr - addr
		reply, err := l.UDL(ctx, link.High, udl.WriteRequest(udl.Config, c.Addr, data[off:off+c.Len]), 0)
		if err != nil {
			return err
		}
		if len(reply) != 1 || reply[0] != udl.ACK {
			return fmt.Errorf("%w at %#06x: % x", ErrNotAcked, c.Addr, reply[:min(4, len(reply))])
		}
	}
	return nil
}
