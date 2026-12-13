package display

import "testing"

func TestDecodeLEDs(t *testing.T) {
	if l := DecodeLEDs(0x36); l.MainsOff || !l.Armed || !l.Ready || !l.Attention || !l.Omitted || l.Raw != 0x36 {
		t.Errorf("0x36: %+v", l)
	}
	if l := DecodeLEDs(0x01); !l.MainsOff || l.Armed || l.Ready {
		t.Errorf("0x01: %+v", l)
	}
	var none *LEDReader
	if none.Latest() != nil {
		t.Error("a nil reader has lights")
	}
}
