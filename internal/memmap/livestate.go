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
