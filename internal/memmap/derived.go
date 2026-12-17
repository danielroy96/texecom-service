package memmap

import (
	"fmt"
	"maps"
	"slices"
)

// Caps is a model's item capacities, from the Premier Elite Series installation manual (INS176-15,
// System Overview), plus its Ricochet wireless capacity (from Wintex, see layout). A zero leaves
// the base map's count unchanged.
type Caps struct {
	Zones, Areas, Suites, Users, Keypads, Expanders, Wireless int
}

// place is where one Elite 64 field sits on another model: its first item's address, and the
// stride and width of its items when they differ from the Elite 64's (0 keeps the Elite 64's). A
// field the Elite 64 lists item by item (outputs, holiday dates, ARCs) is placed by addrs instead.
type place struct {
	base, stride, size int
	addrs              []int
}

// layout says how another model's config memory relates to the Elite 64 base map.
//
// The addresses come from Wintex (8.2.1.15) itself, not from guesswork. Wintex sets up each panel
// model's address tables in one routine (Wintex.exe 0x537F5C, read in Ghidra 2026-12-13): a switch
// on the panel type that stores, per model, the capacities and the base address of each table
// that moves between models (zone attributes, zone text, the user tables, the wireless device
// IDs...). The Elite 64's case gives each variable's Elite 64 address, which matches this
// verified base map, so each moved field is found by its Elite 64 address and read off the other
// model's case. A second routine (0x529AC0, tables at 0x730950-0x73115C) relocates a few fixed
// address ranges per model; the model-specific ones are folded in here (the 32 KB models keep zone
// text at 0x5400). Every placement was checked against the Wintex V6 default images (.def) — the
// defaults move with the tables (zone areas, wiring, user codes and user config) — and for
// overlaps: each model's moved tables tile exactly (the Elite 168's user tables run 0x4000,
// 0x4640, 0x4898, 0x4960, 0x4AF0, 0x4C80, 0x4D48, 0x4E10, 0x4FA0, each ending where the next
// starts).
//
// Each model's firmware (V6.06.03, 2026-12-17) was then checked against these maps: every EEPROM
// call in the model's image paired with the Elite 64's (the same code, the address constants
// aside), giving each 64 address its address on the model. That settled where Wintex disagrees
// with itself, and placed what Wintex alone couldn't (shifts, the logs, live memory).
//
// Fields not in moved keep the Elite 64's address, or are moved by shifts. inferred lists fields
// placed but only read: none since the firmware check, but the 640's layout can use it. dropped
// lists fields that have no known place on the model.
type layout struct {
	moved    map[string]place
	inferred []string
	dropped  []string
	// protected are this model's own secret ranges, added to the Elite 64's (or, when
	// relocatesAll, in place of them).
	protected [][2]int
	// relocatesAll says the model moves every block (the Elite 640), so no field keeps the Elite
	// 64's address: each stored field must be in moved or dropped.
	relocatesAll bool
	// logs are the model's logs (nil: the Elite 64's), and volatile the config ranges the panel
	// changes by itself (nil: none known; the Elite 64's Ricochet reports aren't carried over).
	logs     []Log
	volatile [][2]int
	// shifts move whole address ranges, as the model's firmware has them: any field (or any item
	// of a field listed item by item) whose bytes fall in a range moves by its offset. Fields in
	// moved aren't shifted. A field placed by base and stride must lie wholly in one range.
	shifts []rangeShift
	// configSize is the model's config memory in bytes.
	configSize int
	// liveProtected are the live-memory ranges a typed code shows in (codeSlots), never read out.
	// Every layout gives them: derive panics without.
	liveProtected [][2]int
	// live is where this model's firmware keeps the live-memory (RAM) values the service reads
	// and writes. RAM follows the firmware build, not the Wintex config layout, and differs on
	// every model, so nil drops them all rather than read (or write) the wrong RAM.
	live *liveRAM
}

// rangeShift moves the config addresses [lo, hi) by by.
type rangeShift struct{ lo, hi, by int }

// shift returns where the bytes [lo, hi) of field key start on this model: moved by the shift
// whose range holds them, else where they are. It panics if they straddle a range's edge.
func (l layout) shift(key string, lo, hi int) int {
	for _, s := range l.shifts {
		if lo >= s.lo && hi <= s.hi {
			return lo + s.by
		}
		if lo < s.hi && hi > s.lo {
			panic(fmt.Sprintf("memmap: %s (%#x-%#x) straddles the shifted range %#x-%#x", key, lo, hi, s.lo, s.hi))
		}
	}
	return lo
}

