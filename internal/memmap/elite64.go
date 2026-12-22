package memmap

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// Elite64 is the Premier Elite 64's layout, checked on firmware V6.06.02 (2026-12-03).
// docs/memory-map.md lists every region, including the ones not here yet.
//
// How each part was checked:
//   - Against Connect: zone types at 0x000 (zones 9-12 are 1, 3, 3, 3), zone text at 0x6090,
//     user names at 0x4000, area exit and entry times at 0x0C48 / 0x0C68, the log pointer.
//   - By changing settings at the keypad and diffing memory (2026-12-03), then changing them back:
//     zone chime (0x050), zone areas (0x0A0), zone wiring (0x0F0), zone attributes 1 and 2
//     (0x140 / 0x141), the 32-character zone text, keypad areas (0x0FA0) and speaker volume
//     (0x1000, shown as stored + 1).
//   - By reading the keypad: attribute and option screens are 8 flags, key n = bit n-1 (Auto
//     Re-arm, key 6, is bit 5 of attributes 2; Tamper Enabled, key 4, is bit 3 of keypad options).
//     On Ricochet (wireless) zones, bit 7 of the wiring byte is set and its low bits hold the
//     Device Mode instead of wiring: 0 Always Awake and 2 Auto were read on zones 9 and 10.
//   - Keypad messages at 0x1100-0x11AF and part-arm names at 0x1800 hold the panel's text, at
//     the Elite 24 V4 addresses (pialarm's Wintex captures).
//   - The event log: the pointer at 0x1FFE matches Connect's, and the 500 records at 0x2000
//     decode in time order around it.
//
// Everything marked Inferred was decoded from a dump of this panel against the installation
// manual (INS176) and the Elite 24 captures, without changing it to prove it: docs/memory-map.md
// gives the evidence for each. Inferred fields are read-only.
var Elite64 = &Map{
	Rules:    PremierElite,
	Panel:    "Elite 64",
	Firmware: "V6.06.02",
	// 32 KB; the panel repeats it above 0x8000.
	ConfigSize: 0x8000,
	Logs: []Log{
		{Key: "system", Label: "System log", Pointer: 0x1FFE, Base: 0x2000, Entries: 500, RecordSize: 8, Connect: true},
		{Key: "mandatory", Label: "Mandatory log", Pointer: 0x1FC8, Base: 0x2FA0, Entries: 500, RecordSize: 8},
		// The alarm log's pointer is one byte, the next slot to write (the firmware's log routine,
		// 0xF02C2, read in Ghidra 2026-12-07; checked on the panel: 0x0F, slot 14 the newest).
		{Key: "alarm", Label: "Alarm log", Pointer: 0x1FDC, PointerSize: 1, Base: 0x3F40, Entries: 20, RecordSize: 8},
	},
	// The virtual keypad's screen in live memory (what Connect's Get LCD Display returns, and what
	// UDL K and Connect keypresses drive): banner, then time and date, updating every second. A
	// second copy sits at 0x0CA7, after the code-entry slots (0x0C9F-0x0CA6). Checked 2026-12-04
	// by driving the engineer menu from the virtual keypad.
	Display: 0x0C0A,
	// The wired keypad's screen: it showed "Alarm Engineer / Working On Site." while the virtual
	// keypad was in the engineer menu (2026-12-04, the test panel's one wired keypad). Where a second
	// wired keypad's screen goes isn't known.
	WiredKeypads: []int{0x0EAF},
	// The keypad's lights: the virtual keypad's frame is 0x0C08-0x0C2C (its screen at 0x0C0A, then
	// the speaker's sound mask at 0x0C2A, the lights at 0x0C2B and the key Connect pressed at
	// 0x0C2C). The keypad routine (firmware 0xE6F76, read in Ghidra 2026-12-13) writes the lights
	// there each time it serves a wired keypad, so with one keypad fitted they're that keypad's.
	// Not yet read on the panel.
	KeypadLEDs: 0x0C2B,
	OutputBits: outputBits(),
	Protected: [][2]int{
		{0x5CF4, 0x5D14}, // the Unique ID (Texecom Connect pairing) and radio keys
		{0x5E49, 0x5E62}, // a second code table (entries from 0x5E49), all unprogrammed (banned codes?)
		{0x72C4, 0x72D4}, // comms module PINs
	},
	Volatile: [][2]int{
		// The receiver's per-device reports, 9 bytes a zone from 0x54D0 (zones 9-64 here): they
		// change by themselves (seen between two snapshots ten minutes apart, 2026-12-05).
		{0x5518, 0x5710},
	},
	// The code-entry slots before each keypad session's screen copy (0x0C9F-0x0CA6 for the virtual
	// keypad, "-" when empty, found on the panel; the other sessions' and the wired keypads' from
	// the firmware, see codeSlots): digits being typed may show there.
	LiveProtected: codeSlots(0x0C74, 0x82, 4, 0x2B),
	// 9 bytes a zone from 0x54D0, so device 1 (zone 9) is at 0x5518 (firmware 0x0DE2BD).
	WirelessDiagnostics: Table{Base: 0x5518, Stride: 9},
	Network:             NetworkLive{Base: 0x0F00, KeypadOutputs: 0x168E, ExpanderOutputs: 0x1696, Confirmed: 0x1FCA},
	Ricochet: RicochetLive{Devices: Table{Base: 0x2224, Stride: 7}, Messages: Table{Base: 0x261C, Stride: 11}, Slots: 128, Receivers: 0x2C70,
		ReceiverRecords: Table{Base: 0x23EC, Stride: ReceiverRecordSize}},
	Resources: []Resource{
		zones(),
		areasResource(),
		areaOptions(),
		suites(),
		users(),
		keypads(),
		expanders(),
		wireless(),
		outputs(),
		systemTimers(),
		systemConfig(),
		systemOptions(),
		controlTimers(),
		holidays(),
		messages(),
		comms(),
		arcs(),
		zoneReports(),
		eventReports(),
	},
}

