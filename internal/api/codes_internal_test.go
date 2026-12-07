package api

import "testing"

func TestCodeLayout(t *testing.T) {
	for raw, want := range map[string]string{"\x12\x34\xDD": "ddddDD", "\x12\x34\xD5": "ddddDd", "\x12\x34\x65": "dddddd", "\xFF\xEE\xDD": "FFEEDD"} {
		if got := codeLayout([]byte(raw)); got != want {
			t.Errorf("% x: %q, want %q", raw, got, want)
		}
	}
}
