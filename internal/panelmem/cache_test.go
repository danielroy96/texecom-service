package panelmem

import (
	"bytes"
	"testing"
	"time"
)

// A long read that's overtaken doesn't put its older bytes in the cache as fresh: not after an
// Invalidate (a write or a change at the keypad), and not over a block a later read filled.
func TestOvertakenReadsDontFillTheCache(t *testing.T) {
	m := &Memory{}
	old := bytes.Repeat([]byte{1}, 2*block)
	newer := bytes.Repeat([]byte{2}, block)

	start := time.Now()
	time.Sleep(time.Millisecond)
	m.store(block, newer, time.Now()) // a quick read of block 1, after the long one started
	m.store(0, old, start)            // the long read of blocks 0 and 1 finishes
	if got := m.cached(1, time.Hour); !bytes.Equal(got, newer) {
		t.Errorf("block 1 holds % x..., want the later read's", got[:2])
	}
	if got := m.cached(0, time.Hour); !bytes.Equal(got, old[:block]) {
		t.Errorf("block 0 isn't cached from the long read")
	}

	start = time.Now()
	time.Sleep(time.Millisecond)
	m.Invalidate()
	m.store(0, old, start)
	if m.cached(0, time.Hour) != nil || m.cached(1, time.Hour) != nil {
		t.Error("a read that started before Invalidate filled the cache")
	}
}