func zones() Resource {
	return Resource{Key: "zones", Label: "Zones", Count: 64, First: 1, Fields: []Field{
		{Key: "name", Label: "Zone text", Kind: Text, Base: 0x6090, Stride: 32, Size: 32, Status: Verified,
			Section: "Zone",
			Help:    "Shown on the keypad (16 characters a line) and in the log."},
		{Key: "type", Label: "Zone type", Kind: Enum, Base: 0x000, Stride: 1, Size: 1, Status: Verified,
			Section: "Zone", Options: zoneTypes(), OptionHelp: zoneTypeHelp,
			Help: "What the zone does when it opens: start the entry timer, alarm when armed, alarm at any time, and so on."},
		{Key: "areas", Label: "Zone areas", Kind: Bitmask, Base: 0x0A0, Stride: 1, Size: 1, Status: Verified,
			Section: "Zone", Options: areas(4),
			Help: "The areas this zone belongs to. A zone in several areas only counts when all of them are armed."},
		{Key: "chime", Label: "Zone chime", Kind: Enum, Base: 0x050, Stride: 1, Size: 1, Mask: 0x03, Status: Verified,
			Section: "Zone",
			Options: []Option{{0, "Off"}, {1, "Chime 1"}, {2, "Chime 2"}, {3, "Chime 3"}},
			Help:    "The tone the keypads play when the zone opens while chime is on."},
		// Remote test shares the chime byte: Remote Test On at the keypad wrote 0x077 `00` -> `04`
		// for zone 40 (2026-12-06), so chime is bits 0-1 only.
		{Key: "remote_test", Label: "Remote test", Kind: Bool, Base: 0x050, Stride: 1, Size: 1, Mask: 0x04, Status: Verified,
			Section: "Zone",
			Help:    "Tested when a remote detector test is started from Wintex (with a Detector Test output): a detector that doesn't go into alarm is reported faulty."},
		// Zone 40's Group screen (after Wiring) set to 01 wrote 0x207 (2026-12-06).
		{Key: "group", Label: "Zone group", Kind: Int, Base: 0x1E0, Stride: 1, Size: 1, Min: 0, Max: 4, Status: Verified,
			Section: "Zone",
			Help:    "The zone group (1 to 4) whose Zone Group outputs this zone drives. 0: none."},
		{Key: "attributes_1", Label: "Zone attributes 1", Kind: Bitmask, Base: 0x140, Stride: 2, Size: 1, Status: Verified,
			Section: "Attributes", ExcludeWhen: &OneOf{"type", []any{15, 16}},
			Options: []Option{{1, "Omittable"}, {2, "Force omit"}, {3, "Part 1 omit"}, {4, "Part 2 omit"},
				{5, "Part 3 omit"}, {6, "Access"}, {7, "Entry/Exit 2"}, {8, "Guard"}},
			OptionHelp: map[int]string{
				1: "Can be omitted by hand when arming. Without it, the zone can't be omitted.",
				2: "Omitted automatically if it's still open at the end of the exit time, instead of the arm failing.",
				3: "Left out when part arm 1 is chosen.", 4: "Left out when part arm 2 is chosen.", 5: "Left out when part arm 3 is chosen.",
				6: "No fault during the exit time and no alarm during entry, so it can be walked past. At any other time it alarms.",
				7: "Starts the Entry 2 delay when the area is part armed. When fully armed, it becomes a guard zone for the forced entry time after a Guard zone activates.",
				8: "Alarms at once when the area is part armed (for entry/exit zones). When fully armed, it turns Entry/Exit 2 zones into guard zones for the forced entry time.",
			},
			OptionNames: map[int]Link{3: {"messages", 1, "part_arm_1"}, 4: {"messages", 1, "part_arm_2"}, 5: {"messages", 1, "part_arm_3"}},
			Help:        "How the zone behaves when arming and in part arms. Each option is explained beside it."},
		{Key: "attributes_2", Label: "Zone attributes 2", Kind: Bitmask, Base: 0x141, Stride: 2, Size: 1, Status: Verified,
			Section: "Attributes", ExcludeWhen: &OneOf{"type", []any{15, 16}},
			Options: []Option{{1, "Double knock"}, {2, "Beam pair"}, {3, "On test"}, {4, "Activity"},
				{5, "Reset"}, {6, "Auto re-arm"}, {7, "Quick response"}, {8, "Engineer alarm"}},
			OptionHelp: map[int]string{
				1: "Alarms only when it activates twice within the double knock delay (System timers), or stays active for all of it.",
				2: "Alarms only when another Beam pair zone in the same area activates within the beam pair time.",
				3: "Eligible for soak test. The engineer starts Soak Test Areas separately. See System tests for current status.",
				4: "Shows an activity fault when arming if it hasn't activated within the activity delay.",
				5: "Not watched while detectors are being reset at the start of the exit time (their power is cut).",
				6: "Re-arms after the bell duration only until the re-arm limit; after that it's locked out. Without it, the zone always re-arms.",
				7: "Responds in the zone response time (System timers) instead of the fixed 250 ms.",
				8: "Alarms when the engineer has armed the area. Without it, it doesn't.",
			},
			Help: "Detection options: how many activations make an alarm, testing and re-arming."},
		{Key: "wireless", Label: "Wireless", Kind: Bool, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x80, Status: Verified, ReadOnly: true,
			Section: "Device",
			Help:    "A Ricochet wireless device is learned to this zone. Set by learning a device, not here."},
		{Key: "wiring", Label: "Zone wiring", Kind: Enum, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x0F, Status: Verified,
			Section: "Device", Help: "Match the detector circuit and end-of-line (EOL) resistors fitted to this wired zone.", When: &Condition{"wireless", false},
			Options: []Option{{0, "Normally closed"}, {1, "Normally open"}, {2, "Double pole / EOL"},
				{3, "Triple EOL"}, {4, "1K/1K (3K)"}, {5, "4K7/6K8 (12K)"}, {6, "2K2/4K7 (6K8)"},
				{7, "4K7/4K7"}, {8, "WD monitor"}}},
		// Zone Setup's "Mode:" page lists 18 modes; the firmware's names (from 0x88777) are in value
		// order. On zone 12 (2026-12-14) Hybrid wrote 0x00FB 82 -> 81 and Exp O/P 8 91, so the mode
		// takes five bits; Auto set back 82. Bit 7 is the wireless flag.
		{Key: "device_mode", Label: "Ricochet device mode", Kind: Enum, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x1F, Status: Verified,
			Section: "Device", When: &Condition{"wireless", true}, Options: ricochetModes(),
			Help: "How the wireless device reports: Always awake (contacts), Auto (motion sensors) or Hybrid. The Exp O/P modes and Device specific are for Ricochet devices with outputs."},
		// Custom Alarm zones (type 19) have an attributes screen of their own, " I B M C W" (V6.06.03
		// firmware, Zone Setup at 0xCF1C3, read in Ghidra 2026-12-11): flag n is bit n+2 of the chime
		// byte, above chime (bits 0-1) and remote test (bit 2). Checked at the keypad 2026-12-15 on zone
		// 12 made Custom: the screen is "Respon1" (INTERNAL, BELL/STROBE, MONITOR 24Hr, ENABLE COMS,
		// WARNING REQ.); flag 5 wrote 0x005B 80, and was cleared. (Choosing a type at the keypad also
		// resets attributes 1 and 2 to that type's defaults; a write from the app changes only the type.)
		{Key: "custom_attributes", Label: "Custom alarm attributes", Kind: Bitmask, Base: 0x050, Stride: 1, Size: 1, Mask: 0xF8,
			Status: Verified, Section: "Attributes", When: &Condition{"type", 19},
			Risk:    "Monitor 24 hr makes the zone alarm whenever it's triggered, armed or not.",
			Options: []Option{{4, "Internal"}, {5, "Bell/strobe"}, {6, "Monitor 24 hr"}, {7, "Enable comms"}, {8, "Warning required"}},
			Help: "What a Custom alarm zone does. Internal: the internal sounders. Bell/strobe: the external bell and strobe. Monitor 24 hr: even when unarmed. " +
				"Enable comms: reported to the alarm receiving centre. Warning required: a warning when it's still active after the Warning delay."},
		// The seismic screen (" S R T D", firmware 0xCF2BF): flags 1-4 are bits 4-7 of 0x5BAC + zone,
		// for Custom Alarm zones (copying a zone copies the byte only for type 19). The factory
		// defaults clear it. Checked 2026-12-15 on zone 12 ("Respon2": Seismic Zone, Ref., Twin and Deb.
		// Seismic Att): flag 4 wrote 0x5BB7 80, and was cleared.
		{Key: "seismic", Label: "Seismic attributes", Kind: Bitmask, Base: 0x5BAC, Stride: 1, Size: 1, Mask: 0xF0,
			Status: Verified, Section: "Attributes", When: &Condition{"type", 19},
			Options: []Option{{5, "Seismic zone"}, {6, "Reference seismic"}, {7, "Twin seismic"}, {8, "Deb. seismic"}},
			Help:    "For seismic (vault and safe) detectors on a Custom alarm zone, timed by Seismic timers 1 to 3. The keypad's names are short: what Deb. stands for isn't known."},
	}}
}

