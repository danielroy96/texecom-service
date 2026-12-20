package display

import (
	"context"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// LEDs are the keypad's lights, from the byte the panel sends its keypads (memmap's KeypadLEDs).
// The keypad routine in the firmware (0xE6F76, V6.06.03, read in Ghidra 2026-12-13) builds it
// for each keypad from the keypad's areas:
//
//   - bit 0: mains off (RAM 0x38D7, set once the mains has read low for about a second). The
//     keypad's own copy carries its output instead.
//   - bit 1: armed (area flag 21, Armed). With a keypad option (RAM 0x17FE bit 7) it copies bit 0.
//   - bit 2: ready (area flag 16), or flashing while an area can only be force armed (flag 25).
//   - bit 4: needs attention: on for reset required (area flag 36), flashing for a failed soak
//     test (area flag 43), service required or confirm devices (system flags 8 and 7).
//   - bit 5: zones omitted (area flag 34, or RAM 0x1610).
//
// Flashing is a bit that follows the panel's seconds (RAM 0x380A bit 0), so reads a second apart
// see it go on and off. While the panel hides its indications (RAM 0x3831 zero), only bit 0 is
// kept (and bit 1 with a keypad option).
type LEDs struct {
	Raw       int  `json:"raw"`
	MainsOff  bool `json:"mains_off"`
	Armed     bool `json:"armed"`
	Ready     bool `json:"ready"`
	Attention bool `json:"attention"`
	Omitted   bool `json:"omitted"`
}

func DecodeLEDs(b byte) *LEDs {
	return &LEDs{Raw: int(b), MainsOff: b&1 != 0, Armed: b&2 != 0, Ready: b&4 != 0, Attention: b&0x10 != 0,
		Omitted: b&0x20 != 0}
}

// LEDReader reads the keypad's lights from live memory (UDL R), which takes a UDL login. It
// reads in the background, so a slow or refused login never holds up the screen: Latest gives
// the last reading while it's fresh, and starts the next.
type LEDReader struct {
	Mem   *panelmem.Memory
	Addr  func() int    // the byte in live memory, or 0 when the memory map has none
	Every time.Duration // read at most this often
	Fresh time.Duration // a reading older than this isn't shown

	mu      sync.Mutex
	last    *LEDs
	at      time.Time
	started time.Time
	busy    bool
	done    chan struct{} // closed when the read under way ends
}

func NewLEDReader(mem *panelmem.Memory, addr func() int) *LEDReader {
	return &LEDReader{Mem: mem, Addr: addr, Every: 900 * time.Millisecond, Fresh: 5 * time.Second}
}

// Latest is the last reading, or nil when there's none fresh. It starts a new read when the last
// is due and none is running.
func (r *LEDReader) Latest() *LEDs {
	if r == nil || r.Mem == nil || r.Addr == nil || r.Addr() == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.busy && time.Since(r.started) >= r.Every {
		r.busy, r.started, r.done = true, time.Now(), make(chan struct{})
		go r.read(r.Addr(), r.done)
	}
	if r.last == nil || time.Since(r.at) > r.Fresh {
		return nil
	}
	l := *r.last
	return &l
}

// Await is Latest, waiting up to d for a read under way when there's no fresh reading: for a
// watcher's first screen, which would otherwise come without its lights.
func (r *LEDReader) Await(ctx context.Context, d time.Duration) *LEDs {
	if l := r.Latest(); l != nil || r == nil {
		return l
	}
	r.mu.Lock()
	done := r.done
	busy := r.busy
	r.mu.Unlock()
	if !busy || done == nil {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	return r.Latest()
}

func (r *LEDReader) read(addr int, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	data, err := r.Mem.ReadRaw(ctx, link.Low, udl.Live, addr, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(done)
	r.busy = false
	if err == nil && len(data) == 1 {
		r.last, r.at = DecodeLEDs(data[0]), time.Now()
	}
}
