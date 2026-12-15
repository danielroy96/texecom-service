package memmap_test

import (
	"strings"
	"testing"

	"github.com/danielroy96/texecom-service/internal/memmap"
)

func TestDerivedModelsResolve(t *testing.T) {
	// Capacities from INS176-15 (System Overview). Elite 24: 2 areas, 2 suites, 25 users, 2
	// expanders. Elite 48: 4 areas, 4 suites, 50 users, 4 expanders. Keypads: 4 on both.
	for _, tc := range []struct {
		model                                           string
		zones, areas, suites, users, keypads, expanders int
	}{
		{"Elite 24", 24, 2, 2, 25, 4, 2},
		{"Elite 48", 48, 4, 4, 50, 4, 4},
		{"Elite 88", 88, 8, 8, 100, 8, 8},
		{"Elite 168", 168, 16, 16, 200, 16, 16},
		{"Elite 640", 640, 64, 16, 1000, 64, 64},
	} {
		m, q := memmap.Resolve(tc.model, "V6.06.02LS1")
		if q != memmap.MatchExact || m == nil {
			t.Fatalf("%s should resolve to a map (exact), got %v %v", tc.model, m, q)
		}
		if m.Panel != tc.model {
			t.Errorf("%s map Panel = %q", tc.model, m.Panel)
		}
		for _, want := range []struct {
			key   string
			count int
		}{
			{"zones", tc.zones}, {"areas", tc.areas}, {"suites", tc.suites},
			{"users", tc.users}, {"keypads", tc.keypads}, {"expanders", tc.expanders},
		} {
			r, ok := m.Resource(want.key)
			if !ok {
				t.Errorf("%s has no %s resource", tc.model, want.key)
				continue
			}
			if r.Count != want.count {
				t.Errorf("%s %s.Count = %d, want %d", tc.model, want.key, r.Count, want.count)
			}
		}
	}
}

func TestDerivedFieldStatus(t *testing.T) {
	m, _ := memmap.Resolve("Elite 24", "V6.06.02")
	base := memmap.Elite64

	// A field verified on the Elite 64 becomes derived (and writable) on the derived map; the base
	// map is untouched.
	bz, _ := base.Resource("zones")
	dz, _ := m.Resource("zones")
	bName, _ := bz.Field("name")
	dName, _ := dz.Field("name")
	if bName.Status != memmap.Verified {
		t.Fatalf("precondition: Elite 64 zone name should be verified, got %q", bName.Status)
	}
	if dName.Status != memmap.Derived {
		t.Errorf("derived zone name status = %q, want derived", dName.Status)
	}
	if !dName.Writable() {
		t.Error("a derived field should be writable so the model can be tested")
	}

	// A field inferred on the Elite 64 stays inferred (read-only) on the derived map.
	bw, _ := base.Resource("wireless")
	dw, _ := m.Resource("wireless")
	bDev, _ := bw.Field("device_type")
	dDev, _ := dw.Field("device_type")
	if bDev.Status != memmap.Inferred {
		t.Fatalf("precondition: Elite 64 device_type should be inferred, got %q", bDev.Status)
	}
	if dDev.Status != memmap.Inferred {
		t.Errorf("derived device_type status = %q, want inferred", dDev.Status)
	}
	if dDev.Writable() {
		t.Error("an inferred field should stay read-only on a derived map")
	}
}

