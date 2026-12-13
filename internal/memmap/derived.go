package memmap

import "slices"

// Caps is a model's item capacities, from the Premier Elite Series installation manual (INS176-15,
// System Overview). Only the counts that differ between models in a layout family are listed; the
// rest (holiday dates, control timers, ARCs, wireless slots, singletons) follow the base map. A
// zero leaves the base map's count unchanged.
type Caps struct {
	Zones, Areas, Suites, Users, Keypads, Expanders int
}

// derive builds a map for a panel whose config layout matches a verified base map byte for byte but
// which hasn't been checked on a real panel of this model. It is for models in the same layout
// family as the base: Wintex's defaults put every known field at the same address (verified for the
// 32 KB family, PE24/PE48/PE64, in docs/memory-map.md). It clones the base, renames it, applies the
// model's capacities, and downgrades each verified field to Derived — still writable, so the
// community can test on their own panels, but flagged in the schema as unverified. Fields the base
// already leaves Inferred (read-only, uncertain even there) stay Inferred.
//
// Field option lists sized to the base model's area count (an area-selection bitmask, say) are left
// as they are, so a smaller model may show a few areas it doesn't have; the resource counts, which
// drive how many items the dashboard lists, are corrected.
func derive(base *Map, model, firmware string, c Caps) *Map {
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
			if r.Fields[j].Status == Verified {
				r.Fields[j].Status = Derived
			}
		}
		if n, ok := counts[r.Key]; ok && n > 0 {
			r.Count = n
		}
		m.Resources[i] = r
	}
	return &m
}

// The Premier Elite models that share the Elite 64's 32 KB config layout exactly: PE24 and PE48.
// Verified against the Wintex V6 defaults (docs/memory-map.md, "Wintex defaults") — every anchored
// field is at the same address as the Elite 64. Capacities are from INS176-15 (docs/roadmap.md, 22):
// the 24 has 2 areas / 2 suites / 25 users / 2 expanders; the 48 matches the 64 but for its zones
// and 4 expanders. The larger models (PE88/PE168 grow to 64 KB, PE640 to 256 KB) move tables and
// need their own address derivation, still to do.
func init() {
	register(derive(Elite64, "Elite 24", "V6.06.02", Caps{Zones: 24, Areas: 2, Suites: 2, Users: 25, Keypads: 4, Expanders: 2}))
	register(derive(Elite64, "Elite 48", "V6.06.02", Caps{Zones: 48, Areas: 4, Suites: 4, Users: 50, Keypads: 4, Expanders: 4}))
}
