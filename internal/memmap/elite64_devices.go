package memmap

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// Expanders, wireless devices and outputs on the Elite 64, decoded from this panel's memory
// against the manual (INS176 sections 5.5, 5.6 and 5.11) and checked at the keypad on
// 2026-12-06 where marked, with the evidence in docs/memory-map.md.

func expanders() Resource {
	return Resource{Key: "expanders", Label: "Expanders", Count: 3, First: 1, Fields: []Field{
		{Key: "name", Label: "Expander location text", Kind: Text, Base: 0x0E50, Stride: 16, Size: 16, Status: Verified,
			Section: "Expander", Help: "Where the expander is in the building."},
		{Key: "areas", Label: "Expander areas", Kind: Bitmask, Base: 0x0F50, Stride: 2, Size: 2, Options: areas(4), Status: Verified,
			Section: "Expander", Help: "The areas the expander's speaker sounds for, and raises a tamper for when its cover is removed."},
		{Key: "aux_input", Label: "Expander auxiliary input", Kind: Enum, Base: 0x0F70, Stride: 1, Size: 1, Status: Verified, // read ("Not Used"), not changed
			Risk:    "With nothing wired to the input, choosing a tamper or line fault type can raise one at once.",
			Section: "Expander",
			Options: []Option{{0, "Not used"}, {1, "Auxiliary tamper"}, {2, "Bell tamper"}, {3, "Remote reset"},
				{4, "Line fault +ve"}, {5, "Line fault -ve"}, {6, "Silence sounders"}, {7, "Global omit key"},
				{8, "Local omit key"}, {9, "PSU monitor"}, {10, "Defer auto arming"}},
			Help: "Select the function wired to the auxiliary input. Leave an unused input set to Not used.",
			OptionHelp: map[int]string{
				0:  "The panel ignores this input.",
				1:  "Monitors the cover tamper of an auxiliary device such as a power supply.",
				2:  "Monitors the tamper return from the external bell.",
				3:  "Resets after an intruder alarm. The area also needs Anti-code reset.",
				4:  "Removing 0 V signals a telephone line fault.",
				5:  "Applying 0 V signals a telephone line fault.",
				6:  "Silences internal sounders after an intruder alarm.",
				7:  "A keyswitch omits omittable zones in the expander’s areas.",
				8:  "A keyswitch omits only omittable zones wired to this expander.",
				9:  "Monitors an external power supply for faults.",
				10: "Defers automatic arming of an area.",
			}},
		{Key: "volume", Label: "Expander speaker volume", Kind: Int, Base: 0x0F90, Stride: 1, Size: 1, Min: 1, Max: 8, Offset: 1,
			Status: Verified, Section: "Sound", Help: "Entry, exit and warning tones: 1 quietest, 8 loudest. Alarms are always full volume."},
		{Key: "sounder", Label: "Expander sounder options", Kind: Bitmask, Base: 0x0F80, Stride: 1, Size: 1, Options: tones(), Status: Verified,
			Section: "Sound", Help: "The tones the expander's speaker plays."},
	}}
}

// wireless: the Ricochet devices, one slot per wireless-capable zone: device n is zone n+8 (the
// Elite 64's zones 9-64). The firmware indexes every Ricochet table by zone - 9 (its tables have
// room for 64, the Elite 88's range), so a slot is tied to its zone, not to the order devices
// were learned (docs/memory-map.md, decoded from the V6.06 firmware on 2026-12-09).
func wireless() Resource {
	return Resource{Key: "wireless", Label: "Wireless devices", Count: 56, First: 1, Fields: []Field{
		{Key: "device_id", Label: "Device ID", Kind: Text, Base: 0x51EA, Stride: 3, Size: 3, Status: Inferred,
			DecodeFn: func(b []byte) any {
				if bytes.Equal(b, []byte{0xFF, 0xFF, 0xFF}) || bytes.Equal(b, []byte{0, 0, 0}) {
					return ""
				}
				return strings.ToUpper(fmt.Sprintf("%x", b))
			},
			Help: "The Ricochet device's ID. Device n is zone n+8; learning or deleting one is done at the keypad."},
		{Key: "device_type", Label: "Device type", Kind: Enum, Base: 0x06E8, Stride: 1, Size: 1, Mask: 0xF0, Status: Inferred,
			ReadOnly: true, Options: ricochetTypes(),
			DecodeFn: func(b []byte) any { // the panel's delete leaves FF here (firmware 0x0DE95C)
				if b[0] == 0xFF {
					return nil
				}
				return int(b[0] >> 4)
			},
			Help: "What kind of Ricochet device it is, as the device reported it when learned (the keypad's Ricochet diagnostics show the same names)."},
	}}
}