// sessions places a model's keypad sessions (codeSlots): base, then how many. Each is 0x82 bytes
// on the Elite 12 to 168 with its code-entry bytes at +0x2B, as on the 64. The bases match the
// Elite 64's 0x0C74 at 11 to 25 places in each image; the counts are each firmware's session
// loops (2 on the 12, 4 on the 24/48, 8 on the 88/168), and main points the session pointer at
// the wired keypads' block straight after them on every model (0x0CD2, 0x0DEE, 0x0E5C, 0x1158,
// 0x1362).
func sessions(base, n int) [][2]int { return codeSlots(base, 0x82, n, 0x2B) }

// liveRAM is a model's live-memory addresses, from its firmware (V6.06.03): each Elite 64 address
// was found in the model's image by the code around it (the same instructions, the address bytes
// aside). The timer-control and test bytes match at five or more places each; the keypad screen
// and lights at one place each, and on every model the lights sit 0x21 past the screen, as on the
// 64. The rest stay unknown and are dropped: the wired keypads' screens, the wired-device status
// block (its 0x0F00 base isn't settled) and the Ricochet tables (their sizes vary by model). Where
// typed codes show (LiveProtected) is set by the layout, as it must be known on every model.
type liveRAM struct {
	display, keypadLEDs       int
	timerControl              int
	testsRunning, testsVolume int
}

// logsAt is the Elite 64's logs as a model's firmware keeps them: by key, each log's base and
// entry count. The pointers (0x1FFE, 0x1FC8, 0x1FDC) and 8-byte records are the same on the Elite
// 12 to 168.
func logsAt(at map[string][2]int) []Log {
	logs := slices.Clone(Elite64.Logs)
	for i := range logs {
		if p, ok := at[logs[i].Key]; ok {
			logs[i].Base, logs[i].Entries = p[0], p[1]
		}
	}
	return logs
}

// What the firmware settled for every older-family model (Elite 12, 24, 48, 88, 168), V6.06.03,
// 2026-12-17: each model's EEPROM calls were paired with the Elite 64's (the same code, the
// constants aside), and the default images checked. Suite text (0x5E8), the ARC client IDs
// (0xD58), the system-config bytes 0x1070-0x107F (0x1077 too), 0xC47 and custom output 1's text
// (0x1F80) stay at the Elite 64's addresses on all of them, although Wintex's relocation table
// (0x529AC0) moves those ranges: the firmware is what the panel runs, so they're placed as on the
// 64. The report codes keep the 64's addresses up to 0x1D4B; the 14 events after the first 103
// (0x5950-0x599D on the 64) move as one block, as do the PC output texts (0x230-0x26F).

// family32k is the Elite 12, 24 and 48: the Elite 64's 32 KB layout with smaller zone tables (48
// slots, so zone areas at 0x60 and wiring at 0x90 where the 64 has 0xA0 and 0xF0), zone text at
// 0x5400 and zone groups at 0x708. The firmware is the Elite 64's code built per model, so its RAM
// moves: live is the model's own. The logs are the 64's, but the system log's length is set per
// model at start-up (the firmware's main routine: 250 entries on the 12, 500 on the 24 and 48).
func family32k(live *liveRAM, systemLog int, codes [][2]int) layout {
	return layout{
		liveProtected: codes,
		logs:          logsAt(map[string][2]int{"system": {0x2000, systemLog}}),
		moved: map[string]place{
			"zones.chime": {base: 0x030}, "zones.remote_test": {base: 0x030}, "zones.custom_attributes": {base: 0x030},
			"zones.areas":    {base: 0x060},
			"zones.wireless": {base: 0x090}, "zones.wiring": {base: 0x090}, "zones.device_mode": {base: 0x090},
			"zones.attributes_1": {base: 0x0C0}, "zones.attributes_2": {base: 0x0C1},
			"zones.group": {base: 0x708},
			"zones.name":  {base: 0x5400},
		},
		shifts: []rangeShift{
			{0x0230, 0x0270, 0x0120 - 0x0230}, // PC output texts: 0x120, straight after the zone attributes
			{0x5950, 0x599E, 0x6149 - 0x5950}, // events 104-117's report codes
		},
		// The second code table (0x5E49 on the Elite 64) is at 0x630B here: Wintex relocates
		// 0x7A0-0x9BF to 0x630B.
		protected:  [][2]int{{0x630B, 0x652B}},
		configSize: 0x8000,
		live:       live,
	}
}