func areasResource() Resource {
	timer := func(key, label string, base, size int, unit, section, help string) Field {
		return Field{Key: key, Label: label, Kind: Int, Base: base, Stride: size, Size: size, Min: 0, Max: 999,
			Unit: unit, Status: Inferred, Section: section, Help: help}
	}
	exit := timer("exit_time", "Exit delay", 0x0C48, 2, "s", "Delays",
		"How long you have to leave after arming, when the arming mode is Timed exit or Deferred.")
	exit.Status = Verified
	exit.UsedWhen = &OneOf{"arming_mode", []any{2, 4}} // Timed exit, Deferred
	entry := timer("entry_time", "Entry 1 delay", 0x0C68, 2, "s", "Delays",
		"How long you have to disarm after opening an Entry/Exit 1 zone. When it runs out, the second entry delay starts.")
	entry.Status = Verified
	// Checked at the keypad on 2026-12-05 (docs/memory-map.md).
	verified := func(f Field) Field { f.Status = Verified; return f }
	return Resource{Key: "areas", Label: "Areas", Count: 4, First: 1, Fields: []Field{
		{Key: "name", Label: "Area text", Kind: Text, Base: 0x16A0, Stride: 16, Size: 16, Status: Verified,
			Section: "Area", Help: "Lets people pick the area by name instead of letter."},
		{Key: "arming_mode", Label: "Arming mode", Kind: Enum, Base: 0x0D28, Stride: 1, Size: 1, Status: Verified,
			Section: "Area",
			Options: []Option{{0, "Entry/Exit"}, {1, "Exit terminator"}, {2, "Timed exit"}, {3, "Instant"}, {4, "Deferred"}},
			Help: "Entry/Exit: arms once the entry/exit door closes and the exit settle time passes. Exit terminator: also needs the exit button pressed. " +
				"Timed exit: arms when the exit delay runs out. Instant: arms straight away. Deferred: like timed exit, but activity off the exit route restarts the delay."},
		exit,
		entry,
		verified(timer("entry_2_time", "Entry 2 delay", 0x0C88, 2, "s", "Delays",
			"Time to disarm after an Entry/Exit 2 zone opens. This also applies to the Entry/Exit 2 attribute when part armed.")),
		verified(timer("second_entry_time", "Second entry delay", 0x0CA8, 2, "s", "Delays",
			"Starts when an entry delay runs out, with an internal alarm. If nobody disarms before it ends, a full intruder alarm follows.")),
		verified(timer("comms_delay", "Comms delay", 0x0D08, 2, "s", "Delays",
			"The wait between an intruder alarm and reporting it to the alarm receiving centre.")),
		// There's no area Confirm PA timer: the firmware lists it as a system timer (Conf PA Timer,
		// System timers 34), and 0x0D38, once guessed for it, holds the arm suites' areas.
		verified(timer("bell_delay", "Bell delay", 0x0CC8, 2, "min", "Bells",
			"The wait between an intruder alarm and the external bell starting. Used when System config option 05 is Area bell time.")),
		verified(timer("bell_duration", "Bell duration", 0x0CE8, 2, "min", "Bells",
			"How long the external bell sounds after an intruder alarm. Used when System config option 05 is Area bell time.")),
		verified(timer("part_bell_delay", "Part arm bell delay", 0x1830, 2, "s", "Bells",
			"When part armed: the wait between an intruder alarm and the external bell, while the internal sounders warn.")),
		// Area Programming 7, Time Arm Areas (firmware 0xCDE10, read in Ghidra 2026-12-11): " Area @ Armed
		// by / timer % 12345678", a byte per area from 0x0E28 (room for 16 areas), bit n-1 = control
		// timer n; toggling to " and Disarm @ by" edits the byte 0x10 on. 00 for A-D here. Checked at
		// the keypad 2026-12-14 on area D: arm by timer 3 wrote 0x0E2B 04, disarm by timer 4 0x0E3B 08,
		// both set back to 00.
		{Key: "time_arm", Label: "Armed by control timers", Kind: Bitmask, Base: 0x0E28, Stride: 1, Size: 1, Status: Verified,
			Section: "Time arming", Options: controlTimerOptions(),
			Help: "The control timers that arm this area when they turn on."},
		{Key: "time_disarm", Label: "Disarmed by control timers", Kind: Bitmask, Base: 0x0E38, Stride: 1, Size: 1, Status: Verified,
			Section: "Time arming", Options: controlTimerOptions(),
			Help: "The control timers that disarm this area when they turn off."},
		// UDL/Digi Options 7, Area Accounts (firmware 0xC7E90): " Area @ Account:", 6 characters at
		// 0x15A0 + 8 x area (room for 16). 0x0D58, once taken for these, is the ARCs' client IDs.
		// "1" typed for areas A and B wrote 0x15A0 and 0x15A8, then blanked (2026-12-14).
		{Key: "account", Label: "Account number", Kind: Text, Base: 0x15A0, Stride: 8, Size: 6, Status: Verified,
			Section: "Reporting", Ref: "Area accounts",
			Help: "The account number the alarm receiving centre knows this area by, when an ARC uses area accounts."},
	}}
}

