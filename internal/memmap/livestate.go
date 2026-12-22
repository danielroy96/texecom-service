package memmap

// LiveState is where live memory (UDL R) holds what some of Connect's read commands answer from.
// The panel runs a Connect command only 200-300 ms after its last byte (firmware 0xFA6E6, a timer
// the serial interrupt restarts), but a UDL request as soon as it's complete, so with a UDL login
// up these are several times quicker to read here (docs/connect-protocol.md).
//
// A wrong address here would show a wrong state, so they're only given for the exact firmware they
// were compared with Connect's replies on, not its series: V6.06.03 keeps some of its RAM 2 bytes
// lower (the clock at 0x3808).
type LiveState struct {
	// AreaFlags is Get Area Flags' 72 flags, a 16-bit word each: its low byte is Connect's.
	AreaFlags int
	// SystemFlags is Get System Flags' reply.
	SystemFlags int
	// Clock is the hour, minute, second, day, month and year (from 2000), a byte each.
	Clock int
	// Screen is the virtual keypad's screen (Get LCD Display), 32 bytes, with its lights
	// (LEDs in display) at ScreenLights from it.
	Screen int
}

// ScreenLights is where the keypad's lights are, from LiveState.Screen; the read is one byte more.
const ScreenLights = 0x21

// LiveStateFor returns the live addresses checked on this model and exact firmware; ok is false
// when there are none, and Connect is the only way.
func LiveStateFor(model, firmware string) (st LiveState, ok bool) {
	v, parsed := ParseVersion(firmware)
	if model != "Elite 64" || !parsed || v.Compare(Version{Major: 6, Minor: 6, Patch: 2}) != 0 {
		return LiveState{}, false
	}
	// Compared with Connect's replies on the test panel, 2026-12-22. PC control outputs (command 18)
	// aren't here: they were all off, so equal bytes proved nothing about the address.
	return LiveState{AreaFlags: 0x1570, SystemFlags: 0x16AE, Clock: 0x380A, Screen: 0x0C0A}, true
}

// LiveControl is where live memory keeps what the service reads and writes of the panel's own
// controls: the control timers and the output and speaker tests. Like LiveState, it goes by the
// exact firmware: V6.06.02 has these 2 bytes higher than V6.06.03.
type LiveControl struct {
	// Timers is the byte holding control timers 1-4's state (bit n-1 = timer n), as the timer
	// engine sets it and the keypad's timer menu and Wintex toggle it.
	Timers int
	// TestsRunning has a bit set while an output test runs: bit 0 digi outputs, bit 1 panel outputs.
	TestsRunning int
	// Volume is the speaker's live volume (0-7), the advisory volume's copy: the speaker test
	// sets it, and nothing puts it back until an area is unset or reset.
	Volume int
	// Confirmed is set when the addresses were checked on a panel with this firmware. Live memory
	// is written only then; otherwise they come from the firmware alone, and are only read.
	Confirmed bool
}

// Writable reports whether the service may write n bytes of live memory at addr: the timers' byte
// or the speaker's volume, a byte each, at confirmed addresses.
func (c LiveControl) Writable(addr, n int) bool {
	return c.Confirmed && n == 1 && addr != 0 && (addr == c.Timers || addr == c.Volume)
}

type modelVersion struct {
	model               string
	major, minor, patch int
}

// liveControls are the addresses known, by model and exact firmware (docs/memory-map.md, "Live
// memory by firmware"). V6.06.03's are from each model's firmware: the Elite 64's from the timer
// engine 0xF07CC, UDL's live write 0xEBB28 and T command 0xEBE28, and the output refresh 0xBD93D;
// the others' by matching the code around each of those at five or more places.
var liveControls = map[modelVersion]LiveControl{
	// Checked on the test panel, 2026-12-22: it says itself where the timers are (config 0x1FE6), and
	// each byte changed when a schedule switched a timer, an output test ran and the advisory volume
	// was set at the keypad.
	{"Elite 64", 6, 6, 2}: {Timers: 0x394F, TestsRunning: 0x38F9, Volume: 0x3909, Confirmed: true},

	{"Elite 64", 6, 6, 3}:  {Timers: 0x394D, TestsRunning: 0x38F7, Volume: 0x3907},
	{"Elite 12", 6, 6, 3}:  {Timers: 0x308F, TestsRunning: 0x3039, Volume: 0x3049},
	{"Elite 24", 6, 6, 3}:  {Timers: 0x3338, TestsRunning: 0x32DF, Volume: 0x32EF},
	{"Elite 48", 6, 6, 3}:  {Timers: 0x3645, TestsRunning: 0x35EF, Volume: 0x35FF},
	{"Elite 88", 6, 6, 3}:  {Timers: 0x3DA8, TestsRunning: 0x3D47, Volume: 0x3D57},
	{"Elite 168", 6, 6, 3}: {Timers: 0x47E2, TestsRunning: 0x4784, Volume: 0x4794},
}

// LiveControlFor returns the addresses for this model and exact firmware; ok is false when none
// are known, and then the timers aren't shown and no test is offered.
func LiveControlFor(model, firmware string) (c LiveControl, ok bool) {
	v, parsed := ParseVersion(firmware)
	if !parsed {
		return LiveControl{}, false
	}
	c, ok = liveControls[modelVersion{model, v.Major, v.Minor, v.Patch}]
	return c, ok
}