// Each model's live memory. The Elite 64's: screen 0x0C0A, lights 0x0C2B, timer control 0x394D,
// tests running 0x38F7 and volume 0x3907.
var (
	live12  = &liveRAM{display: 0x0B64, keypadLEDs: 0x0B85, timerControl: 0x308F, testsRunning: 0x3039, testsVolume: 0x3049}
	live24  = &liveRAM{display: 0x0B7C, keypadLEDs: 0x0B9D, timerControl: 0x3338, testsRunning: 0x32DF, testsVolume: 0x32EF}
	live48  = &liveRAM{display: 0x0BEA, keypadLEDs: 0x0C0B, timerControl: 0x3645, testsRunning: 0x35EF, testsVolume: 0x35FF}
	live88  = &liveRAM{display: 0x0CDE, keypadLEDs: 0x0CFF, timerControl: 0x3DA8, testsRunning: 0x3D47, testsVolume: 0x3D57}
	live168 = &liveRAM{display: 0x0EA6, keypadLEDs: 0x0EC7, timerControl: 0x47E2, testsRunning: 0x4784, testsVolume: 0x4794}
)

// family64k is the Elite 88 and 168: 168-slot zone tables, zone text at 0x2000, zone groups at
// 0xA00, the user tables rebuilt for 200 users from 0x4000, and the wireless device IDs at 0xC650.
//
// From the firmware: custom outputs 3 and 4 (the Elite 64's 0x0B40-0x0B8F, records and
// attributes) are at 0x37B0-0x37FF (the output bank table, 0xA030C on both, and the default
// images: 0x0B40 is 0xFF here, 0x37B0 holds the 64's 0x0B40 defaults); the PC output texts are at
// 0x3F0; and the logs move (the log routines, 0xF0402 on the 88 and 0xF0566 on the 168): the
// system log to 0x8000 (1,000 entries on the 88, 2,000 on the 168), the mandatory log to 0x5F40
// and the alarm log to 0x3500 with 32 entries. The 168 keeps each entry's second area byte (its
// areas 9-16; a LOG message's ninth byte) in a table of its own, a byte a slot: 0x3600, 0x6EE0
// and 0xBE80 (HighAreas).
func family64k(zoneAreaBytes int, live *liveRAM, codes [][2]int) layout {
	systemLog := 1000
	if zoneAreaBytes == 2 {
		systemLog = 2000
	}
	l := layout{
		moved: map[string]place{
			"zones.chime": {base: 0x0A8}, "zones.remote_test": {base: 0x0A8}, "zones.custom_attributes": {base: 0x0A8},
			"zones.areas":        {base: 0x150},
			"zones.attributes_1": {base: 0x2A0}, "zones.attributes_2": {base: 0x2A1},
			"zones.group":     {base: 0xA00},
			"zones.name":      {base: 0x2000},
			"users.code":      {base: 0x4640},
			"users.areas":     {base: 0x4960},
			"users.options_1": {base: 0x4AF0}, "users.options_2": {base: 0x4AF1},
			"users.config":       {base: 0x4C80},
			"users.time_lock":    {base: 0x4D48},
			"users.tag":          {base: 0x4FA0},
			"wireless.device_id": {base: 0xC650},
		},
		shifts: []rangeShift{
			{0x0230, 0x0270, 0x03F0 - 0x0230}, // PC output texts
			{0x0B40, 0x0B90, 0x37B0 - 0x0B40}, // custom outputs 3 and 4, and their attributes
			{0x5950, 0x599E, 0x5D1D - 0x5950}, // events 104-117's report codes
		},
		logs: logsAt(map[string][2]int{
			"system": {0x8000, systemLog}, "mandatory": {0x5F40, 500}, "alarm": {0x3500, 32},
		}),
		live:          live,
		liveProtected: codes,
		configSize:    0x10000,
		protected: [][2]int{
			{0x4898, 0x4960}, // the second code table (0x5E49 on the Elite 64)
			{0xF2C4, 0xF2D4}, // comms module PINs: the communicator block sits 0x8000 higher in the .def
		},
	}
	// Zone wiring: 0x1F8 on the 88, straight after its byte-a-zone area table; 0x540 on the 168,
	// whose area table is two bytes a zone (Wintex's area-mask width is 2 there) and which has a
	// two-byte table between attributes and wiring.
	wiring := 0x1F8
	if zoneAreaBytes == 2 {
		wiring = 0x540
	}
	for _, k := range []string{"zones.wireless", "zones.wiring", "zones.device_mode"} {
		l.moved[k] = place{base: wiring}
	}
	if zoneAreaBytes == 2 {
		l.moved["zones.areas"] = place{base: 0x150, stride: 2, size: 2}
		// The 168's door-access table moves up from 0x18B0 with the other user tables.
		l.moved["users.doors"] = place{base: 0x4E10}
		high := map[string]int{"system": 0xBE80, "mandatory": 0x6EE0, "alarm": 0x3600}
		for i := range l.logs {
			l.logs[i].HighAreas = high[l.logs[i].Key]
		}
	}
	return l
}

