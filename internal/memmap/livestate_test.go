package memmap

import "testing"

// The addresses are for one exact firmware: the next patch keeps its clock elsewhere.
func TestLiveStateIsForTheExactFirmware(t *testing.T) {
	if st, ok := LiveStateFor("Elite 64", "V6.06.02LS1"); !ok || st.Clock != 0x380A || st.Screen+ScreenLights != Elite64.KeypadLEDs {
		t.Errorf("Elite 64 V6.06.02: %+v %v", st, ok)
	}
	for _, p := range [][2]string{{"Elite 64", "V6.06.03LS1"}, {"Elite 64", "V6.05.02"}, {"Elite 48", "V6.06.02LS1"}, {"Elite 64", ""}} {
		if st, ok := LiveStateFor(p[0], p[1]); ok || st != (LiveState{}) {
			t.Errorf("%v: %+v, want none", p, st)
		}
	}
}
