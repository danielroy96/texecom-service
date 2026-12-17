package history

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
)

type memBytes []byte

func (m memBytes) Read(_ context.Context, _ link.Priority, addr, length int, _ time.Duration) ([]byte, error) {
	return m[addr : addr+length], nil
}

// A one-byte pointer (the alarm log's) is the next slot to write: the slot it names is the
// oldest entry, the one before it the newest.
func TestReadPanelLogOneBytePointer(t *testing.T) {
	lg := memmap.Log{Key: "alarm", Pointer: 0x10, PointerSize: 1, Base: 0x20, Entries: 4, RecordSize: 8}
	mem := make(memBytes, 0x40)
	mem[0x10], mem[0x11] = 2, 0xFF // the byte after the pointer isn't part of it
	for slot, code := range []byte{3, 4, 1, 2} {
		copy(mem[0x20+8*slot:], []byte{code, 3, 9, 1, 0x01, 0x10, 0x8C, 0x67})
	}
	recs, err := ReadPanelLog(context.Background(), mem, lg, link.Low, 0)
	if err != nil {
		t.Fatal(err)
	}
	var slots, codes []int
	for _, r := range recs {
		slots, codes = append(slots, r.Slot), append(codes, r.Code)
	}
	if len(codes) != 4 || codes[0] != 1 || codes[1] != 2 || codes[2] != 3 || codes[3] != 4 {
		t.Errorf("slots %v codes %v", slots, codes)
	}
}

// connectLog serves a log the way Get Log Pointer and Get Log Events do, from memory.
type connectLog struct {
	mem       memBytes
	lg        memmap.Log
	calls     int
	fail      bool
	noSession bool
}

func (c *connectLog) LogPointer(context.Context, link.Priority) (int, error) {
	if c.noSession {
		return 0, panel.ErrNoSession
	}
	if c.fail {
		return 0, errors.New("no reply from the panel")
	}
	return int(c.mem[c.lg.Pointer]) | int(c.mem[c.lg.Pointer+1])<<8, nil
}

func (c *connectLog) LogEvents(_ context.Context, _ link.Priority, slot, n int) ([]byte, error) {
	c.calls++
	return c.mem[c.lg.Base+8*slot : c.lg.Base+8*(slot+n)], nil
}

// The system log is read over Connect, ten entries a request, in the same order as over UDL; if
// Connect fails, it's read over UDL instead.
func TestReadLogOverConnect(t *testing.T) {
	lg := memmap.Log{Key: "system", Pointer: 0x10, Base: 0x20, Entries: 25, RecordSize: 8, Connect: true}
	mem := make(memBytes, 0x20+8*25)
	mem[0x10] = 7
	for slot := range 25 {
		copy(mem[0x20+8*slot:], []byte{byte(slot + 1), 3, 9, 1, 0x01, 0x10, 0x8C, 0x67})
	}
	want, err := ReadPanelLog(context.Background(), mem, lg, link.Low, 0)
	if err != nil || len(want) != 25 || want[0].Slot != 7 {
		t.Fatalf("over UDL: %v %v", want, err)
	}
	src := &connectLog{mem: mem, lg: lg}
	got, err := ReadLog(context.Background(), src, nil, lg, link.Low, 0)
	if err != nil {
		t.Fatal(err)
	}
	if src.calls != 3 {
		t.Errorf("%d Get Log Events requests for 25 entries, want 3", src.calls)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d: %v over Connect, %v over UDL", i, got[i], want[i])
		}
	}
	src.fail = true
	if got, err := ReadLog(context.Background(), src, mem, lg, link.Low, 0); err != nil || len(got) != 25 {
		t.Errorf("fallback to UDL: %d entries, %v", len(got), err)
	}
	// With no panel session, the error comes back as it is: UDL needs the session too.
	src.noSession = true
	if _, err := ReadLog(context.Background(), src, mem, lg, link.Low, 0); !errors.Is(err, panel.ErrNoSession) {
		t.Errorf("no session: %v", err)
	}
	lg.Connect = false // other logs: UDL only
	src = &connectLog{mem: mem, lg: lg}
	if _, err := ReadLog(context.Background(), src, mem, lg, link.Low, 0); err != nil || src.calls != 0 {
		t.Errorf("a UDL-only log: %d Connect requests, %v", src.calls, err)
	}
}

// The Elite 168 keeps each entry's second area byte in a table of its own (memmap.Log.HighAreas):
// it's read with the log and decoded as a LOG message's ninth byte. The Elite 640's records are
// 16 bytes. A slot whose 8-byte record is blank is empty, whatever the area byte holds.
func TestReadPanelLogWideAreas(t *testing.T) {
	mem := make(memBytes, 0x100)
	mem[0x10] = 2
	for slot := range 4 {
		copy(mem[0x20+8*slot:], []byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})
	}
	copy(mem[0x20:], []byte{5, 3, 9, 0x01, 0x01, 0x10, 0x8C, 0x67})
	copy(mem[0x28:], []byte{6, 3, 9, 0x02, 0x01, 0x10, 0x8C, 0x67})
	copy(mem[0x40:], []byte{0x80, 0x00, 0x00, 0x00}) // areas 16 / none / blank slots' bytes
	lg := memmap.Log{Key: "system", Pointer: 0x10, Base: 0x20, Entries: 4, RecordSize: 8, HighAreas: 0x40}
	recs, err := ReadPanelLog(context.Background(), mem, lg, link.Low, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Areas != 0x8001 || recs[1].Areas != 0x02 {
		t.Errorf("168: %+v", recs)
	}

	mem = make(memBytes, 0x100)
	mem[0x10] = 1
	copy(mem[0x20:], []byte{7, 3, 0x2C, 0x01, 0x01, 0x10, 0x8C, 0x67, 0, 0, 0, 0, 0, 0, 0, 0x80})
	for i := 0x30; i < 0x60; i++ {
		mem[i] = 0xFF
	}
	lg = memmap.Log{Key: "mandatory", Pointer: 0x10, Base: 0x20, Entries: 4, RecordSize: 16}
	recs, err = ReadPanelLog(context.Background(), mem, lg, link.Low, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Code != 7 || recs[0].Parameter != 300 || uint64(recs[0].Areas) != 1<<63 {
		t.Errorf("640: %+v", recs)
	}
}
