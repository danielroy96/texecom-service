package panelmem

import (
	"bytes"
	"testing"
	"time"
)

// cachedBlock is block b if a read with maxAge could use it, else nil.
func (m *Memory) cachedBlock(b int, maxAge time.Duration) []byte {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if _, ok := m.usable(b, maxAge); !ok {
		return nil
	}
	return bytes.Clone(m.cache[b*block : (b+1)*block])
}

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
	if got := m.cachedBlock(1, time.Hour); !bytes.Equal(got, newer) {
		t.Errorf("block 1 holds % x..., want the later read's", got[:2])
	}
	if got := m.cachedBlock(0, time.Hour); !bytes.Equal(got, old[:block]) {
		t.Errorf("block 0 isn't cached from the long read")
	}

	start = time.Now()
	time.Sleep(time.Millisecond)
	m.Invalidate()
	m.store(2*block, old, start)
	if m.cachedBlock(2, AnyAge) != nil || m.cachedBlock(3, AnyAge) != nil {
		t.Error("a read that started before Invalidate filled the cache")
	}
}

// Invalidate makes blocks stale, not gone: a read with a maxAge can't use them, an AnyAge read can.
func TestInvalidatedBlocksServeOnlyAnyAge(t *testing.T) {
	m := &Memory{}
	m.store(0, bytes.Repeat([]byte{7}, block), time.Now())
	time.Sleep(time.Millisecond)
	m.Invalidate()
	if m.cachedBlock(0, time.Hour) != nil {
		t.Error("a maxAge read used a block from before Invalidate")
	}
	if m.cachedBlock(0, AnyAge) == nil {
		t.Error("an AnyAge read couldn't use the stale block")
	}
	m.drop(0, 1)
	if m.cachedBlock(0, AnyAge) != nil {
		t.Error("a dropped block is still served")
	}
}

// Wanted blocks closer than Gap share a request; further apart, they don't.
func TestRunsMergeAcrossSmallGaps(t *testing.T) {
	near := Gap/block - 1 // blocks: the gap between 0 and near is (near-1)*block bytes, under Gap
	got := runs([]int{0, near, near + 40})
	want := []Span{{0, (near + 1) * block}, {(near + 40) * block, (near + 41) * block}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("runs: %v, want %v", got, want)
	}
}

// Seeded bytes (the last snapshot, at startup) are stale: only AnyAge reads use them. Blocks over
// the skipped ranges (secrets, masked in a snapshot) aren't seeded, nor blocks already read.
func TestSeededBlocksAreStale(t *testing.T) {
	m := &Memory{}
	m.store(4*block, bytes.Repeat([]byte{9}, block), time.Now()) // read since startup
	snap := bytes.Repeat([]byte{1}, 8*block)
	m.Seed(snap, time.Now().Add(-time.Hour), [][2]int{{2*block + 3, 2*block + 5}})
	if m.cachedBlock(0, time.Hour) != nil {
		t.Error("a seeded block served a maxAge read")
	}
	if !bytes.Equal(m.cachedBlock(0, AnyAge), snap[:block]) {
		t.Error("a seeded block isn't served with AnyAge")
	}
	if m.cachedBlock(2, AnyAge) != nil {
		t.Error("a block over a skipped range was seeded")
	}
	if got := m.cachedBlock(4, time.Hour); got == nil || got[0] != 9 {
		t.Error("seeding overwrote a block read since startup, or made it stale")
	}
}