// ricochetTypes are the device types in the high nibble of 0x06E8 (and of the live record's
// first byte), in the order of the keypad's Ricochet diagnostics names ("Mstrs", "PIR",
// "Cntct"...). The test panel's contact reads 0x21 and its PIRs 0x12. 11 and 12 are "?????" there.
func ricochetTypes() []Option {
	return []Option{{0, "Masters"}, {1, "PIR"}, {2, "Contact"}, {3, "Shock"}, {4, "Safety"}, {5, "Sounder"},
		{6, "Panic button"}, {7, "Input"}, {8, "Building"}, {9, "External PIR"}, {10, "Beam"},
		{13, "Input/output"}, {14, "Development"}, {15, "Development"}}
}

// Output banks: 4-byte records of output type, output group and areas (the fourth byte isn't
// known), and each output's attributes in a table of the bank's own (`attrs`; 0 would mean the
// record's fourth byte). `location` is the Connect OUTPUT message location whose bits are
// the bank's outputs, from the first (from texecomConnect.py's location list,
// unchecked here): the panel's own, the digi outputs, then the digi channels, 8 to a location.
// -1: not known (keypad outputs come from network devices, network<<4 | device).
//
// The digi channels (the keypad's System Outputs → Digi Channels, once taken for 16 records from
// 0x1430) were checked at the keypad on 2026-12-05: channels 1-8 are at 0x1430 with attributes
// at 0x1510, and 9-16 at 0x5A00 with attributes at 0x5A20 (docs/memory-map.md). The eight records
// at 0x1450 and the bytes at 0x1518 are something else. On 2026-12-06 digi output 1 and keypad
// output 1 were changed the same way: areas in the record, attributes at 0x1478 and 0x1500. The
// panel outputs (the bell) were only read; their attributes at 0x1470 follow the pattern.
//
// Every output field is verified but read-only: outputs switch real things (panel output 1 is
// the bell), so the app doesn't change them.
//
// The firmware's output editor (System Outputs, 0xD09B4, read in Ghidra 2026-12-11) handles every
// bank alike, from three tables (count, records and attributes by bank, at 0xA028C, 0xA030C and
// 0xA0324): panel 2 at 0x11B0, digi 8 at 0x11D0, digi channels 16 at 0x1430 (9-16 at 0x5A00), "Pin"
// outputs 8 at 0x1450, keypads 4 at 0x13F0, expanders 64 at 0x11F0 (8 a device), custom outputs 1-4
// 8 each at 0x1980, 0x19A0, 0x0B40 and 0x0B60, and X-10 8 at 0x1B20. It reads and writes each
// record's areas as 2 bytes (+2), so the fourth byte is the high areas (13-16). The banks added
// then go after the first five, so the outputs' numbering stays as it was.
var outputBanks = []struct {
	label    string
	base     int
	count    int
	first    int // the number of the bank's first output in its label (0: 1)
	attrs    int // the attributes table, or 0 for the record's fourth byte
	location int
	per      int // outputs per device (expanders): the label then gives the device and output
}{
	{"Panel output", 0x11B0, 2, 0, 0x1470, 0, 0},
	{"Digi output", 0x11D0, 8, 0, 0x1478, 1, 0},
	{"Keypad output", 0x13F0, 4, 0, 0x1500, -1, 0},
	{"Digi channel", 0x1430, 8, 1, 0x1510, 2, 0},
	{"Digi channel", 0x5A00, 8, 9, 0x5A20, 3, 0},
	// From the firmware's tables. The firmware's name for this bank is just "Pin"; this panel has
	// 8 set (Fire, PA and so on, the factory's), so probably a communicator's input pins.
	{"Pin output", 0x1450, 8, 0, 0x1518, -1, 0},
	// 8 a device; the first three blocks, for the Elite 64's three expanders (the table has room for 8).
	{"Expander", 0x11F0, 24, 0, 0x1480, -1, 8},
	// Each custom output is up to 8 output types combined (the keypad's "CUS 1,# O/P").
	{"Custom output 1 type", 0x1980, 8, 0, 0x19C0, -1, 0},
	{"Custom output 2 type", 0x19A0, 8, 0, 0x19C8, -1, 0},
	{"Custom output 3 type", 0x0B40, 8, 0, 0x0B80, -1, 0},
	{"Custom output 4 type", 0x0B60, 8, 0, 0x0B88, -1, 0},
	{"X-10 output", 0x1B20, 8, 0, 0x1B40, -1, 0},
}

