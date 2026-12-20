package memmap_test

import (
	"bytes"
	"testing"

	"github.com/danielroy96/texecom-service/internal/memmap"
)

// The layout found at the keypad on 2026-12-07: the last four digits first, then any digits before
// them right-aligned behind D.
func TestCodeLayout(t *testing.T) {
	for _, c := range []struct {
		code string
		raw  []byte
	}{
		{"1234", []byte{0x12, 0x34, 0xDD}},
		{"51234", []byte{0x12, 0x34, 0xD5}},
		{"561234", []byte{0x12, 0x34, 0x56}},
		{"100000", []byte{0x00, 0x00, 0x10}},
		{"30860", []byte{0x08, 0x60, 0xD3}},
		{"", []byte{0xFF, 0xEE, 0xDD}},
	} {
		if got := memmap.EncodeCode(c.code); !bytes.Equal(got, c.raw) {
			t.Errorf("encode %q: % x, want % x", c.code, got, c.raw)
		}
		if got := memmap.CodeDigits(c.raw); got != c.code {
			t.Errorf("read % x: %q, want %q", c.raw, got, c.code)
		}
	}
	for _, raw := range [][]byte{
		{0x12, 0x34, 0x5D}, // filler after a leading digit: not a code
		{0x12, 0x3E, 0xDD}, // filler in the last four
		{0x12, 0xD3, 0x4D},
		{0x12},
		{0x00, 0x00, 0x00}, // blank memory: no code, not 000000
	} {
		if got := memmap.CodeDigits(raw); got != "" {
			t.Errorf("read % x: %q, want nothing", raw, got)
		}
	}
}
