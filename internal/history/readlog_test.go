package history

import (
	"context"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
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