// controlTimerOptions are the Elite 64's 4 control timers, as bits (the firmware's screens show 8).
func controlTimerOptions() []Option {
	return []Option{{1, "Control timer 1"}, {2, "Control timer 2"}, {3, "Control timer 3"}, {4, "Control timer 4"}}
}

// suites are the area arm suites (INS176 5.2: 4 on a 48 or 64). Text and arm mode were checked at
// the keypad on suite 4 (2026-12-06, docs/memory-map.md). Which areas each suite arms came from the
// firmware (2026-12-11): Area Arm Suites (0xCDCC0) reads and writes 2 bytes at 0x0D38 + 2 × suite,
// an area mask, all 00 here, as the keypad shows. (0x1850, `0800` for each suite, is something else.)
func suites() Resource {
	return Resource{Key: "suites", Label: "Arm suites", Count: 4, First: 1, Fields: []Field{
		// "a" in suite 4's Suite Arm Text wrote 0x0618.
		{Key: "name", Label: "Suite text", Kind: Text, Base: 0x05E8, Stride: 16, Size: 16, Status: Verified,
			Section: "Suite", Help: "The suite's name on the keypad, when choosing what to arm."},
		// Suite 4: Entry/Exit wrote 0x0DCB `02` -> `00`, Exit Terminator `01`, Timed Exit `02`; the
		// keypad's list goes on to Instant and Deferred, as the areas' arming modes do.
		{Key: "arming_mode", Label: "Suite arm mode", Kind: Enum, Base: 0x0DC8, Stride: 1, Size: 1, Status: Verified,
			Section: "Suite", Options: []Option{{0, "Entry/Exit"}, {1, "Exit terminator"}, {2, "Timed exit"}, {3, "Instant"}, {4, "Deferred"}},
			Help: "How the suite arms: once the entry/exit door closes (Entry/Exit), once the exit button is also pressed (Exit terminator), when the exit delay runs out (Timed exit), straight away (Instant), or like timed exit but restarted by activity off the exit route (Deferred)."},
		// Checked at the keypad 2026-12-14: suite 1 with area A wrote 0x0D38 01 00, and was cleared
		// again. (Only area A was seen to toggle: 2 and 4 showed no change on the editor's screen.)
		{Key: "areas", Label: "Suite areas", Kind: Bitmask, Base: 0x0D38, Stride: 2, Size: 2, Status: Verified,
			Section: "Suite", Options: areas(4),
			Help: "The areas the suite arms together. None: the suite isn't set up."},
	}}
}

// holidays are the 24 holiday dates (INS176 5.3, Global Options 7): days the control timers don't
// run. Checked at the keypad (2026-12-06): each is 2 bytes, little-endian, packed like a DOS date
// ((year - 2000) << 9 | month << 5 | day; 25/12/26 is 0x3599), and they're in two banks like the
// digi channels: 1-8 at 0x17F0 (just before the part arm text), 9-24 at 0x5A2E. 00/00/00 is unset.
func holidays() Resource {
	addrs := make([]int, 24)
	for i := range addrs {
		addrs[i] = 0x17F0 + 2*i
		if i >= 8 {
			addrs[i] = 0x5A2E + 2*(i-8)
		}
	}
	date := func(key, label string, mask uint16, max int, help string) Field {
		return Field{Key: key, Label: label, Kind: Int, Size: 2, Addrs: addrs, Mask: mask, Min: 0, Max: max,
			Status: Verified, Section: "Date", Help: help}
	}
	return Resource{Key: "holidays", Label: "Holiday dates", Count: 24, First: 1, Fields: []Field{
		date("day", "Day", 0x001F, 31, "0 when the date isn't set."),
		date("month", "Month", 0x01E0, 12, "0 when the date isn't set."),
		date("year", "Year", 0xFE00, 99, "Two digits, as on the keypad: 26 is 2026."),
	}}
}

// controlTimers are the 4 control timers (INS176 5.3, Global Options 4), each with two on/off
// pairs (a and b) and the days each time applies. Checked on timer 4 and timer 1 (2026-12-06):
// 16 bytes a timer from 0x1080; times are 24-hour hhmm as a 16-bit number (12:34 is 1234); days
// are a byte, bit 0 Sunday to bit 6 Saturday, bit 7 Holidays. The last 4 bytes weren't seen to
// change (the keypad's chime "*" on an on time wasn't tried).
func controlTimers() Resource {
	days := []Option{{1, "Sun"}, {2, "Mon"}, {3, "Tue"}, {4, "Wed"}, {5, "Thu"}, {6, "Fri"}, {7, "Sat"}, {8, "Holidays"}}
	time := func(key, label string, off int, section string) Field {
		return Field{Key: key, Label: label, Kind: Int, Base: 0x1080 + off, Stride: 16, Size: 2, Min: 0, Max: 2359,
			Unit: "hhmm", Status: Verified, Section: section, Help: "Use the panel’s 24-hour clock. Select the days for this time separately."}
	}
	day := func(key, label string, off int, section string) Field {
		return Field{Key: key, Label: label, Kind: Bitmask, Base: 0x1080 + off, Stride: 16, Size: 1, Options: days,
			Status: Verified, Section: section, Help: "The days this time applies. Holidays: also on the holiday dates (otherwise the timer skips them)."}
	}
	return Resource{Key: "control_timers", Label: "Control timers", Count: 4, First: 1, Fields: []Field{
		time("a_on", "On at", 0, "Period a"), day("a_on_days", "On days", 4, "Period a"),
		time("a_off", "Off at", 2, "Period a"), day("a_off_days", "Off days", 5, "Period a"),
		time("b_on", "On at", 6, "Period b"), day("b_on_days", "On days", 10, "Period b"),
		time("b_off", "Off at", 8, "Period b"), day("b_off_days", "Off days", 11, "Period b"),
	}}
}

