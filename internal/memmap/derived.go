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
// Fields not in moved keep the Elite 64's address. inferred lists fields kept there but only
// read: Wintex relocates their address range on every older-family model alike (0x529AC0's shared
// entries), which the .def images don't settle either way, so they aren't written. dropped lists
// fields that have no known place on the model (the PC output texts at 0x230 lie inside the
// bigger models' zone tables).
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
	// configSize is the model's config memory in bytes.
	configSize int
	// liveKnown says whether the base map's live-memory (RAM) addresses — the keypad-lights byte,
	// the timer-control byte, the wired-device and Ricochet status tables — also hold on this
	// model. Those follow the firmware build, not the Wintex config layout, so when liveKnown is
	// false derive drops them rather than read the wrong RAM.
	liveKnown bool
}

// The fields every older-family model (Elite 24, 48, 88, 168) treats alike: see layout.
var (
	olderInferred = []string{
		"suites.name",              // 0x5E8: Wintex relocates 0xD48-0xDC7 to here
		"arcs.client_id",           // 0xD58: inside that same range
		"system_config.open_zones", // 0x1077: Wintex relocates this byte to 0xC47
		"system_config.remote_arming",
		"system_config.battery_replacement",
		"system_options.speaker_tones", // 0xC47
		"messages.custom_output_1",     // 0x1F80: Wintex shifts 0x1E68-0x1F7F up by 4
	}
	olderDropped = append([]string{"messages.pc_output_1", "messages.pc_output_2", "messages.pc_output_3", "messages.pc_output_4"},
		reportCodeFields...) // report codes: Wintex places them per model, not mapped yet
)

// family32k is the Elite 24 and 48: the Elite 64's 32 KB layout with smaller zone tables (48 slots,
// so zone areas at 0x60 and wiring at 0x90 where the 64 has 0xA0 and 0xF0), zone text at 0x5400
// and zone groups at 0x708. The same firmware series as the Elite 64, so its live-memory addresses
// are reused.
var family32k = layout{
	moved: map[string]place{
		"zones.chime": {base: 0x030}, "zones.remote_test": {base: 0x030}, "zones.custom_attributes": {base: 0x030},
		"zones.areas":    {base: 0x060},
		"zones.wireless": {base: 0x090}, "zones.wiring": {base: 0x090}, "zones.device_mode": {base: 0x090},
		"zones.attributes_1": {base: 0x0C0}, "zones.attributes_2": {base: 0x0C1},
		"zones.group": {base: 0x708},
		"zones.name":  {base: 0x5400},
	},
	inferred: olderInferred,
	dropped:  olderDropped,
	// The second code table (0x5E49 on the Elite 64) is at 0x630B here: Wintex relocates
	// 0x7A0-0x9BF to 0x630B.
	protected:  [][2]int{{0x630B, 0x652B}},
	configSize: 0x8000,
	liveKnown:  true,
}

// family64k is the Elite 88 and 168: 168-slot zone tables, zone text at 0x2000, zone groups at
// 0xA00, the user tables rebuilt for 200 users from 0x4000, and the wireless device IDs at 0xC650.
// The firmware build differs, so live-memory addresses aren't reused.
func family64k(zoneAreaBytes int) layout {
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
		inferred:   olderInferred,
		dropped:    olderDropped,
		configSize: 0x10000,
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
	m.Volatile = nil
	m.WirelessDiagnostics = Table{}
	if !fam.liveKnown {
		// Live memory (RAM) is model-specific and not derivable from the Wintex config layout, so
		// drop it rather than point the reader at the wrong addresses. The dashboard's live status
		// (keypad lights, timer state, wired-device and wireless diagnostics) just goes quiet;
		// callers already treat a zero address or empty table as "not known".
		m.Display, m.KeypadLEDs, m.TimerControl = 0, 0, 0
		m.PanelTests = nil
		m.WiredKeypads, m.LiveProtected = nil, nil
		m.Network, m.Ricochet = NetworkLive{}, RicochetLive{}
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

// The Premier Elite models derived from the Elite 64 map. Capacities are from INS176-15
// (docs/roadmap.md, 22); the wireless capacity is Wintex's (16, 32, 64, 128 Ricochet devices),
// which for the Elite 48 is fewer than its zones 9-48 and for the 168 ends the device ID table
// exactly where Wintex's next table starts (0xC7D0). Addresses are Wintex's (see layout) and
// flagged unverified until checked on a real panel. The Elite 640 moves every block (family640,
// derived640.go).
func init() {
	register(derive(Elite64, "Elite 24", "V6.06.02", Caps{Zones: 24, Areas: 2, Suites: 2, Users: 25, Keypads: 4, Expanders: 2, Wireless: 16}, family32k))
	register(derive(Elite64, "Elite 48", "V6.06.02", Caps{Zones: 48, Areas: 4, Suites: 4, Users: 50, Keypads: 4, Expanders: 4, Wireless: 32}, family32k))
	register(derive(Elite64, "Elite 88", "V6.06.02", Caps{Zones: 88, Areas: 8, Suites: 8, Users: 100, Keypads: 8, Expanders: 8, Wireless: 64}, family64k(1)))
	register(derive(Elite64, "Elite 168", "V6.06.02", Caps{Zones: 168, Areas: 16, Suites: 16, Users: 200, Keypads: 16, Expanders: 16, Wireless: 128}, family64k(2)))
	register(derive(Elite64, "Elite 640", "V6.06.02", Caps{Zones: 640, Areas: 64, Suites: 16, Users: 1000, Keypads: 64, Expanders: 64, Wireless: 512}, family640))
}
