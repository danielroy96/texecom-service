package connect

// System flags: the panel-wide conditions. Get System Flags (command 10) returns 64 of them, a
// bit each: the 8 bytes of RAM 0x16AE-0x16B5, flag n in byte n/8, bit n%8.
//
// They're numbered as the panel's system output types (INS176 5.6): an output of system type n
// follows flag n. Read from the V6.06.03 firmware in Ghidra (2026-12-13): every change of a flag
// goes through 0xFB5F0 with the flag's number, which is the output type's number. For example,
// the mains check (0xF333E) logs "AC Fail" (47) and sets flag 1, Mains Power Off; the battery
// check (0xF4C49) logs "Low Battery" (48) and sets flag 10, Battery Fault; flag 13, System Open,
// is set while no area is armed (area flag 21 clear, 0xF4A03); the custom output stages (RAM
// 0x3953-0x3955) set 22-37 in order. The lab's panel, quiet and unset (2026-12-05), read
// 00 20 08 00 00 00 80 00: 13 System Open, 19 UDL Call Active and 55 Com 1 Power On.
//
// The same 0xFB5F0 also sends each change as an unsolicited message of type 6 (MsgSystem: the
// flag's number, then 1 on or 0 off) on every port whose event messages include bit 6. The
// service doesn't ask for them yet: command 37 stores the choice in config memory.
var SystemFlags = [64]string{
	"ATS Path Fault", "Mains Power Off", "Aux Fuse Blown", "Bell Tamper", "Auxiliary Tamper", "Panel Lid Tamper",
	"Engineer Working", "Confirm Devices", "Service Required", "Bell Fuse Blown", "Battery Fault", "Battery Test On",
	"Courtesy Light", "System Open", "Fully Arm", "Digi Failed", "Digi Successful", "Digi Active", "UDL Lockout",
	"UDL Call Active", "UDL Enabled", "Confirmed Alarm", "Custom1 Stage A", "Custom1 Stage B", "Custom1 Stage AB",
	"Custom2 Stage A", "Custom2 Stage B", "Custom2 Stage AB", "Radio-Pad Failed", "Radio Successful", "No Radio Signal",
	"Radio-Pad Lost", "Custom3 Stage A", "Custom3 Stage B", "Custom3 Stage AB", "Custom4 Stage A", "Custom4 Stage B",
	"Custom4 Stage AB", "Com 1 Fault", "Com 2 Fault", "Com 3 Fault", "Com 1 No Signal", "Com 2 No Signal",
	"Com 3 No Signal", "Coms Fault", "Radio Jamming", "Radio RX Tamper", "Detector Test", "ATS Remote Test",
	"No ATS Available", "CIE Fault", "PSU Fuse Blown", "PSU Battery Flt", "WD Test Active", "PSU Mains Fault",
	"Com 1 Power On", "Com 2 Power On", "Com 3 Power On", "IP Path Fault", "Low Fob Battery", "PS Failure",
	"Charger Fault", "ComGSM Tamper", "Aux Fault",
}

// MsgSystem is the unsolicited message the panel sends when a system flag changes (see
// SystemFlags). EventsSystem asks for it.
const (
	MsgSystem    = 6
	EventsSystem = 1 << MsgSystem
)

// Some system flags by number.
const (
	SysMainsOff        = 1
	SysConfirmDevices  = 7
	SysServiceRequired = 8
	SysBatteryFault    = 10
	SysSystemOpen      = 13
	SysFullyArm        = 14
)

// What a system flag means for whoever looks after the alarm.
const (
	SystemFault     = "fault"     // something is wrong: a fault or tamper
	SystemAttention = "attention" // not a fault, but needs someone (an engineer, a service)
	SystemStatus    = "status"    // how things are: nothing to do
)

var systemFlagKinds = func() [64]string {
	var k [64]string
	for n := range k {
		k[n] = SystemStatus
	}
	for _, n := range []int{0, 1, 2, 3, 4, 5, 9, 10, 15, 18, 28, 30, 31, 38, 39, 40, 41, 42, 43, 44, 45, 46,
		49, 50, 51, 52, 54, 58, 59, 60, 61, 62, 63} {
		k[n] = SystemFault
	}
	for _, n := range []int{6, 7, 8, 21} { // engineer working, confirm devices, service required, confirmed alarm
		k[n] = SystemAttention
	}
	return k
}()

// SystemFlagKind is SystemFault, SystemAttention or SystemStatus.
func SystemFlagKind(n int) string {
	if n < 0 || n >= len(systemFlagKinds) {
		return SystemStatus
	}
	return systemFlagKinds[n]
}

// SystemFlagsSet lists the flags set in Get System Flags' reply, in order.
func SystemFlagsSet(data []byte) []int {
	var on []int
	for n := 0; n < len(SystemFlags) && n/8 < len(data); n++ {
		if data[n/8]&(1<<(n%8)) != 0 {
			on = append(on, n)
		}
	}
	return on
}

// SystemFlagsBody is Get System Flags' reply with the given flags set (for the simulated panel).
func SystemFlagsBody(on ...int) []byte {
	b := make([]byte, len(SystemFlags)/8)
	for _, n := range on {
		if n >= 0 && n < len(SystemFlags) {
			b[n/8] |= 1 << (n % 8)
		}
	}
	return b
}
