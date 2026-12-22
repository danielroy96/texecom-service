// Package display reads what the panel's keypads show: two lines of 16 characters.
//
// Reader reads the virtual keypad (the one keypresses drive). Where the screen's address has been
// checked on the panel's exact firmware (memmap.LiveState) and a UDL login is already up, it reads
// the screen and the lights together from live memory: about 50 ms, against 300 for Connect.
// Otherwise there are two ways in, tried in this order:
//   - Connect's Get LCD Display (command 13): no UDL login, so nothing in the panel's log, and it
//     works while an engineer is in the programming menu.
//   - The keypad screen buffer in live memory (UDL R), at the address the memory map gives
//     (0x0C0A on the Elite 64). A UDL login can add a "Download Start" to the panel's log.
//
// MemoryReader reads a wired keypad's screen, which is only in live memory.
//
// The text is never logged: it can show names and alarm details.
package display

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Size is the screen: two lines of Width characters.
const (
	Width = 16
	Size  = 2 * Width
)

var ErrNoSession = errors.New("no panel session")

// Screen is one reading of the keypad screen.
type Screen struct {
	Lines  [2]string `json:"lines"`
	Raw    string    `json:"raw"`    // the 32 bytes in hex, for characters the text can't show
	Source string    `json:"source"` // "connect" or "udl"
	At     time.Time `json:"at"`
	// LEDs are the keypad's lights, when they've been read lately (see LEDReader).
	LEDs *LEDs `json:"leds,omitempty"`
}

// ScreenReader reads one keypad's screen.
type ScreenReader interface {
	Read(ctx context.Context) (Screen, error)
}

// MemoryReader reads a wired keypad's screen from live memory (UDL R).
type MemoryReader struct {
	Mem  *panelmem.Memory
	Addr int
	LEDs *LEDReader // the keypad's lights, or nil
}

func (r MemoryReader) Read(ctx context.Context) (Screen, error) {
	r.LEDs.Latest() // starts the lights' read now, so it's done by the time the screen is
	data, err := r.Mem.ReadRaw(ctx, link.Low, udl.Live, r.Addr, Size)
	if err != nil {
		return Screen{}, err
	}
	s := decode(data, "udl")
	s.LEDs = r.LEDs.Await(ctx, 300*time.Millisecond)
	return s, nil
}

// Linker is the panel service: the link to the panel while a session is up.
type Linker interface {
	Link() *link.Link
}

// Reader reads the screen, remembering which way works.
type Reader struct {
	src  Linker
	mem  *panelmem.Memory
	addr func() int // the screen buffer in live memory, or 0 when the memory map has none
	log  *slog.Logger
	// LEDs reads the keypad's lights alongside the screen, or nil.
	LEDs *LEDReader
	// Live is the screen's checked address in live memory (memmap.LiveState.Screen), read first
	// while UDL is up; nil or 0: not checked, so Connect first.
	Live func() int

	mu        sync.Mutex
	connectOK *bool // nil until tried
}

func NewReader(src Linker, mem *panelmem.Memory, addr func() int) *Reader {
	return &Reader{src: src, mem: mem, addr: addr, log: slog.With("component", "display")}
}

// Read reads the screen once, with the keypad's lights when they've been read lately. The lights'
// read is started first, so the first screen a watcher gets has them (a 1-byte UDL read, done
// well before Connect's Get LCD Display, about 0.3 s on the test panel).
func (r *Reader) Read(ctx context.Context) (Screen, error) {
	if s, ok := r.readLive(ctx); ok {
		return s, nil
	}
	r.LEDs.Latest()
	s, err := r.read(ctx)
	if err == nil {
		s.LEDs = r.LEDs.Await(ctx, 300*time.Millisecond)
	}
	return s, err
}

// readLive reads the screen and lights in one UDL request, if a login is up. Watching the screen
// keeps the login up, as reading the lights does.
func (r *Reader) readLive(ctx context.Context) (Screen, bool) {
	r.mu.Lock()
	tried := r.connectOK != nil // the first read finds out whether Connect can, for when UDL is down
	r.mu.Unlock()
	if !tried || r.Live == nil || r.mem == nil {
		return Screen{}, false
	}
	addr := r.Live()
	if up, _ := r.mem.Status(); addr == 0 || !up {
		return Screen{}, false
	}
	data, ok := r.mem.ReadIfUp(ctx, link.Low, udl.Live, addr, memmap.ScreenLights+1)
	if !ok || !plausible(data) {
		return Screen{}, false
	}
	r.mem.Used()
	s := decode(data[:Size], "udl")
	s.LEDs = DecodeLEDs(data[memmap.ScreenLights])
	return s, true
}

func (r *Reader) read(ctx context.Context) (Screen, error) {
	l := r.src.Link()
	if l == nil {
		return Screen{}, ErrNoSession
	}
	r.mu.Lock()
	tryConnect := r.connectOK == nil || *r.connectOK
	r.mu.Unlock()
	if tryConnect {
		data, err := l.Request(ctx, link.Low, connect.CmdGetLCDDisplay, nil)
		ok := err == nil && plausible(data)
		r.mu.Lock()
		// Only a reply decides: a timeout (the panel busy just after the session comes up) says
		// nothing about whether Connect can read the screen, so the next read tries it again.
		// Settling on UDL after a timeout left the screen unreadable whenever the panel refused
		// UDL logins (an engineer in the menu), as on 2026-12-06.
		if r.connectOK == nil && err == nil {
			r.connectOK = &ok
			if ok {
				r.log.Info("reading the keypad screen over Connect")
			} else {
				r.log.Info("Connect's Get LCD Display didn't answer usefully: reading live memory instead", "reply_bytes", len(data), "err", err)
			}
		}
		r.mu.Unlock()
		if ok {
			return decode(data[:Size], "connect"), nil
		}
		if err != nil && ctx.Err() != nil {
			return Screen{}, err
		}
	}
	addr := r.addr()
	if addr == 0 || r.mem == nil {
		return Screen{}, errors.New("this panel's memory map has no keypad screen")
	}
	data, err := r.mem.ReadRaw(ctx, link.Low, udl.Live, addr, Size)
	if err != nil {
		return Screen{}, err
	}
	return decode(data, "udl"), nil
}