func TestDerivedLayouts(t *testing.T) {
	// Addresses from Wintex's per-model address setup (see layout in derived.go): the 32 KB models
	// have 48-slot zone tables, the 64 KB ones 168-slot tables and the user tables rebuilt from
	// 0x4000 (the Wintex V6 defaults put the engineer and master codes at 0x4640 on both).
	for _, tc := range []struct {
		model, field string
		base, stride int
	}{
		{"Elite 24", "zones.type", 0x000, 1}, {"Elite 24", "zones.chime", 0x030, 1},
		{"Elite 24", "zones.areas", 0x060, 1}, {"Elite 24", "zones.wiring", 0x090, 1},
		{"Elite 24", "zones.attributes_1", 0x0C0, 2}, {"Elite 24", "zones.group", 0x708, 1},
		{"Elite 24", "zones.name", 0x5400, 32}, {"Elite 24", "users.code", 0x4190, 3},
		{"Elite 48", "zones.areas", 0x060, 1}, {"Elite 48", "users.config", 0x43B6, 1},

		{"Elite 88", "zones.chime", 0x0A8, 1}, {"Elite 88", "zones.areas", 0x150, 1},
		{"Elite 88", "zones.wiring", 0x1F8, 1}, {"Elite 88", "zones.attributes_2", 0x2A1, 2},
		{"Elite 88", "zones.group", 0xA00, 1}, {"Elite 88", "zones.name", 0x2000, 32},
		{"Elite 88", "users.name", 0x4000, 8}, {"Elite 88", "users.code", 0x4640, 3},
		{"Elite 88", "users.areas", 0x4960, 2}, {"Elite 88", "users.config", 0x4C80, 1},
		{"Elite 88", "users.tag", 0x4FA0, 4}, {"Elite 88", "users.doors", 0x18B0, 2},
		{"Elite 88", "wireless.device_id", 0xC650, 3},

		{"Elite 168", "zones.areas", 0x150, 2}, {"Elite 168", "zones.wiring", 0x540, 1},
		{"Elite 168", "zones.attributes_1", 0x2A0, 2}, {"Elite 168", "users.code", 0x4640, 3},
		{"Elite 168", "users.options_1", 0x4AF0, 2}, {"Elite 168", "users.time_lock", 0x4D48, 1},
		{"Elite 168", "users.doors", 0x4E10, 2},

		// The Elite 640: the 168's tables moved by Wintex's relocation records and grown to 640
		// zones, 64 areas (8-byte area masks) and 1,000 users.
		{"Elite 640", "zones.type", 0x0000, 1}, {"Elite 640", "zones.chime", 0x0280, 1},
		{"Elite 640", "zones.areas", 0x0500, 8}, {"Elite 640", "zones.attributes_1", 0x1900, 2},
		{"Elite 640", "zones.wiring", 0x1E00, 1}, {"Elite 640", "zones.name", 0x2080, 32},
		{"Elite 640", "zones.group", 0x10000, 1},
		{"Elite 640", "areas.exit_time", 0x7080, 2}, {"Elite 640", "areas.name", 0xA211, 16},
		{"Elite 640", "users.name", 0x130C8, 8}, {"Elite 640", "users.code", 0x15008, 3},
		{"Elite 640", "users.areas", 0x15C20, 8}, {"Elite 640", "users.config", 0x18330, 1},
		{"Elite 640", "keypads.areas", 0x7ED0, 8}, {"Elite 640", "wireless.device_id", 0xCD86, 3},
	} {
		m, q := memmap.Resolve(tc.model, "V6.06.02")
		if q != memmap.MatchExact {
			t.Fatalf("%s should resolve exact, got %v", tc.model, q)
		}
		res, key, _ := strings.Cut(tc.field, ".")
		r, _ := m.Resource(res)
		f, ok := r.Field(key)
		if !ok {
			t.Errorf("%s has no %s", tc.model, tc.field)
			continue
		}
		if f.Base != tc.base || f.Stride != tc.stride {
			t.Errorf("%s %s at %#x stride %d, want %#x stride %d", tc.model, tc.field, f.Base, f.Stride, tc.base, tc.stride)
		}
	}

	// The 640 has no output, door-access or keypad zone fields (no derivable address), and its
	// 64 areas fill 8-byte area masks.
	m640, _ := memmap.Resolve("Elite 640", "V6.06.02")
	if _, ok := m640.Resource("outputs"); ok {
		t.Error("Elite 640 should have no outputs resource")
	}
	kp, _ := m640.Resource("keypads")
	if _, ok := kp.Field("zone_1"); ok {
		t.Error("Elite 640 keypads.zone_1 should be dropped")
	}
	z640, _ := m640.Resource("zones")
	if za, _ := z640.Field("areas"); len(za.Options) != 64 {
		t.Errorf("Elite 640 zone areas options = %d, want 64", len(za.Options))
	}

	// The 168's 16 areas need two-byte zone area masks.
	m, _ := memmap.Resolve("Elite 168", "V6.06.02")
	zones, _ := m.Resource("zones")
	if za, _ := zones.Field("areas"); za.Size != 2 || len(za.Options) != 16 {
		t.Errorf("Elite 168 zone areas: %d bytes, %d options; want 2 bytes, 16 options", za.Size, len(za.Options))
	}
}