// outputBits is where each output's on/off comes in Connect's OUTPUT messages, by item.
func outputBits() []OutputBit {
	var out []OutputBit
	for _, b := range outputBanks {
		for i := range b.count {
			if b.location < 0 {
				out = append(out, OutputBit{-1, -1})
			} else {
				out = append(out, OutputBit{b.location + i/8, i % 8})
			}
		}
	}
	return out
}

func outputs() Resource {
	var names []string
	var addrs, attrs []int
	for _, b := range outputBanks {
		first := max(b.first, 1)
		for i := range b.count {
			if b.per > 0 {
				names = append(names, b.label+" "+strconv.Itoa(i/b.per+1)+" output "+strconv.Itoa(i%b.per+1))
			} else {
				names = append(names, b.label+" "+strconv.Itoa(first+i))
			}
			addrs = append(addrs, b.base+4*i)
			if b.attrs != 0 {
				attrs = append(attrs, b.attrs+i)
			} else {
				attrs = append(attrs, b.base+4*i+3)
			}
		}
	}
	at := func(offset int) []int {
		out := make([]int, len(addrs))
		for i, a := range addrs {
			out[i] = a + offset
		}
		return out
	}
	typePicker := func(key, label string, group int, options []Option, help string) Field {
		return Field{Key: key, Label: label, Kind: Enum, Addrs: at(0), Size: 1, Status: Verified, Options: options,
			When: &Condition{"group", group}, Help: help}
	}
	return Resource{Key: "outputs", Label: "Outputs", Count: len(addrs), First: 1, Names: names, Fields: []Field{
		{Key: "function", Label: "Output type", Kind: Text, Addrs: at(0), Size: 2, Status: Verified, ReadOnly: true, DecodeFn: outputFunction,
			Help: "What turns the output on: the output group and the type within it, as the keypad's System outputs menu lists them."},
		// Writable since 2026-12-13 (Dan: "just make all the outputs editable"). The record (type,
		// group, areas) was checked at the keypad on 2026-12-06; the type byte means something
		// different per group, so each group has its own picker on the same byte.
		{Key: "group", Label: "Output group", Kind: Enum, Addrs: at(1), Size: 1, Status: Verified, Options: outputGroups,
			Help: "System types follow the whole panel; Area types follow the areas below. Change the type to match after changing this."},
		typePicker("system_type", "System type", 1, enumOf(systemOutputTypes), "The panel-wide condition that turns the output on."),
		typePicker("area_type", "Area type", 2, enumOf(areaOutputTypes), "The area condition that turns the output on, in the areas below."),
		// The type is the zone group, timer, PC output or door, counted from 0 (the output editor
		// 0xD0B32 stores digit - 1; the output evaluator 0xE6667 tests bit type of 0x394D and 0x394E;
		// doors are network devices as in the users' door control, 0x18B0).
		typePicker("zone_group", "Zone group", 3, zoneGroupOptions, "The zone group whose zones turn the output on."),
		typePicker("timer", "Control timer", 5, numbered("Control timer", 4), "On while this control timer is on."),
		typePicker("pc_output", "PC control output", 6, numbered("PC control", 8), "On while this PC control output is on (switched from the app, Wintex, SMS or the keypad)."),
		typePicker("door", "Door", 7, doorControlOptions, "Pulses when a user with door control for this keypad or expander's door enters their code there."),
		{Key: "areas", Label: "Areas", Kind: Bitmask, Addrs: at(2), Size: 1, Options: areas(4), Status: Verified,
			When: &Condition{"group", 2}, Help: "The areas an Area-group output follows."},
		{Key: "attributes", Label: "Output attributes", Kind: Bitmask, Addrs: attrs, Size: 1, Status: Verified,
			Options: []Option{{1, "User test"}, {2, "Inverted"}, {3, "Latching"}, {4, "Pulse period 1"},
				{5, "Pulse period 2"}, {6, "Pulse period 3"}, {7, "Only with custom output 1A"}, {8, "Random"}},
			Help: "Inverted: 12 V when active instead of 0 V. Latching: stays on until a code and reset. Pulse period n: on for that System timer. Random: on and off at random, within the random times."},
	}}
}