func users() Resource {
	options1 := []Option{{1, "Arming"}, {2, "Disarming"}, {3, "Omitting"}, {4, "Engineer reset"},
		{5, "Local arming"}, {6, "Local disarm"}, {7, "Auto 'Yes'"}, {8, "Disarm first"}}
	options2 := []Option{{1, "User menu"}, {2, "Engineer programming"}, {3, "Dual code"}, {4, "Vacation"},
		{5, "Door strike"}, {6, "Call remote PC"}, {7, "Duress code"}, {8, "Open/close reporting"}}
	config := []Option{{1, "Change code"}, {2, "Chime zones"}, {3, "Change timers"}, {4, "System tests"},
		{5, "Setup users"}, {6, "Engineer access"}, {7, "Add engineer code"}, {8, "NVM locking"}}
	// Areas, options and config checked at the keypad on user 5 (2026-12-05, docs/memory-map.md).
	// Writable since 2026-12-06: users are managed from the app. Codes have their own write path
	// (POST /v1/users/{n}/code), and codes and tags are put back by a restore; PATCH never writes
	// them (they're Secrets).
	return Resource{Key: "users", Label: "Users", Count: 50, First: 0, Presets: userPresets(), Fields: []Field{
		{Key: "name", Label: "User name text", Kind: Text, Base: 0x4000, Stride: 8, Size: 8, Status: Verified,
			Section: "User", Help: "Shown when the code is used and in the log. User 0 is the engineer and user 1 the master user."},
		{Key: "code", Label: "User code", Kind: Secret, Base: 0x4190, Stride: 3, Size: 3, Status: Verified,
			Section: "User", Secret: codeText, Help: "4 to 6 digits.",
			Risk: "Changes who can disarm the alarm. Check you know the codes before you put them back."},
		// The firmware (V6.06.03, read in Ghidra 2026-12-07) keeps 0x4226 in the user record with the
		// code: restoring a user writes name, code, areas, config, time lock, 0x18B0, 0x4226 and options,
		// and deleting one clears the code and 0x4226 together. Users 2-4 carry prox tags (Dan, 2026-12-07)
		// and have 0x4226 set. Radio keyfobs live apart, at 0x5320, written by the radio learning code.
		{Key: "tag", Label: "Proximity tag", Kind: Secret, Base: 0x4226, Stride: 4, Size: 4, Status: Verified,
			Section: "User", Secret: idText, Risk: "Changes which proximity tags can disarm the alarm.",
			Help: "The ID of this user's proximity tag. Tags are added at a keypad: Setup Users, then Add TAG to User."},
		{Key: "keyfob", Label: "Keyfob", Kind: Secret, Base: 0x5320, Stride: 4, Size: 4, Status: Inferred,
			Section: "User", Secret: idText,
			Help: "The ID of the Ricochet keyfob learned to this user. Found in the firmware; no keyfob is learned on this panel yet."},
		{Key: "type", Label: "User type", Kind: Text, Status: Inferred, Section: "User", Derive: userType,
			Help: "What the user can do. The panel keeps the options below rather than the type, so this is worked out from them. " +
				"Master: arm, disarm, reset and set up users. Manager: the same, without setting up users. Standard: arm, disarm, omit and change their own code."},
		{Key: "areas", Label: "User areas", Kind: Bitmask, Base: 0x42EE, Stride: 2, Size: 2, Status: Verified,
			Section: "User", Options: areas(4),
			Help: "The areas this user can arm, disarm and reset, and whose zones they can omit."},
		{Key: "options_1", Label: "User options 1", Kind: Bitmask, Base: 0x4352, Stride: 2, Size: 1, Status: Verified,
			Section: "Options", Options: options1,
			Help: "Local arming and local disarm: only the areas of the keypad used. Auto 'Yes': no need to press Yes after the code. Disarm first: if the area is armed, the code offers to disarm it."},
		{Key: "options_2", Label: "User options 2", Kind: Bitmask, Base: 0x4353, Stride: 2, Size: 1, Status: Verified,
			Section: "Options", Options: options2,
			Help: "Dual code: needs a second dual-code user to open the area. Vacation: deleted the first time the master code disarms after it's been used. Duress code: also sets off duress outputs. Open/close reporting: arming and disarming are reported to the alarm receiving centre."},
		{Key: "config", Label: "User config", Kind: Bitmask, Base: 0x43B6, Stride: 1, Size: 1, Status: Verified,
			Section: "Options", Options: config,
			Help: "The User menu options this user can reach. Change timers covers overriding and altering timers, part arms, holiday dates and phone numbers. Engineer access: can let an engineer, or remote UDL, in."},
		// Setup Users -> Locked by timer, on user 5: toggling timer 4 wrote 0x43ED `00` -> `08`
		// (2026-12-06). The screen shows six flags; the manual names the last two T (tag locked out
		// while custom output 2 stage A is on) and C (code, stage B), so those two are by order.
		{Key: "time_lock", Label: "Locked by timer", Kind: Bitmask, Base: 0x43E8, Stride: 1, Size: 1, Status: Verified,
			Section: "Options", Options: []Option{{1, "Control timer 1"}, {2, "Control timer 2"}, {3, "Control timer 3"},
				{4, "Control timer 4"}, {5, "Tag (custom output 2A)"}, {6, "Code (custom output 2B)"}},
			Help: "The user's code and tag don't work while any of these control timers is on. Tag and Code: only the tag, or only the code, while that custom output stage is on."},
		// The user record includes 2 bytes at 0x18B0 + 2 × user (restored and copied with it). The
		// firmware's door code (0xFA7EA, read in Ghidra 2026-12-11) takes the door from the keypad or
		// expander a code was entered at, (network - 1) × 8 + (device - 1), and opens it only if that
		// bit is set here. All 00 on this panel (no door strikes). Checked at the keypad 2026-12-14: the
		// "Door Ctl" page (after the name) only shows once the user has Door strike; on user 5, door 1
		// wrote 0x18BA 01, and was cleared again.
		{Key: "doors", Label: "Door control", Kind: Bitmask, Base: 0x18B0, Stride: 2, Size: 2, Status: Verified,
			Section: "Options", Options: doorOptions(),
			Help: "For users with Door strike: the doors their code opens, named by the keypad or expander the code is entered at."},
		// Seen on 2026-12-05: saving Standard on user 5 at the keypad wrote 0x5AE9 00 -> 03. Read-only: it
		// only records what the keypad was last told; the options above are what count.
		{Key: "type_chosen", Label: "Type last chosen at the keypad", Kind: Enum, Base: 0x5AE4, Stride: 1, Size: 1,
			Status: Verified, ReadOnly: true, Detail: true, Section: "User",
			Options: []Option{{0, "Never chosen"}, {2, "Manager"}, {3, "Standard"}, {255, "Fixed (engineer, master)"}},
			Help:    "The user type last picked on the keypad's Setup Users menu. 0 means it was never picked there."},
	}}
}

