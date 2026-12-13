package memmap

import "slices"

// Caps is a model's item capacities, from the Premier Elite Series installation manual (INS176-15,
// System Overview). Only the counts that differ between models in a layout family are listed; the
// rest (holiday dates, control timers, ARCs, wireless slots, singletons) follow the base map. A
// zero leaves the base map's count unchanged.
type Caps struct {
	Zones, Areas, Suites, Users, Keypads, Expanders int
}

// layout says how another model's config memory relates to the Elite 64 base map. at maps a base
// (Elite 64) config address to this model's; nil means the addresses are identical. liveKnown says
// whether the base map's live-memory (RAM) addresses — the keypad-lights byte, the timer-control
// byte, the wired-device and Ricochet status tables — also hold on this model. Those follow the
// firmware build, not the Wintex config layout, so they can't be derived from the .def: when
// liveKnown is false, derive drops them rather than read the wrong RAM.
type layout struct {
	at        func(int) int
	liveKnown bool
}

func (l layout) addr(a int) int {
	if l.at == nil || a == 0 {
		return a
	}
	return l.at(a)
}

// sameFamily is the 32 KB layout (PE24, PE48): byte-for-byte the Elite 64's addresses, and the same
// firmware series, so its live-memory addresses are reused too.
var sameFamily = layout{liveKnown: true}

// family64k is the 64 KB layout of the Elite 88, derived from the Wintex V6 PE88 .def image against
// the Elite 64's PE64 .def. The per-zone attribute tables (zone type, chime, area assignment,
// wiring, attributes, group — all below 0x230) grow from the Elite 64's 80-slot (0x50) spacing to
// the 64 KB family's 168-slot (0xA8) spacing; validated by the zone defaults moving in lock-step
// (areas 0xA0->0x150, wiring 0xF0->0x1F8, attributes 0x140->0x2A0). Everything above the zone block
// keeps its address — suite text (0x5E8), the control-timer/expander/keypad tables (0xC48-0x107E
// are byte-identical between the two .defs), users, areas, outputs, zone text (0x6090), system
// options, communications and ARCs are all unchanged — and the communicator module PINs at the top
// of memory (0x72C4) move up by 0x8000. The 88's 8 areas fit the Elite 64's area bitmasks (the
// narrowest, zone and keypad area assignment, is a byte), and its zone-area table stays one byte a
// zone, so every field's width and stride carry over unchanged. The RAM layout differs (more
// capacity, a different firmware build), so live-memory addresses aren't derived.
//
// The Elite 168 (16 areas) and Elite 640 are NOT built from this: the 168 widens the byte-wide area
// bitmasks (zone, keypad, output area assignment) to two bytes, which moves the tables after them,
// and the 640 relocates whole blocks; both need their own verified derivation before their fields
// can be written.
var family64k = layout{at: to64k, liveKnown: false}

func to64k(a int) int {
	switch {
	case a < 0x230: // the per-zone attribute block: 80-slot tables become 168-slot
		return (a/0x50)*0xA8 + a%0x50
	case a >= 0x7090: // the communicator block at the top of memory
		return a + 0x8000
	default:
		return a
	}
}

// derive builds a map for a panel whose config layout is known relative to a verified base map but
// which hasn't been checked on a real panel of this model. It clones the base, renames it, maps
// every config address through the family layout, applies the model's capacities (resource counts
// and the width of the area-assignment option lists), and downgrades each verified field to Derived
// — still writable, so the community can test on their own panels, but flagged in the schema as
// unverified. Fields the base already leaves Inferred (read-only, uncertain even there) stay
// Inferred. Live-memory addresses are dropped unless the family shares the base's RAM layout.
func derive(base *Map, model, firmware string, c Caps, fam layout) *Map {
	counts := map[string]int{
		"zones": c.Zones, "areas": c.Areas, "suites": c.Suites,
		"users": c.Users, "keypads": c.Keypads, "expanders": c.Expanders,
	}
	m := *base // copy the struct; the slices not rebuilt below are shared read-only
	m.Panel = model
	m.Firmware = firmware
	m.Resources = make([]Resource, len(base.Resources))
	for i, r := range base.Resources {
		r.Fields = slices.Clone(r.Fields)
		for j := range r.Fields {
			f := &r.Fields[j]
			if f.Status == Verified {
				f.Status = Derived
			}
			f.Base = fam.addr(f.Base)
			if f.Addrs != nil {
				f.Addrs = slices.Clone(f.Addrs)
				for k := range f.Addrs {
					f.Addrs[k] = fam.addr(f.Addrs[k])
				}
			}
			// Area-assignment bitmasks (options A, B, C...) list the base model's areas; regrow
			// them to this model's, capped by how many areas the field's bytes can hold.
			if c.Areas > 0 && f.Kind == Bitmask && isAreaOptions(f.Options) {
				n := c.Areas
				if w := f.Size * 8; n > w {
					n = w
				}
				f.Options = areas(n)
			}
		}
		if n, ok := counts[r.Key]; ok && n > 0 {
			r.Count = n
		}
		m.Resources[i] = r
	}
	// Config-memory ranges outside the resources move with the layout too.
	m.Protected = remapRanges(base.Protected, fam)
	m.Volatile = remapRanges(base.Volatile, fam)
	m.WirelessDiagnostics.Base = fam.addr(base.WirelessDiagnostics.Base)
	if !fam.liveKnown {
		// Live memory (RAM) is model-specific and not derivable from the Wintex config layout, so
		// drop it rather than point the reader at the wrong addresses. The dashboard's live status
		// (keypad lights, timer state, wired-device and wireless diagnostics) just goes quiet;
		// callers already treat a zero address or empty table as "not known".
		m.Display, m.KeypadLEDs, m.TimerControl = 0, 0, 0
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

func remapRanges(rs [][2]int, fam layout) [][2]int {
	if rs == nil {
		return nil
	}
	out := make([][2]int, len(rs))
	for i, r := range rs {
		out[i] = [2]int{fam.addr(r[0]), fam.addr(r[1])}
	}
	return out
}

// The Premier Elite models derived from the Elite 64 map. Capacities are from INS176-15
// (docs/roadmap.md, 22). PE24 and PE48 share the 64's 32 KB layout exactly (docs/memory-map.md,
// "Wintex defaults"). PE88 grows to 64 KB (family64k); its addresses are derived from the Wintex V6
// .def images and flagged unverified until checked on a real panel. PE168 and PE640 still need
// their own derivation (see family64k).
func init() {
	register(derive(Elite64, "Elite 24", "V6.06.02", Caps{Zones: 24, Areas: 2, Suites: 2, Users: 25, Keypads: 4, Expanders: 2}, sameFamily))
	register(derive(Elite64, "Elite 48", "V6.06.02", Caps{Zones: 48, Areas: 4, Suites: 4, Users: 50, Keypads: 4, Expanders: 4}, sameFamily))
	register(derive(Elite64, "Elite 88", "V6.06.02", Caps{Zones: 88, Areas: 8, Suites: 8, Users: 100, Keypads: 8, Expanders: 8}, family64k))
}