// derive builds a map for a panel whose config layout is known relative to a verified base map but
// which hasn't been checked on a real panel of this model. It clones the base, renames it, places
// every field by the model's layout, applies the model's capacities (resource counts and the width
// of the area-assignment option lists), and downgrades each verified field to Derived — still
// writable, so the community can test on their own panels, but flagged in the schema as
// unverified. Fields the base already leaves Inferred (read-only, uncertain even there), and those
// the layout can't settle, are Inferred.
func derive(base *Map, model, firmware string, c Caps, fam layout) *Map {
	counts := map[string]int{
		"zones": c.Zones, "areas": c.Areas, "suites": c.Suites, "users": c.Users,
		"keypads": c.Keypads, "expanders": c.Expanders, "wireless": c.Wireless,
	}
	seen := map[string]bool{}
	m := *base // copy the struct; the slices not rebuilt below are shared read-only
	m.Panel = model
	m.Firmware = firmware
	if fam.configSize > 0 {
		m.ConfigSize = fam.configSize
	}
	m.Resources = make([]Resource, 0, len(base.Resources))
	for _, r := range base.Resources {
		fields := make([]Field, 0, len(r.Fields))
		for _, f := range r.Fields {
			key := r.Key + "." + f.Key
			if slices.Contains(fam.dropped, key) {
				seen[key] = true
				continue
			}
			if f.Status == Verified {
				f.Status = Derived
			}
			if slices.Contains(fam.inferred, key) {
				seen[key] = true
				f.Status = Inferred
			}
			p, ok := fam.moved[key]
			if !ok && fam.relocatesAll && f.Stored() && f.Size > 0 {
				panic(fmt.Sprintf("memmap: %s layout doesn't place %s", model, key))
			}
			if ok && (f.Addrs != nil) != (p.addrs != nil) {
				panic("memmap: derive must place an explicit address list by addrs, and only one: " + key)
			}
			if ok && p.addrs != nil {
				seen[key] = true
				if len(p.addrs) != len(f.Addrs) {
					panic("memmap: derive needs one address per item: " + key)
				}
				f.Addrs = slices.Clone(p.addrs)
				if p.size > 0 {
					f.Size = p.size
				}
			} else if ok {
				seen[key] = true
				f.Base = p.base
				if p.stride > 0 {
					f.Stride = p.stride
				}
				if p.size > 0 {
					f.Size = p.size
				}
			}
			if f.Addrs != nil && !ok {
				f.Addrs = slices.Clone(f.Addrs)
				for i, a := range f.Addrs {
					f.Addrs[i] = fam.shift(key, a, a+f.Size)
				}
			} else if !ok && f.Stored() && f.Size > 0 {
				n := r.Count
				if c, ok := counts[r.Key]; ok && c > 0 {
					n = c
				}
				f.Base = fam.shift(key, f.Addr(0), f.Addr(n-1)+f.Size)
			}
			// Area-assignment bitmasks (options A, B, C...) list the base model's areas; regrow
			// them to this model's, capped by how many areas the field's bytes can hold.
			if c.Areas > 0 && f.Kind == Bitmask && isAreaOptions(f.Options) {
				f.Options = areas(min(c.Areas, f.Size*8))
			}
			fields = append(fields, f)
		}
		if len(fields) == 0 && len(r.Fields) > 0 {
			continue // every field dropped: the model has no known place for this resource
		}
		r.Fields = fields
		if n, ok := counts[r.Key]; ok && n > 0 {
			r.Count = n
		}
		m.Resources = append(m.Resources, r)
	}
	for _, keys := range [][]string{slices.Collect(maps.Keys(fam.moved)), fam.inferred, fam.dropped} {
		for _, k := range keys {
			if !seen[k] {
				panic(fmt.Sprintf("memmap: %s layout names %s, which the base map doesn't have", model, k))
			}
		}
	}
	if fam.relocatesAll {
		m.Protected = slices.Clone(fam.protected)
	} else {
		m.Protected = append(slices.Clone(base.Protected), fam.protected...)
	}
	// The Ricochet receiver's reports (the Elite 64's 0x54D0 table) and the range they make
	// volatile aren't in Wintex's tables, and on the 32 KB models zone text now covers 0x5400-0x59FF,
	// so neither is carried over: the wireless diagnostics just show no signal readings.
	m.Volatile = slices.Clone(fam.volatile)
	m.WirelessDiagnostics = Table{}
	if fam.logs != nil {
		m.Logs = slices.Clone(fam.logs)
	}
	// Live memory (RAM) is model-specific and not derivable from the Wintex config layout, so only
	// what the model's firmware settled (fam.live) is kept: the rest is dropped rather than point
	// the reader, or a write, at the wrong RAM. The dashboard's live status (wired-device and
	// wireless diagnostics) just goes quiet; callers already treat a zero address or empty table as
	// "not known".
	m.Display, m.KeypadLEDs, m.TimerControl = 0, 0, 0
	m.PanelTests = nil
	m.WiredKeypads = nil
	if fam.liveProtected == nil {
		panic("memmap: " + model + " layout doesn't say where typed codes show in live memory")
	}
	m.LiveProtected = slices.Clone(fam.liveProtected)
	m.Network, m.Ricochet = NetworkLive{}, RicochetLive{}
	if l := fam.live; l != nil {
		m.Display, m.KeypadLEDs, m.TimerControl = l.display, l.keypadLEDs, l.timerControl
		m.PanelTests = &PanelTestsLive{Running: l.testsRunning, Volume: l.testsVolume}
	}
	return &m
}