// doorOptions are the doors a user may open: one per network device, network 1 devices 1-8 then
// network 2 devices 1-8.
func doorOptions() []Option {
	out := make([]Option, 0, 16)
	for i := range 16 {
		out = append(out, Option{i + 1, "Network " + strconv.Itoa(i/8+1) + " device " + strconv.Itoa(i%8+1)})
	}
	return out
}

// userType names the manual's user types from their options (INS176 "User Functions and
// Options"). Prevent Unset has the same options as Master, so it reads as Master.
func userType(v map[string]any) any {
	bits := func(key string) int {
		n := 0
		list, _ := v[key].([]int)
		for _, b := range list {
			n |= 1 << (b - 1)
		}
		return n
	}
	o1, o2, cfg := bits("options_1"), bits("options_2"), bits("config")
	for _, t := range userTypes {
		if o1 == t.o1 && o2 == t.o2 && cfg == t.cfg {
			return t.name
		}
	}
	return "Custom"
}

// userTypes are the keypad's user types (INS176 5.8, "User Types"), as option bytes from the
// manual's "User Functions and Options" table. help is the manual's description, shortened.
var userTypes = []struct {
	name, help  string
	o1, o2, cfg int
	preset      bool // offered to the app: the engineer and master types are the keypad's own
}{
	{"Engineer", "", 0x8F, 0xB3, 0xFF, false},
	{"Master", "", 0x87, 0xB1, 0x3F, false},
	{"Manager", "Arms, disarms, omits, silences and resets their areas, and has every user menu option but Setup Users.", 0x87, 0xA1, 0x2F, true},
	{"Standard", "Arms and disarms all their areas from any keypad, omits, silences and resets; no Setup Users, System Tests or Change Timers.", 0x87, 0x81, 0x23, true},
	{"Local", "As Standard, but arms only the keypad's areas, and disarms only those or an area in entry or alarm.", 0xB7, 0x81, 0x23, true},
	{"Duress", "As Standard, but every use raises a duress alarm. The app never accepts a duress code.", 0x87, 0xC0, 0x00, true},
	{"Arm only", "Only arms or resets their areas, and views the log.", 0x01, 0x81, 0x20, true},
	{"Door strike", "No user functions: their code opens the doors in Door control.", 0x00, 0x10, 0x00, true},
	{"Vacation", "As Standard, but deleted the first time the master code disarms.", 0x87, 0x89, 0x20, true},
}

// userPresets offers the user types an app may give a user.
func userPresets() []Preset {
	list := func(mask int) []int {
		out := []int{}
		for b := range 8 {
			if mask&(1<<b) != 0 {
				out = append(out, b+1)
			}
		}
		return out
	}
	var out []Preset
	for _, t := range userTypes {
		if t.preset {
			out = append(out, Preset{Name: t.name, Help: t.help,
				Values: map[string]any{"options_1": list(t.o1), "options_2": list(t.o2), "config": list(t.cfg)}})
		}
	}
	return out
}

func keypads() Resource {
	// Every field checked at the keypad: areas, options and volume on 2026-12-03; zone mapping and
	// sounder options on 2026-12-05 (docs/memory-map.md).
	return Resource{Key: "keypads", Label: "Keypads", Count: 4, First: 1, Fields: []Field{
		{Key: "areas", Label: "Keypad areas", Kind: Bitmask, Base: 0x0FA0, Stride: 2, Size: 1, Status: Verified,
			Section: "Keypad", Options: areas(4),
			Help: "The areas this keypad sounds for, arms and disarms (for codes with local arming), and raises a tamper for."},
		{Key: "options", Label: "Keypad options", Kind: Bitmask, Base: 0x0FE0, Stride: 2, Size: 1, Status: Verified,
			Section: "Keypad",
			Options: []Option{{1, "PA enabled (1 and 3)"}, {2, "Fire enabled (4 and 6)"}, {3, "Medical enabled (7 and 9)"}, {4, "Tamper enabled"},
				{5, "PA is audible"}, {6, "PA is delayed"}, {7, "Quick arm"}, {8, "Info LED follows output"}},
			Help: "Choose which key pairs raise alarms and how the keypad behaves.",
			OptionHelp: map[int]string{
				1: "Pressing both keys together raises a panic alarm (PA).",
				2: "Pressing both keys together raises a fire alarm.",
				3: "Pressing both keys together raises a medical alarm.",
				4: "Removing the keypad cover raises a tamper alarm.",
				5: "A panic alarm from this keypad sounds locally.",
				6: "A user code entered during the Keypad PA delay cancels the panic alarm.",
				7: "The Area and Part keys can arm or part arm without a user code.",
				8: "The Info LED lights while the keypad output is on.",
			}},
		{Key: "zone_1", Label: "Keypad zone 1", Kind: Enum, Base: 0x0FC0, Stride: 2, Size: 1, Status: Verified,
			Section: "Zone mapping",
			Help:    "The system zone assigned to the first input. An unmapped input has no effect."},
		{Key: "zone_2", Label: "Keypad zone 2", Kind: Enum, Base: 0x0FC1, Stride: 2, Size: 1, Status: Verified,
			Section: "Zone mapping",
			Help:    "The system zone assigned to the second input. Remapping does not move the zone settings."},
		{Key: "volume", Label: "Keypad speaker volume", Kind: Int, Base: 0x1000, Stride: 1, Size: 1, Min: 1, Max: 8, Offset: 1,
			Status: Verified, Section: "Sound", Help: "Entry, exit and warning tones: 1 quietest, 8 loudest. Alarms are always full volume."},
		{Key: "sounder", Label: "Keypad sounder options", Kind: Bitmask, Base: 0x1010, Stride: 1, Size: 1, Status: Verified,
			Section: "Sound", Options: append(tones(), Option{8, "Use keypad areas"}),
			Help: "Select the tones to play. With Use keypad areas off, the keypad follows the arm suite with the same number for arming and sound."},
	}}
}

