package memmap_test

import (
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
	bDev, _ := bz.Field("device_mode")
	dDev, _ := dz.Field("device_mode")
	if bDev.Status != memmap.Inferred {
		t.Fatalf("precondition: Elite 64 device_mode should be inferred, got %q", bDev.Status)
	}
	if dDev.Status != memmap.Inferred {
		t.Errorf("derived device_mode status = %q, want inferred", dDev.Status)
	}
	if dDev.Writable() {
		t.Error("an inferred field should stay read-only on a derived map")
	}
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
