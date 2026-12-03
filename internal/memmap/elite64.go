package memmap

import (
	"bytes"
	"slices"
	"sort"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// Elite64 is the Premier Elite 64's layout, checked on firmware V6.06.02 (2026-12-03).
//
// How each part was found:
//   - Zone types at 0x000 match what Connect reports for zones 9-12 (1, 3, 3, 3). The other
//     per-zone tables follow every 0x50 (80) bytes, as on the Elite 24 (whose tables are 48 apart).
//   - Zone text at 0x6090 (32 bytes per zone: two 16-character lines) matches Connect's names.
//   - User names at 0x4000 (8 bytes, from user 0, the engineer) match Connect's.
//   - Area exit and entry times at 0x0C48 / 0x0C68 match Connect's area details (30 s, 45 s).
//   - Keypad messages at 0x1100-0x11AF and part-arm names at 0x1800 hold the panel's text, at
//     the Elite 24 V4 addresses.
//   - The event log: the pointer at 0x1FFE matches Connect's log pointer, and the 500 records at
//     0x2000 decode in time order around it.
var Elite64 = &Map{
	Panel:    "Elite 64",
	Firmware: "V6.06.02",
	Log:      Log{Pointer: 0x1FFE, Base: 0x2000, Entries: 500, RecordSize: 8},
	Resources: []Resource{
		{Key: "zones", Label: "Zones", Count: 64, First: 1, Fields: []Field{
			{Key: "name", Label: "Name", Kind: Text, Base: 0x6090, Stride: 32, Size: 16, Status: Verified,
				Help: "Shown on the keypad and in the log."},
			{Key: "name2", Label: "Second line", Kind: Text, Base: 0x60A0, Stride: 32, Size: 16, Status: Inferred},
			{Key: "type", Label: "Type", Kind: Enum, Base: 0x000, Stride: 1, Size: 1, Status: Verified,
				Options: zoneTypes(), Help: "What the zone does when it opens: start the entry timer, alarm when armed, alarm at any time, and so on."},
			{Key: "chime", Label: "Chime", Kind: Enum, Base: 0x050, Stride: 1, Size: 1, Status: Inferred,
				Options: []Option{{0, "Off"}, {1, "Chime 1"}, {2, "Chime 2"}, {3, "Chime 3"}},
				Help:    "The keypad sound when the zone opens while disarmed, if chime is on."},
			{Key: "areas", Label: "Areas", Kind: Bitmask, Base: 0x0A0, Stride: 1, Size: 1, Status: Inferred,
				Options: areas(4), Help: "The areas this zone belongs to."},
			{Key: "wiring", Label: "Wiring", Kind: Enum, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x0F, Status: Inferred,
				Options: []Option{{0, "Normally closed"}, {1, "Normally open"}, {2, "Double pole / EOL"},
					{3, "Triple EOL"}, {4, "1K/1K (3K)"}, {5, "4K7/6K8 (12K)"}, {6, "2K2/4K7 (6K8)"},
					{7, "4K7/4K7"}, {8, "WD monitor"}}},
			{Key: "wireless", Label: "Wireless", Kind: Bool, Base: 0x0F0, Stride: 1, Size: 1, Mask: 0x80, Status: Inferred,
				Help: "Set on this panel's wireless zones (9-12); meaning not confirmed."},
			{Key: "omittable", Label: "Can be omitted", Kind: Bool, Base: 0x140, Stride: 2, Size: 1, Mask: 0x01, Status: Inferred,
				Help: "Whether a user can omit (bypass) the zone when arming."},
			{Key: "double_knock", Label: "Double knock", Kind: Bool, Base: 0x141, Stride: 2, Size: 1, Mask: 0x01, Status: Inferred,
				Help: "Needs two activations, or one long one, to cause an alarm."},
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
			{Key: "code", Label: "Code", Kind: Secret, Base: 0x4190, Stride: 3, Size: 3, Status: Inferred,
				IsSet: codeSet, Help: "Never shown. Only whether one is set."},
		}},
		{Key: "keypads", Label: "Keypads", Count: 16, First: 1, Fields: []Field{
			{Key: "areas", Label: "Areas", Kind: Bitmask, Base: 0x0FA0, Stride: 2, Size: 1, Status: Inferred,
				Options: areas(4), Help: "The areas this keypad can arm and disarm."},
			{Key: "volume", Label: "Volume", Kind: Int, Base: 0x1000, Stride: 1, Size: 1, Min: 0, Max: 7, Status: Inferred},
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