func messages() Resource {
	text := func(key, label string, base, size int, status Status, section, help string) Field {
		return Field{Key: key, Label: label, Kind: Text, Base: base, Size: size, Status: status, Section: section, Help: help}
	}
	fields := []Field{
		text("banner", "Banner message", 0x1180, 16, Verified, "System text", "Above the time and date while unarmed or fully armed."),
		text("part_arm_banner", "Part arm banner", 0x1190, 16, Verified, "System text", "Above the time and date while part armed."),
		text("engineer_reset", "Reset message", 0x1100, 32, Verified, "System text", "Shown when the panel needs an engineer reset."),
		text("anti_code_reset", "Anti-code message", 0x1120, 32, Verified, "System text", "Shown when the panel needs an anti-code reset."),
		text("service", "Service message", 0x1140, 32, Verified, "System text", "Shown when the panel needs a daytime (service) reset."),
		text("location", "Location text", 0x1160, 32, Verified, "System text", "Where the panel is. The engineer sees it in Engineer utilities."),
		text("printer_header", "Printer header", 0x11A0, 16, Verified, "System text", "Printed at the top of log printouts and sent with SMS messages."),
	}
	for i := range 3 {
		n := strconv.Itoa(i + 1)
		fields = append(fields, text("part_arm_"+n, "Part arm "+n+" text", 0x1800+16*i, 16, Verified, "Part arm text",
			"Name shown for part arm "+n+" in every area."))
	}
	for i := range 4 {
		n := strconv.Itoa(i + 1)
		help := "Shown on keypads while custom output " + n + " is on."
		if i < 2 {
			help += " The message is silent."
		} else {
			help += " The keypad sounds every 30 seconds for 3 minutes or until a code is entered or Reset is pressed."
		}
		fields = append(fields, text("custom_output_"+n, "Custom output "+n+" text", 0x1F80+16*i, 16, Verified, "Custom output text", help))
	}
	// PC output 4's text ("a") wrote 0x260 (2026-12-06): 16 each from 0x230, room for 8; the 64 has 4.
	for i := range 4 {
		n := strconv.Itoa(i + 1)
		fields = append(fields, text("pc_output_"+n, "PC output "+n+" text", 0x230+16*i, 16, Verified, "PC output text",
			"Name shown for PC control output "+n+" at the keypad and in Wintex."))
	}
	return Resource{Key: "messages", Label: "Text", Count: 1, First: 1, Fields: fields}
}

// zoneTypeHelp is INS176's description of each zone type (5.1), in short.
var zoneTypeHelp = map[int]string{
	0:  "Not monitored at all.",
	1:  "The main entry/exit door. Opening it while armed starts the entry delay; it's the way out during the exit time.",
	2:  "Another entry/exit door with its own (Entry 2) delay, such as a back or garage door.",
	3:  "Guard in the installation manual. For detectors off the entry route that alarm when armed.",
	4:  "Guard Access in the installation manual. Allows movement on the entry route during entry and exit. In part arm it starts entry mode.",
	5:  "Alarms (internal sounders) at any time; a full intruder alarm when armed.",
	6:  "A silent alarm when disarmed; a full intruder alarm when armed.",
	7:  "Panic or hold-up alarm at any time, armed or not.",
	8:  "Silent panic or hold-up alarm at any time.",
	9:  "Smoke detectors: a fire alarm with the fire tone at any time, and the bell pulses.",
	10: "A silent alarm at any time, reported as medical.",
	11: "A silent alarm at any time, reported as a gas alarm.",
	12: "A silent alarm at any time, reported as auxiliary.",
	13: "Tamper loops: an internal alarm when disarmed, an intruder alarm when armed.",
	14: "A button outside the door that finishes arming (with the Exit terminator arming mode).",
	15: "A key switch: open and close once to arm its areas, again to disarm. Check keyswitch attributes at the keypad.",
	16: "A key switch: arms its areas while open, disarms when closed. Check keyswitch attributes at the keypad.",
	17: "While open, keypads in its areas ignore every key.",
	18: "While open, omits other zones in its areas that have the Omittable attribute.",
	19: "Works as its own custom attributes say.",
	20: "Multi-action PA buttons or confirmed PA, with the local sounders.",
	21: "Multi-action PA buttons or confirmed PA, silent.",
}

func zoneTypes() []Option {
	keys := make([]int, 0, len(connect.ZoneTypes))
	for k := range connect.ZoneTypes {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]Option, 0, len(keys))
	for _, k := range keys {
		out = append(out, Option{k, connect.ZoneTypes[k]})
	}
	return out
}

func areas(n int) []Option {
	out := make([]Option, n)
	for i := range n {
		out[i] = Option{i + 1, string(rune('A' + i))}
		if i >= 26 { // the Elite 640's 64 areas: past Z, by number
			out[i].Label = strconv.Itoa(i + 1)
		}
	}
	return out
}

// tones are the sounder options the panel, keypads and expanders share, in key order.
func tones() []Option {
	return []Option{{1, "Fire tones"}, {2, "Alarm tones"}, {3, "Fault tones"}, {4, "Service tones"},
		{5, "Entry tones"}, {6, "Exit tones"}, {7, "Chime tones"}}
}

