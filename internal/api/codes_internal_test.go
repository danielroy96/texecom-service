package api

import "testing"

func TestCodeDigits(t *testing.T) {
	for raw, want := range map[string]string{
		"\x12\x34\xDD": "1234",   // four digits, padded
		"\x12\x34\x56": "123456", // six
		"\x10\x00\xDD": "1000",   // 0 as 0
		"\x1A\xA0\xDD": "1000",   // 0 as Wintex's 0x0A key
		"\xFF\xEE\xDD": "",       // unprogrammed
	} {
		if got := codeDigits([]byte(raw)); got != want {
			t.Errorf("% x: %q, want %q", raw, got, want)
		}
	}
}
