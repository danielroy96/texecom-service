// Package panelmem reads and writes the panel's memory over UDL, on the service's panel link.
//
// It logs in to UDL when first needed and keeps the login alive with heartbeats while it's in
// use: a login can add a "Download Start" entry to the panel's log (not always), so it doesn't
// log in per request. Config memory reads are cached in 256-byte blocks.
package panelmem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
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

const block = 256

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

	mu          sync.Mutex // the login; held while logging in
	session     *link.Link
	banner      string
	lastUsed    time.Time
	pausedUntil time.Time
	refusals    int // refused logins in a row
	busyUntil   time.Time
	logins      int

	cacheMu sync.Mutex
	cache   []byte      // config memory, grown on demand up to udl.MaxConfigSize
	fetched []time.Time // per block of cache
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != l {
		if err := m.login(ctx, l); err != nil {
			return nil, err
		}
	}
	m.lastUsed = time.Now()
	return l, nil
}

func (m *Memory) login(ctx context.Context, l *link.Link) error {
	if time.Now().Before(m.pausedUntil) {
		return ErrLoginPaused
	}
	if time.Now().Before(m.busyUntil) {
		return ErrBusy
	}
	m.session = nil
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
			m.busyUntil = time.Now().Add(m.timing.BusyWait)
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
	m.logins++
	banner := udl.LoginBanner(reply)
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

// ReadRaw reads [addr, addr+length) of a region straight from the panel.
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

func (m *Memory) ReadRaw(ctx context.Context, p link.Priority, r udl.Region, addr, length int) ([]byte, error) {
	out := make([]byte, 0, length)
	for _, c := range udl.Chunks(addr, length, udl.MaxChunk) {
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
		m.store(addr, out)
	}
	return out, nil
}

// Read reads config memory, using cached blocks younger than maxAge (0: always fresh).
func (m *Memory) Read(ctx context.Context, p link.Priority, addr, length int, maxAge time.Duration) ([]byte, error) {
	if addr < 0 || length < 0 || addr+length > udl.MaxConfigSize {
		return nil, fmt.Errorf("read %#x+%d is outside config memory", addr, length)
	}
	if length == 0 {
		return []byte{}, nil
	}
	first, last := addr/block, (addr+length-1)/block
	for b := first; b <= last; {
		if m.fresh(b, maxAge) {
			b++
			continue
		}
		end := b
		for end+1 <= last && !m.fresh(end+1, maxAge) {
			end++
		}
		if _, err := m.ReadRaw(ctx, p, udl.Config, b*block, (end-b+1)*block); err != nil {
			return nil, err
		}
		b = end + 1
	}
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	return append([]byte(nil), m.cache[addr:addr+length]...), nil
}

func (m *Memory) fresh(b int, maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	return b < len(m.fetched) && !m.fetched[b].IsZero() && time.Since(m.fetched[b]) < maxAge
}

// store caches data read at addr. Only whole blocks count as fetched.
func (m *Memory) store(addr int, data []byte) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if addr < 0 || addr+len(data) > udl.MaxConfigSize {
		return
	}
	if end := addr + len(data); end > len(m.cache) {
		// Grow to whole blocks, so a model's cache is its config size (32 KB for most panels).
		n := (end + block - 1) / block
		m.cache = append(m.cache, make([]byte, n*block-len(m.cache))...)
		m.fetched = append(m.fetched, make([]time.Time, n-len(m.fetched))...)
	}
	copy(m.cache[addr:], data)
	now := time.Now()
	for b := (addr + block - 1) / block; (b+1)*block <= addr+len(data); b++ {
		m.fetched[b] = now
	}
}

// Invalidate drops the cache: after a write, or a change at the keypad.
func (m *Memory) Invalidate() {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	clear(m.fetched)
}

// LiveWritable are the only live (RAM) addresses the service writes, with their length: control
// timers' state at 0x394D (memmap.Map.TimerControl), as Wintex's remote control writes it, and
// the speaker's live volume at 0x3907 (memmap.PanelTestsLive.Volume), put back to the advisory
// volume after a speaker test. UDL's live write puts any bytes anywhere in the panel's RAM
// (firmware 0xEBB1C), so nothing else is ever written there.
var LiveWritable = map[int]int{0x394D: 1, 0x3907: 1}

// ErrLiveWrite is a live write LiveWritable doesn't allow; nothing is sent.
var ErrLiveWrite = errors.New("live write refused")

// WriteLive writes live memory, only where LiveWritable allows.
func (m *Memory) WriteLive(ctx context.Context, addr int, data []byte) error {
	if n, ok := LiveWritable[addr]; !ok || len(data) != n {
		return fmt.Errorf("%w: %d bytes at %#06x", ErrLiveWrite, len(data), addr)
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

// Write writes config memory. Callers check what's there first (see package api).
func (m *Memory) Write(ctx context.Context, addr int, data []byte) error {
	defer m.Invalidate()
	for _, c := range udl.Chunks(addr, len(data), udl.MaxChunk) {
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
