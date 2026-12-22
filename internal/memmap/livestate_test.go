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

// The control timers and tests go by the exact firmware too, and only the Elite 64's V6.06.02,
// which was read on the panel, may be written.
func TestLiveControlIsForTheExactFirmware(t *testing.T) {
	want := LiveControl{Timers: 0x394F, TestsRunning: 0x38F9, Volume: 0x3909, Confirmed: true}
	c, ok := LiveControlFor("Elite 64", "V6.06.02LS1")
	if !ok || c != want {
		t.Errorf("Elite 64 V6.06.02: %+v %v", c, ok)
	}
	for _, w := range []struct {
		addr, n int
		ok      bool
	}{{0x394F, 1, true}, {0x3909, 1, true}, {0x394F, 2, false}, {0x394F, 0, false}, {0x38F9, 1, false}, {0x394D, 1, false}, {0x3907, 1, false}, {0, 1, false}} {
		if c.Writable(w.addr, w.n) != w.ok {
			t.Errorf("%d bytes at %#x: writable %v", w.n, w.addr, !w.ok)
		}
	}
	for _, tc := range []struct {
		model            string
		timers, testsRun int
	}{
		{"Elite 64", 0x394D, 0x38F7}, {"Elite 12", 0x308F, 0x3039}, {"Elite 24", 0x3338, 0x32DF},
		{"Elite 48", 0x3645, 0x35EF}, {"Elite 88", 0x3DA8, 0x3D47}, {"Elite 168", 0x47E2, 0x4784},
	} {
		c, ok := LiveControlFor(tc.model, "V6.06.03LS1")
		if !ok || c != (LiveControl{Timers: tc.timers, TestsRunning: tc.testsRun, Volume: tc.testsRun + 0x10}) {
			t.Errorf("%s V6.06.03: %+v %v", tc.model, c, ok)
		}
		if c.Writable(c.Timers, 1) || c.Writable(c.Volume, 1) {
			t.Errorf("%s V6.06.03 isn't confirmed on a panel, but may be written", tc.model)
		}
	}
	for _, p := range [][2]string{{"Elite 48", "V6.06.02LS1"}, {"Elite 64", "V6.05.02"}, {"Elite 64", "V6.06.04"}, {"Elite 640", "V6.06.03"}, {"Elite 64", ""}, {"", "V6.06.02"}} {
		if c, ok := LiveControlFor(p[0], p[1]); ok || c != (LiveControl{}) {
			t.Errorf("%v: %+v, want none", p, c)
		}
	}
}
