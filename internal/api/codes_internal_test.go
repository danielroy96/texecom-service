package api

import (
	"strings"
	"testing"
)

func TestCodeDigits(t *testing.T) {
	for raw, want := range map[string]string{
		"\x12\x34\xDD": "1234",   // four digits, padded
		"\x12\x34\x56": "123456", // six
		"\x10\x00\xDD": "1000",   // 0 as 0
		"\x1A\xA0\xDD": "1000",   // 0 as Wintex's 0x0A key
		"\xFF\xEE\xDD": "",       // unprogrammed
		"\x70\x50\x9D": "70509",  // five, left-aligned
		"\xF7\x05\x09": "70509",  // five, right-aligned behind filler
		"\xDD\x12\x34": "1234",   // four, right-aligned
		"\x12\xD3\x4D": "",       // filler between digits isn't a code
	} {
		if got := codeDigits([]byte(raw)); got != want {
			t.Errorf("% x: %q, want %q", raw, got, want)
		}
	}
}

func TestCodeLayout(t *testing.T) {
	for raw, want := range map[string]string{"\x70\x50\x9D": "dddddD", "\xF7\x05\x09": "Fddddd", "\xFF\xEE\xDD": "FFEEDD"} {
		if got := codeLayout([]byte(raw)); got != want {
			t.Errorf("% x: %q, want %q", raw, got, want)
		}
	}
}

func TestMatchLayout(t *testing.T) {
	for raw, want := range map[string]string{
		"\xF7\x05\x09": "right-aligned, pad F, zero 0",
		"\x07\x05\x09": "right-aligned, pad 0, zero 0",
		"\x7A\x5A\x9D": "left-aligned, pad D, zero A",
		"\x07\x05\xD9": "left-aligned, pad D, zero 0, nibbles swapped",
	} {
		if got, ok := matchLayout([]byte(raw), "70509"); !ok || !strings.Contains(got, want) {
			t.Errorf("% x: %q %v, want %q", raw, got, ok, want)
		}
	}
	if _, ok := matchLayout([]byte("\x12\x34\x5D"), "70509"); ok {
		t.Error("another code matched")
	}
}
