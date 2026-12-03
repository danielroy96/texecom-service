package memmap

import (
	"bytes"
	"slices"
	"sort"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// Elite64 is the Premier Elite 64's layout, checked on firmware V6.06.02 (2026-12-03).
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
// Not mapped: 0x1FC8 counts programming sessions (+1 each); three 3-byte records near 0x5520
// change in each session (timestamps?).
var Elite64 = &Map{
	Panel:    "Elite 64",
	Firmware: "V6.06.02",
	Log:      Log{Pointer: 0x1FFE, Base: 0x2000, Entries: 500, RecordSize: 8},
	Resources: []Resource{
		{Key: "zones", Label: "Zones", Count: 64, First: 1, Fields: []Field{
			{Key: "name", Label: "Text", Kind: Text, Base: 0x6090, Stride: 32, Size: 32, Status: Verified,
				Help: "Shown on the keypad (16 characters a line) and in the log."},
			{Key: "type", Label: "Type", Kind: Enum, Base: 0x000, Stride: 1, Size: 1, Status: Verified,
				Options: zoneTypes(), Help: "What the zone does when it opens: start the entry timer, alarm when armed, alarm at any time, and so on."},
			{Key: "areas", Label: "Areas", Kind: Bitmask, Base: 0x0A0, Stride: 1, Size: 1, Status: Verified,
				Options: areas(4), Help: "The areas this zone belongs to. A zone in several areas only counts when all of them are armed."},
			{Key: "chime", Label: "Chime", Kind: Enum, Base: 0x050, Stride: 1, Size: 1, Status: Verified,
				Options: []Option{{0, "Off"}, {1, "Chime 1"}, {2, "Chime 2"}, {3, "Chime 3"}},
				Help:    "The tone the keypads play when the zone opens while chime is on."},
			{Key: "attributes_1", Label: "Attributes", Kind: Bitmask, Base: 0x140, Stride: 2, Size: 1, Status: Verified,
				Options: []Option{{1, "Omittable"}, {2, "Force omit"}, {3, "Part 1 omit"}, {4, "Part 2 omit"},
					{5, "Part 3 omit"}, {6, "Access"}, {7, "Entry/Exit 2"}, {8, "Guard"}},
				Help: "Omittable: can be omitted when arming. Force omit: omitted if open at the end of the exit time, rather than failing to arm. Part n omit: left out of part arm n. Access: can be walked past during exit and entry."},
			{Key: "attributes_2", Label: "More attributes", Kind: Bitmask, Base: 0x141, Stride: 2, Size: 1, Status: Verified,
				Options: []Option{{1, "Double knock"}, {2, "Beam pair"}, {3, "On test"}, {4, "Activity"},
					{5, "Reset"}, {6, "Auto re-arm"}, {7, "Quick response"}, {8, "Engineer alarm"}},
				Help: "Double knock: alarms only on two activations within the double-knock window, or one that lasts it."},
			{Key: "wireless", Label: "Wireless", Kind: Bool, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x80, Status: Verified,
				Help: "A Ricochet wireless device is learned to this zone. Set by learning a device, not here."},
			{Key: "wiring", Label: "Wiring", Kind: Enum, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x0F, Status: Verified,
				When: &Condition{"wireless", false},
				Options: []Option{{0, "Normally closed"}, {1, "Normally open"}, {2, "Double pole / EOL"},
					{3, "Triple EOL"}, {4, "1K/1K (3K)"}, {5, "4K7/6K8 (12K)"}, {6, "2K2/4K7 (6K8)"},
					{7, "4K7/4K7"}, {8, "WD monitor"}}},
			{Key: "device_mode", Label: "Device mode", Kind: Enum, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x0F, Status: Inferred,
				When:    &Condition{"wireless", true},
				Options: []Option{{0, "Always awake"}, {1, "Hybrid"}, {2, "Auto"}},
				Help:    "How the wireless device reports. Always awake (contacts) and Auto (motion sensors) are confirmed; Hybrid isn't yet."},
		}},
		{Key: "areas", Label: "Areas", Count: 4, First: 1, Fields: []Field{
			{Key: "name", Label: "Name", Kind: Text, Base: 0x16A0, Stride: 16, Size: 16, Status: Verified},
			{Key: "exit_time", Label: "Exit time", Kind: Int, Base: 0x0C48, Stride: 2, Size: 2, Min: 0, Max: 300, Unit: "s",
				Status: Verified, Help: "How long you have to leave after arming."},
			{Key: "entry_time", Label: "Entry time", Kind: Int, Base: 0x0C68, Stride: 2, Size: 2, Min: 0, Max: 300, Unit: "s",
				Status: Verified, Help: "How long you have to disarm after opening an entry zone."},
		}},
		{Key: "users", Label: "Users", Count: 50, First: 0, Fields: []Field{
			{Key: "name", Label: "Name", Kind: Text, Base: 0x4000, Stride: 8, Size: 8, Status: Verified,
				Help: "User 0 is the engineer and user 1 the master user."},
			{Key: "code", Label: "Code", Kind: Secret, Base: 0x4190, Stride: 3, Size: 3, Status: Verified,
				IsSet: codeSet, Help: "Never shown. Only whether one is set."},
		}},
		{Key: "keypads", Label: "Keypads", Count: 16, First: 1, Fields: []Field{
			{Key: "areas", Label: "Areas", Kind: Bitmask, Base: 0x0FA0, Stride: 2, Size: 1, Status: Verified,
				Options: areas(4), Help: "The areas this keypad sounds for, arms and disarms, and raises a tamper for."},
			{Key: "options", Label: "Options", Kind: Bitmask, Base: 0x0FE0, Stride: 2, Size: 1, Status: Verified,
				Options: []Option{{1, "PA (1 and 3)"}, {2, "Fire (4 and 6)"}, {3, "Medical (7 and 9)"}, {4, "Tamper"},
					{5, "PA is audible"}, {6, "PA is delayed"}, {7, "Quick arm"}, {8, "Info LED follows output"}},
				Help: "PA, Fire, Medical: the key pairs that raise those alarms. Tamper: removing the cover causes a tamper alarm."},
			{Key: "volume", Label: "Speaker volume", Kind: Int, Base: 0x1000, Stride: 1, Size: 1, Min: 1, Max: 8, Offset: 1,
				Status: Verified, Help: "Entry, exit and warning tones. Alarms are always full volume."},
		}},
		{Key: "messages", Label: "Keypad messages", Count: 1, First: 1, Fields: []Field{
			{Key: "banner", Label: "Banner", Kind: Text, Base: 0x1180, Size: 16, Status: Verified,
				Help: "The top line of the keypad when idle."},
			{Key: "engineer_reset", Label: "Engineer reset message", Kind: Text, Base: 0x1100, Size: 32, Status: Verified,
				Help: "Shown when an alarm needs an engineer reset."},
			{Key: "arc_reset", Label: "ARC reset message", Kind: Text, Base: 0x1120, Size: 32, Status: Verified},
			{Key: "service", Label: "Service message", Kind: Text, Base: 0x1140, Size: 32, Status: Verified},
			{Key: "location", Label: "Panel location", Kind: Text, Base: 0x1160, Size: 32, Status: Verified},
			{Key: "part_arm_header", Label: "Part-arm header", Kind: Text, Base: 0x1190, Size: 16, Status: Verified},
			{Key: "part_arm_1", Label: "Part arm 1 name", Kind: Text, Base: 0x1800, Size: 16, Status: Verified},
			{Key: "part_arm_2", Label: "Part arm 2 name", Kind: Text, Base: 0x1810, Size: 16, Status: Verified},
			{Key: "part_arm_3", Label: "Part arm 3 name", Kind: Text, Base: 0x1820, Size: 16, Status: Verified},
		}},
	},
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
	}
	return out
}

// codeSet: an unprogrammed code is FF EE DD (pialarm's Wintex captures), or blank memory.
func codeSet(b []byte) bool {
	for _, empty := range [][]byte{{0xFF, 0xEE, 0xDD}, {0xFF, 0xFF, 0xFF}, {0, 0, 0}} {
		if bytes.Equal(b, empty) {
			return false
		}
	}
	return true
}

// For finds the map for a panel model, or nil.
func For(model string) *Map {
	if model == Elite64.Panel {
		return Elite64
	}
	return nil
}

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
