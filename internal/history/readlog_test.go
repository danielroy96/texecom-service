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

// LogEvents answers as the model's firmware does: each stored record, with its second area byte
// after it where the log keeps that apart (memmap.Log.EntrySize).
func (c *connectLog) LogEvents(_ context.Context, _ link.Priority, slot, n int) ([]byte, error) {
	c.calls++
	var out []byte
	for k := slot; k < slot+n; k++ {
		out = append(out, c.mem[c.lg.Base+c.lg.RecordSize*k:c.lg.Base+c.lg.RecordSize*(k+1)]...)
		if c.lg.HighAreas != 0 {
			out = append(out, c.mem[c.lg.HighAreas+k])
		}
	}
	return out, nil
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

// Over Connect, the Elite 168 returns 9 bytes an entry (its firmware appends the second area byte)
// and the Elite 640 its 16-byte records: each decodes as it does over UDL.
func TestReadLogOverConnectWideEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		lg   memmap.Log
		rec  []byte
		high byte
	}{
		{"168", memmap.Log{Key: "system", Pointer: 0x10, Base: 0x20, Entries: 12, RecordSize: 8, HighAreas: 0x200, Connect: true},
			[]byte{5, 3, 9, 0x01, 0x01, 0x10, 0x8C, 0x67}, 0x80},
		{"640", memmap.Log{Key: "system", Pointer: 0x10, Base: 0x20, Entries: 12, RecordSize: 16, Connect: true},
			[]byte{5, 3, 0x2C, 0x01, 0x01, 0x10, 0x8C, 0x67, 0x01, 0, 0, 0, 0, 0, 0x80, 0}, 0},
	} {
		mem := make(memBytes, 0x300)
		mem[0x10] = 3
		for k := range tc.lg.Entries {
			copy(mem[tc.lg.Base+tc.lg.RecordSize*k:], tc.rec)
			mem[tc.lg.Base+tc.lg.RecordSize*k] = byte(k + 1)
			mem[0x200+k] = tc.high
		}
		want, err := ReadPanelLog(context.Background(), mem, tc.lg, link.Low, 0)
		if err != nil || len(want) != tc.lg.Entries {
			t.Fatalf("%s over UDL: %v %v", tc.name, want, err)
		}
		src := &connectLog{mem: mem, lg: tc.lg}
		got, err := ReadLog(context.Background(), src, nil, tc.lg, link.Low, 0)
		if err != nil || src.calls != 2 {
			t.Fatalf("%s over Connect: %d requests, %v", tc.name, src.calls, err)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s entry %d: %v over Connect, %v over UDL", tc.name, i, got[i], want[i])
			}
		}
		if tc.name == "168" && got[0].Areas != 0x8001 || tc.name == "640" && (got[0].Parameter != 300 || got[0].Areas != 1|1<<55) {
			t.Errorf("%s: %+v", tc.name, got[0])
		}
	}
}

// countingMem counts reads, and the bytes they cover.
type countingMem struct {
	memBytes
	reads, bytes int
}

func (m *countingMem) Read(ctx context.Context, p link.Priority, addr, length int, age time.Duration) ([]byte, error) {
	m.reads++
	m.bytes += length
	return m.memBytes.Read(ctx, p, addr, length, age)
}

// After a whole read, a sync reads the pointer and only the slots written since (and the newest
// it held), round the end of the log if it wrapped, over the same way as the whole read; the log
// comes out the same as reading it whole again. A log rewritten under the pointer is caught.
func TestUpdateLogReadsOnlyNewSlots(t *testing.T) {
	ctx := context.Background()
	lg := memmap.Log{Key: "system", Pointer: 0x10, Base: 0x20, Entries: 25, RecordSize: 8, Connect: true}
	mem := make(memBytes, 0x20+8*25)
	write := func(slot, code int) {
		copy(mem[0x20+8*slot:], []byte{byte(code), 3, 9, 1, 0x01, 0x10, 0x8C, 0x67})
	}
	for slot := range 22 {
		write(slot, slot+1)
	}
	mem[0x10] = 22
	for _, udl := range []bool{false, true} {
		src, cm := &connectLog{mem: mem, lg: lg}, &countingMem{memBytes: mem}
		img, err := readLogImage(ctx, src, cm, lg, link.Low, 0, udl)
		if err != nil || img.udl != udl {
			t.Fatalf("whole read (udl %v): %v", udl, err)
		}
		src.calls, cm.reads, cm.bytes = 0, 0, 0
		same, err := updateLog(ctx, src, cm, lg, link.Low, img)
		if err != nil || (!udl && src.calls != 1) || (udl && cm.bytes != 2+8) {
			t.Errorf("nothing new (udl %v): %d Connect requests, %d UDL bytes, %v", udl, src.calls, cm.bytes, err)
		}
		// Five more: slots 22-24, then round to 0 and 1.
		saved := append(memBytes(nil), mem...)
		for i, slot := range []int{22, 23, 24, 0, 1} {
			write(slot, 100+i)
		}
		mem[0x10] = 2
		src.calls, cm.reads, cm.bytes = 0, 0, 0
		got, err := updateLog(ctx, src, cm, lg, link.Low, same)
		if err != nil {
			t.Fatal(err)
		}
		if udl && (cm.reads != 3 || cm.bytes != 2+6*8) || !udl && src.calls != 2 {
			t.Errorf("udl %v: %d UDL reads of %d bytes, %d Connect requests", udl, cm.reads, cm.bytes, src.calls)
		}
		want, _ := ReadPanelLog(ctx, mem, lg, link.Low, 0)
		if recs := got.records(lg); len(recs) != len(want) || recs[len(recs)-1].Code != 104 {
			t.Fatalf("udl %v: %d records, want %d", udl, len(recs), len(want))
		} else {
			for i := range want {
				if recs[i] != want[i] {
					t.Fatalf("udl %v, entry %d: %v, want %v", udl, i, recs[i], want[i])
				}
			}
		}
		// Gone round once more, back to the same pointer: the slot before it has changed.
		write(1, 200)
		if _, err := updateLog(ctx, src, cm, lg, link.Low, got); !errors.Is(err, errLogRewritten) {
			t.Errorf("udl %v: a rewritten log gave %v", udl, err)
		}
		copy(mem, saved)
	}
}