// A user code is 3 bytes. The last four digits are the first two bytes, a digit a nibble, high
// nibble first; any digits before them (a 5- or 6-digit code) are the third byte, right-aligned
// behind the D filler. So 1234 is 12 34 DD, 51234 is 12 34 D5 and 561234 is 12 34 56; FF EE DD
// is unprogrammed. Found on the Elite 64 (V6.06.02) on 2026-12-07 with codes of 4, 5 and 6
// digits set at the keypad (/v1/codes/probe).

// CodeDigits reads stored code bytes as the code's digits: "" for an unprogrammed code, or for
// bytes that aren't a code.
func CodeDigits(b []byte) string {
	if len(b) != 3 || !CodeSet(b) { // blank memory (00 00 00) would read as 000000
		return ""
	}
	digit := func(n byte) bool { return n <= 9 }
	last4 := []byte{b[0] >> 4, b[0] & 0xF, b[1] >> 4, b[1] & 0xF}
	var lead []byte
	switch hi, lo := b[2]>>4, b[2]&0xF; {
	case hi == 0xD && lo == 0xD:
	case hi == 0xD && digit(lo):
		lead = []byte{lo}
	case digit(hi) && digit(lo):
		lead = []byte{hi, lo}
	default:
		return ""
	}
	out := make([]byte, 0, 6)
	for _, n := range append(lead, last4...) {
		if !digit(n) {
			return ""
		}
		out = append(out, '0'+n)
	}
	return string(out)
}

// EncodeCode lays out a code of 4 to 6 digits as the panel stores it; "" is unprogrammed.
func EncodeCode(code string) []byte {
	if code == "" {
		return []byte{0xFF, 0xEE, 0xDD}
	}
	n := len(code)
	d := func(i int) byte { return code[i] - '0' }
	lead := []byte{0xD, 0xD}
	for i := range n - 4 { // right-aligned behind the filler
		lead[2-(n-4)+i] = d(i)
	}
	return []byte{d(n-4)<<4 | d(n-3), d(n-2)<<4 | d(n-1), lead[0]<<4 | lead[1]}
}

// idSet reports whether a tag or keyfob ID is stored: an empty slot is all FF.
func idSet(b []byte) bool { return !bytes.Equal(b, bytes.Repeat([]byte{0xFF}, len(b))) }

// codeText is a user's code: its digits, or 0x and the bytes when they aren't a code the panel
// could have stored (which is never written back).
var codeText = &SecretText{
	Text: func(b []byte) string {
		if !CodeSet(b) {
			return ""
		}
		if d := CodeDigits(b); d != "" {
			return d
		}
		return fmt.Sprintf("0x%X", b)
	},
	Bytes: func(s string) ([]byte, error) {
		if s == "" {
			return EncodeCode(""), nil
		}
		if len(s) < 4 || len(s) > 6 || strings.Trim(s, "0123456789") != "" {
			return nil, errors.New("a code is 4 to 6 digits")
		}
		b := EncodeCode(s)
		if !CodeSet(b) { // 000000 is stored as 00 00 00: blank memory
			return nil, errors.New("the panel would store that code the same as no code")
		}
		return b, nil
	},
}

// idText is a tag's or keyfob's ID, in hex as the panel keeps it (4 bytes); an empty slot is all FF.
var idText = &SecretText{
	Text: func(b []byte) string {
		if !idSet(b) {
			return ""
		}
		return fmt.Sprintf("%X", b)
	},
	Bytes: func(s string) ([]byte, error) {
		if s == "" {
			return []byte{0xFF, 0xFF, 0xFF, 0xFF}, nil
		}
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != 4 {
			return nil, errors.New("an ID is 8 hex digits")
		}
		return b, nil
	},
}

// passwordText is a password of up to size characters, padded with spaces as the panel's other text
// is (Wintex pads it so too, 0x55A6D2, and the V6 default images hold spaces).
func passwordText(size int) *SecretText {
	return &SecretText{
		Text: func(b []byte) string {
			for _, c := range b {
				if c < 0x20 || c > 0x7E { // not text: show the bytes rather than lose some
					return fmt.Sprintf("0x%X", b)
				}
			}
			return strings.TrimRight(string(b), " ")
		},
		Bytes: func(s string) ([]byte, error) {
			if len(s) > size {
				return nil, fmt.Errorf("at most %d characters", size)
			}
			for _, c := range []byte(s) {
				if c < 0x20 || c > 0x7E {
					return nil, errors.New("only plain letters, digits and symbols")
				}
			}
			return []byte(s + strings.Repeat(" ", size-len(s))), nil
		},
	}
}

// An unprogrammed code is FF EE DD (pialarm's Wintex captures), or blank memory.
// CodeSet reports whether stored code bytes hold a code (not one of the unprogrammed patterns).
func CodeSet(b []byte) bool {
	for _, empty := range [][]byte{{0xFF, 0xEE, 0xDD}, {0xFF, 0xFF, 0xFF}, {0, 0, 0}} {
		if bytes.Equal(b, empty) {
			return false
		}
	}
	return true
}

func init() { register(Elite64) }

// Ranges merges [start, end) ranges.
func Ranges(rs [][2]int) [][2]int {
	rs = slices.Clone(rs)
	slices.SortFunc(rs, func(a, b [2]int) int { return a[0] - b[0] })
	var out [][2]int
	for _, r := range rs {
		if n := len(out); n > 0 && r[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], r[1])
		} else {
			out = append(out, r)
		}
	}
	return out
}

// ricochetModes are Zone Setup's Ricochet device modes, in the firmware's (value) order.
func ricochetModes() []Option {
	names := []string{"Always awake", "Hybrid", "Auto", "Exp O/P 1-2", "Exp O/P 3-4", "Exp O/P 5-6", "Exp O/P 7-8",
		"Exp O/P 1-3", "Exp O/P 4-6", "Device specific", "Exp O/P 1", "Exp O/P 2", "Exp O/P 3", "Exp O/P 4",
		"Exp O/P 5", "Exp O/P 6", "Exp O/P 7", "Exp O/P 8"}
	out := make([]Option, len(names))
	for i, n := range names {
		out[i] = Option{i, n}
	}
	return out
}