// enumOf numbers a list of names from 0, as the panel stores them.
func enumOf(names []string) []Option {
	out := make([]Option, len(names))
	for i, n := range names {
		out[i] = Option{i, n}
	}
	return out
}

// numbered are "<label> 1" to "<label> n", stored as 0 to n-1.
func numbered(label string, n int) []Option {
	out := make([]Option, n)
	for i := range out {
		out[i] = Option{i, label + " " + strconv.Itoa(i+1)}
	}
	return out
}

// The type byte indexes the same choices in the picker and in the saved
// output description. Door numbers restart on the next network.
var zoneGroupOptions = numbered("Zone group", 4)
var doorControlOptions = doors()

// doors are the keypads' and expanders' doors, network n device d stored as (n-1)*8 + d-1.
func doors() []Option {
	out := make([]Option, 16)
	for i := range out {
		out[i] = Option{i, fmt.Sprintf("Network %d, device %d", i/8+1, i%8+1)}
	}
	return out
}

var outputGroups = []Option{{0, "Not used"}, {1, "System"}, {2, "Area"}, {3, "Zone"}, {4, "User code entered"},
	{5, "Control timer"}, {6, "PC control"}, {7, "Door control"}}

func outputFunction(b []byte) any {
	t, group := int(b[0]), int(b[1])
	name := func(list []string) string {
		if t < len(list) {
			return list[t]
		}
		return "Type " + strconv.Itoa(t)
	}
	switch group {
	case 0:
		return "Not used"
	case 1:
		return "System: " + name(systemOutputTypes)
	case 2:
		return "Area: " + name(areaOutputTypes)
	}
	switch group { // the type is the bit, n-1 (the output evaluator 0xE6667: RAM 0x394D and 0x394E)
	case 3:
		if t < len(zoneGroupOptions) {
			return zoneGroupOptions[t].Label
		}
		return "Zone: Type " + strconv.Itoa(t)
	case 7:
		if t < len(doorControlOptions) {
			return "Door control: " + doorControlOptions[t].Label
		}
		return "Door control: Type " + strconv.Itoa(t)
	case 5:
		return "Control timer " + strconv.Itoa(t+1)
	case 6:
		return "PC control " + strconv.Itoa(t+1)
	}
	for _, g := range outputGroups {
		if g.Value == group {
			return g.Label + " " + strconv.Itoa(t)
		}
	}
	return fmt.Sprintf("Group %d, type %d", group, t)
}

// The manual's output types (INS176 5.6), numbered as on the keypad. The system types are the
// panel's system flags, in the same order (connect.SystemFlags).
var systemOutputTypes = connect.SystemFlags[:]

var areaOutputTypes = []string{
	"Alarm", "Guard Alarm", "Guard Access Alarm", "Entry Alarm", "Confirmed Intruder", "24Hr Audible", "24Hr Silent",
	"24Hr Gas", "PA Alarm", "PA Silent", "Duress", "Fire Alarm", "Medical", "Auxiliary Alarm", "Tamper Alarm",
	"Alarm Abort", "Ready", "Entry Mode", "2nd Entry Mode", "Exit Mode", "Entry/Exit Mode", "Armed", "Full Armed",
	"Part Armed", "Part Arming", "Force Armable", "Force Armed", "Arm Failed", "Bell SAB", "Bell SCB", "Strobe",
	"Detector Latch", "Detector Reset", "Walk Test Active", "Zones Omitted", "24Hr Zones Omit", "Reset Required",
	"Door Strike", "Chime Mimic", "Chime Enabled", "DK First Knock", "BP First Knock", "On Test", "Test Fail",
	"Internal Alarm", "Auto Arming", "Time Arming", "1st Code Entered", "2nd Code Entered", "Area Secured",
	"Part Armed 1", "Part Armed 2", "Part Armed 3", "Custom Alarm", "Zone Warning", "Arm Fail Warning",
	"Forced Entry", "Zones Locked Out", "All Areas Armed", "Time Arm Disabled", "Armed/Alarm", "Intruder Alarm",
	"Speaker Mimic", "Full Armed/Exit", "Detector Fault", "Detector Masked", "Fault Present", "LED Control",
	"Full Arm Entry", "Fire Sounder", "Confirmed PA", "Confirmed Alarm", "Seismic Alarm",
}