// TestDerivedFieldsDontCollide checks every derived map's fields against each other and the
// panel's memory: no two fields share a byte unless they share it on the Elite 64 too (bit fields
// in one byte), none reaches past the model's config memory, and none is in a secret range.
func TestDerivedFieldsDontCollide(t *testing.T) {
	for _, tc := range []struct {
		model string
		size  int
	}{{"Elite 24", 0x8000}, {"Elite 48", 0x8000}, {"Elite 88", 0x10000}, {"Elite 168", 0x10000}, {"Elite 640", 0x40000}} {
		m, _ := memmap.Resolve(tc.model, "V6.06.02")
		if m.ConfigBytes() != tc.size {
			t.Errorf("%s ConfigBytes = %#x, want %#x", tc.model, m.ConfigBytes(), tc.size)
		}
		owner := map[int][]string{}
		for _, r := range m.Resources {
			for _, f := range r.Fields {
				if !f.Stored() || f.Size == 0 {
					continue
				}
				for i := range r.Count {
					for b := f.Addr(i); b < f.Addr(i)+f.Size; b++ {
						if b >= tc.size {
							t.Errorf("%s %s.%s item %d at %#x is past the %#x-byte config memory", tc.model, r.Key, f.Key, i, b, tc.size)
						}
						for _, p := range m.Protected {
							if b >= p[0] && b < p[1] && f.Kind != memmap.Secret {
								t.Errorf("%s %s.%s item %d at %#x is in protected range %#x-%#x", tc.model, r.Key, f.Key, i, b, p[0], p[1])
							}
						}
						owner[b] = append(owner[b], r.Key+"."+f.Key)
					}
				}
			}
		}
		shared := sharedOnBase(t)
		reported := map[[2]string]bool{}
		for b, keys := range owner {
			for i := range keys {
				for j := i + 1; j < len(keys); j++ {
					a, c := keys[i], keys[j]
					if a == c || shared[[2]string{a, c}] || shared[[2]string{c, a}] || reported[[2]string{a, c}] {
						continue
					}
					reported[[2]string{a, c}] = true
					t.Errorf("%s: %s and %s both cover %#x", tc.model, a, c, b)
				}
			}
		}
	}
}

// sharedOnBase lists the pairs of Elite 64 fields that share a byte there.
func sharedOnBase(t *testing.T) map[[2]string]bool {
	t.Helper()
	owner := map[int][]string{}
	for _, r := range memmap.Elite64.Resources {
		for _, f := range r.Fields {
			if !f.Stored() || f.Size == 0 {
				continue
			}
			for i := range r.Count {
				for b := f.Addr(i); b < f.Addr(i)+f.Size; b++ {
					owner[b] = append(owner[b], r.Key+"."+f.Key)
				}
			}
		}
	}
	out := map[[2]string]bool{}
	for _, keys := range owner {
		for _, a := range keys {
			for _, c := range keys {
				out[[2]string{a, c}] = true
			}
		}
	}
	return out
}

func TestDeriveDoesNotMutateBase(t *testing.T) {
	_, _ = memmap.Resolve("Elite 24", "V6.06.02")
	bz, _ := memmap.Elite64.Resource("zones")
	if bz.Count != 64 {
		t.Errorf("Elite 64 zones.Count = %d, want 64 (base must not be mutated)", bz.Count)
	}
	name, _ := bz.Field("name")
	if name.Status != memmap.Verified {
		t.Errorf("Elite 64 zone name status = %q, want verified (base must not be mutated)", name.Status)
	}
}