// isAreaOptions reports whether an option list is the area list the areas helper builds: value i+1,
// label the i-th letter. Other bitmasks (tones, reports, config flags) have descriptive labels, so
// they don't match.
func isAreaOptions(opts []Option) bool {
	if len(opts) == 0 {
		return false
	}
	for i, o := range opts {
		if o.Value != i+1 || o.Label != string(rune('A'+i)) {
			return false
		}
	}
	return true
}

// The Premier Elite models derived from the Elite 64 map. Capacities are from INS176-15 (the Elite
// 12's from Wintex's case for it, panel type 0x12: 12 zones, 4 wired and 8 wireless, 2 areas, 8
// users, 2 keypads, 1 expander); the wireless capacity is Wintex's (8, 16, 32, 64, 128 Ricochet
// devices), which for the Elite 48 is fewer than its zones 9-48 and for the 168 ends the device ID
// table exactly where Wintex's next table starts (0xC7D0). Addresses are Wintex's (see layout),
// checked against each model's V6.06.03 firmware, and flagged unverified until checked on a real
// panel. The Elite 12's firmware is the Elite 24's with smaller capacities (its EEPROM calls give
// the same addresses but for a few capacity constants), so it takes the 24's layout. The Elite 640
// moves every block (family640, derived640.go).
func init() {
	register(derive(Elite64, "Elite 12", "V6.06.02", Caps{Zones: 12, Areas: 2, Suites: 2, Users: 8, Keypads: 2, Expanders: 1, Wireless: 8}, family32k(live12, 250, sessions(0x0BCE, 2))))
	register(derive(Elite64, "Elite 24", "V6.06.02", Caps{Zones: 24, Areas: 2, Suites: 2, Users: 25, Keypads: 4, Expanders: 2, Wireless: 16}, family32k(live24, 500, sessions(0x0BE6, 4))))
	register(derive(Elite64, "Elite 48", "V6.06.02", Caps{Zones: 48, Areas: 4, Suites: 4, Users: 50, Keypads: 4, Expanders: 4, Wireless: 32}, family32k(live48, 500, sessions(0x0C54, 4))))
	register(derive(Elite64, "Elite 88", "V6.06.02", Caps{Zones: 88, Areas: 8, Suites: 8, Users: 100, Keypads: 8, Expanders: 8, Wireless: 64}, family64k(1, live88, sessions(0x0D48, 8))))
	register(derive(Elite64, "Elite 168", "V6.06.02", Caps{Zones: 168, Areas: 16, Suites: 16, Users: 200, Keypads: 16, Expanders: 16, Wireless: 128}, family64k(2, live168, sessions(0x0F52, 8))))
	register(derive(Elite64, "Elite 640", "V6.06.02", Caps{Zones: 640, Areas: 64, Suites: 16, Users: 1000, Keypads: 64, Expanders: 64, Wireless: 512}, family640))
}