// plausible: 32 bytes or more, mostly printable (a NAK or an odd reply isn't a screen).
func plausible(b []byte) bool {
	if len(b) < Size {
		return false
	}
	n := 0
	for _, c := range b[:Size] {
		if c >= 0x20 && c < 0x7F {
			n++
		}
	}
	return n >= Size/2
}

// Decode turns up to 32 bytes into a screen (short replies are padded with spaces).
func Decode(b []byte, source string) Screen {
	if len(b) < Size {
		b = append(append([]byte{}, b...), make([]byte, Size-len(b))...)
	}
	return decode(b, source)
}

func decode(b []byte, source string) Screen {
	text := func(line []byte) string {
		var sb strings.Builder
		for _, c := range line {
			switch {
			case c >= 0x20 && c < 0x7F:
				sb.WriteByte(c)
			case c == 0:
				sb.WriteByte(' ')
			default:
				sb.WriteRune('·') // a keypad symbol we don't know yet: Raw has it
			}
		}
		return sb.String()
	}
	return Screen{Lines: [2]string{text(b[:Width]), text(b[Width:Size])}, Raw: hex.EncodeToString(b[:Size]),
		Source: source, At: time.Now().UTC()}
}

// Update is what watchers get: a new screen, or why there isn't one.
type Update struct {
	Screen *Screen `json:"screen,omitempty"`
	Error  string  `json:"error,omitempty"`
	// Code says what the error is, as the gateway's error codes do: "udl_busy" while the panel
	// isn't taking UDL (wired keypads' screens are read over it).
	Code string `json:"code,omitempty"`
}

// Hub reads the screen every Interval, but only while someone is watching, and passes on
// changes. For FastFor after a keypress it reads back to back instead (each read takes about
// 0.3 s on the test panel), so the screen follows the keys.
type Hub struct {
	reader   ScreenReader
	Interval time.Duration
	FastFor  time.Duration
	FastGap  time.Duration // the pause between reads while fast

	mu        sync.Mutex
	watchers  map[chan Update]struct{}
	last      Update
	cancel    context.CancelFunc
	poke      chan struct{}
	fastUntil time.Time
}

func NewHub(reader ScreenReader, interval time.Duration) *Hub {
	return &Hub{reader: reader, Interval: interval, FastFor: 3 * time.Second, FastGap: 50 * time.Millisecond,
		watchers: map[chan Update]struct{}{}, poke: make(chan struct{}, 1)}
}

// Poke reads the screen again now (after a keypress) and keeps reading quickly for a while: the
// panel acknowledges a key before it redraws the screen, so the first read can be too early.
func (h *Hub) Poke() {
	h.mu.Lock()
	h.fastUntil = time.Now().Add(h.FastFor)
	h.mu.Unlock()
	select {
	case h.poke <- struct{}{}:
	default:
	}
}

func (h *Hub) fast() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return time.Now().Before(h.fastUntil)
}

func (h *Hub) Read(ctx context.Context) (Screen, error) { return h.reader.Read(ctx) }

// Watch starts reading if nobody was watching. The channel gets the latest update first.
func (h *Hub) Watch() (<-chan Update, func()) {
	ch := make(chan Update, 4)
	h.mu.Lock()
	h.watchers[ch] = struct{}{}
	if h.last.Screen != nil || h.last.Error != "" {
		ch <- h.last
	}
	if h.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		go h.poll(ctx)
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.watchers, ch)
		if len(h.watchers) == 0 && h.cancel != nil {
			h.cancel()
			h.cancel = nil
			h.last = Update{}
		}
	}
}

// Watchers is how many are watching.
func (h *Hub) Watchers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.watchers)
}

func (h *Hub) poll(ctx context.Context) {
	t := time.NewTicker(h.Interval)
	defer t.Stop()
	failures := 0
	for {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		s, err := h.reader.Read(rctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		var u Update
		switch {
		case err == nil:
			failures = 0
			u.Screen = &s
		default:
			failures++
			if failures < 3 && !errors.Is(err, panelmem.ErrBusy) { // a blip: keep showing the last screen
				break
			}
			u.Error = err.Error()
			if errors.Is(err, panelmem.ErrBusy) {
				u.Code = "udl_busy"
			}
		}
		if u.Screen != nil || u.Error != "" {
			h.publish(u)
		}
		var next <-chan time.Time = t.C
		if h.fast() {
			next = time.After(h.FastGap)
		}
		select {
		case <-ctx.Done():
			return
		case <-next:
		case <-h.poke:
		}
	}
}

func (h *Hub) publish(u Update) {
	h.mu.Lock()
	defer h.mu.Unlock()
	same := (u.Screen != nil && h.last.Screen != nil && u.Screen.Raw == h.last.Screen.Raw &&
		sameLEDs(u.Screen.LEDs, h.last.Screen.LEDs)) ||
		(u.Error != "" && u.Error == h.last.Error)
	if same {
		return
	}
	h.last = u
	for ch := range h.watchers {
		select {
		case ch <- u:
		default: // a slow watcher misses an update, not the panel link
		}
	}
}

func sameLEDs(a, b *LEDs) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Raw == b.Raw)
}
