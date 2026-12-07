package memmap_test

import (
	"bytes"
	"testing"

	"github.com/danielroy96/texecom-service/internal/memmap"
)

// The layout seen at the keypad on 2026-12-07: digits 1-4 in order, then digit 5 in the third
// byte's low nibble and digit 6 in its high nibble, filler D where a shorter code stops.
func TestCodeLayout(t *testing.T) {
	for _, c := range []struct {
		code string
		raw  []byte
	}{
		{"1234", []byte{0x12, 0x34, 0xDD}},
		{"12345", []byte{0x12, 0x34, 0xD5}},
		{"123456", []byte{0x12, 0x34, 0x65}},
		{"100000", []byte{0x10, 0x00, 0x00}},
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
		{0x12, 0x34, 0x5D}, // a digit after the filler: not a code
		{0x12, 0xD3, 0x4D},
		{0x12},
	} {
		if got := memmap.CodeDigits(raw); got != "" {
			t.Errorf("read % x: %q, want nothing", raw, got)
		}
	}
}
