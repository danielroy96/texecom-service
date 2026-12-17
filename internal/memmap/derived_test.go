package memmap_test

import (
	"fmt"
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
		{"Elite 12", 12, 2, 2, 8, 2, 1}, // Wintex's capacities (panel type 0x12)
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
		{"Elite 12", "zones.areas", 0x060, 1}, {"Elite 12", "zones.name", 0x5400, 32},

		// From the firmware (2026-12-17): the PC output texts and the zone types' report codes.
		{"Elite 12", "messages.pc_output_1", 0x120, 0}, {"Elite 48", "messages.pc_output_4", 0x150, 0},
		{"Elite 88", "messages.pc_output_1", 0x3F0, 0}, {"Elite 168", "messages.pc_output_4", 0x420, 0},
		{"Elite 640", "messages.pc_output_1", 0x9DC2, 0},
		{"Elite 24", "zone_reports.sia_alarm", 0x1C20, 2}, {"Elite 168", "zone_reports.contact_id", 0x1B80, 1},
		{"Elite 640", "zone_reports.contact_id", 0xAB35, 1}, {"Elite 640", "zone_reports.contact_id_bypass", 0xABB5, 1},
		{"Elite 640", "zone_reports.sia_alarm", 0xABCD, 2}, {"Elite 640", "zone_reports.sia_unbypass", 0xACCA, 2},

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
	}{{"Elite 12", 0x8000}, {"Elite 24", 0x8000}, {"Elite 48", 0x8000}, {"Elite 88", 0x10000}, {"Elite 168", 0x10000}, {"Elite 640", 0x40000}} {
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
		// The logs (and the 168's area bytes) are config memory too.
		{
			ranges := map[string][2]int{}
			for _, l := range m.Logs {
				ranges["log."+l.Key] = [2]int{l.Base, l.Base + l.Entries*l.RecordSize}
				if l.HighAreas != 0 {
					ranges["log."+l.Key+".areas"] = [2]int{l.HighAreas, l.HighAreas + l.Entries}
				}
			}
			for i, v := range m.Volatile {
				ranges[fmt.Sprintf("volatile.%d", i)] = v
			}
			for k, rg := range ranges {
				if rg[1] > tc.size {
					t.Errorf("%s %s ends at %#x, past the %#x-byte config memory", tc.model, k, rg[1], tc.size)
				}
				for b := rg[0]; b < rg[1]; b++ {
					owner[b] = append(owner[b], k)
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

// itemAddr is where item i of field key ("resource.field") is on model.
func itemAddr(t *testing.T, model, key string, i int) int {
	t.Helper()
	m, q := memmap.Resolve(model, "V6.06.02")
	if q != memmap.MatchExact {
		t.Fatalf("%s should resolve exact, got %v", model, q)
	}
	res, k, _ := strings.Cut(key, ".")
	r, _ := m.Resource(res)
	f, ok := r.Field(k)
	if !ok {
		t.Fatalf("%s has no %s", model, key)
	}
	return f.Addr(i)
}

// TestDerivedFirmwareAddrs checks the placements the models' firmware settled (V6.06.03, read
// 2026-12-17; docs/memory-map.md, "Other models"), item by item.
func TestDerivedFirmwareAddrs(t *testing.T) {
	for _, tc := range []struct {
		model, field string
		item, addr   int
	}{
		// Custom outputs 3 and 4 (items 78-93): at the Elite 64's 0x0B40 on the 32 KB models, at
		// 0x37B0 on the 88 and 168, attributes too. Output 77 stays put.
		{"Elite 48", "outputs.function", 78, 0x0B40}, {"Elite 12", "outputs.attributes", 86, 0x0B88},
		{"Elite 88", "outputs.function", 78, 0x37B0}, {"Elite 88", "outputs.group", 78, 0x37B1},
		{"Elite 88", "outputs.function", 86, 0x37D0}, {"Elite 88", "outputs.attributes", 78, 0x37F0},
		{"Elite 168", "outputs.attributes", 86, 0x37F8}, {"Elite 168", "outputs.function", 93, 0x37EC},
		{"Elite 168", "outputs.function", 77, itemAddr(t, "Elite 64", "outputs.function", 77)},

		// Event report codes: the first 103 events as on the Elite 64, the last 14 moved.
		{"Elite 24", "event_reports.contact_id", 102, 0x1BFC}, {"Elite 24", "event_reports.contact_id", 103, 0x6149},
		{"Elite 12", "event_reports.sia_alarm", 103, 0x617B}, {"Elite 48", "event_reports.sia_restore", 116, 0x6196},
		{"Elite 88", "event_reports.contact_id", 103, 0x5D1D}, {"Elite 168", "event_reports.sia_alarm", 103, 0x5D4F},
		{"Elite 640", "event_reports.contact_id", 0, 0xAB4B}, {"Elite 640", "event_reports.sia_alarm", 102, 0xACC5},
		{"Elite 640", "event_reports.contact_id", 103, 0xE30E}, {"Elite 640", "event_reports.sia_restore", 116, 0xE35B},
	} {
		if got := itemAddr(t, tc.model, tc.field, tc.item); got != tc.addr {
			t.Errorf("%s %s item %d at %#x, want %#x", tc.model, tc.field, tc.item, got, tc.addr)
		}
	}

	// The fields Wintex disagreed with itself about are settled by the firmware: placed and
	// writable (derived) on every model.
	for _, model := range []string{"Elite 12", "Elite 24", "Elite 48", "Elite 88", "Elite 168", "Elite 640"} {
		m, _ := memmap.Resolve(model, "V6.06.02")
		for _, key := range []string{
			"suites.name", "arcs.client_id", "system_config.open_zones", "system_config.remote_arming",
			"system_config.battery_replacement", "system_options.speaker_tones", "messages.custom_output_1",
			"arcs.reporting_9_16", "arcs.restoring_9_16", "messages.pc_output_1", "event_reports.contact_id",
		} {
			res, k, _ := strings.Cut(key, ".")
			r, _ := m.Resource(res)
			if f, ok := r.Field(k); !ok || f.Status != memmap.Derived {
				t.Errorf("%s %s: present %v, status %q; want derived", model, key, ok, f.Status)
			}
		}
	}
}

// TestDerivedLiveAndLogs checks each model's live memory and logs, from its firmware: the Elite
// 64's RAM addresses must never be used on another model (a timer write there would land in the
// wrong RAM).
func TestDerivedLiveAndLogs(t *testing.T) {
	for _, tc := range []struct {
		model                       string
		display, timers, testsRun   int
		systemBase, systemN, alarmN int
	}{
		{"Elite 12", 0x0B64, 0x308F, 0x3039, 0x2000, 250, 20},
		{"Elite 24", 0x0B7C, 0x3338, 0x32DF, 0x2000, 500, 20},
		{"Elite 48", 0x0BEA, 0x3645, 0x35EF, 0x2000, 500, 20},
		{"Elite 88", 0x0CDE, 0x3DA8, 0x3D47, 0x8000, 1000, 32},
		{"Elite 168", 0x0EA6, 0x47E2, 0x4784, 0x8000, 2000, 32},
	} {
		m, _ := memmap.Resolve(tc.model, "V6.06.02")
		if m.Display != tc.display || m.KeypadLEDs != tc.display+0x21 || m.TimerControl != tc.timers {
			t.Errorf("%s display %#x, lights %#x, timers %#x; want %#x, %#x, %#x", tc.model,
				m.Display, m.KeypadLEDs, m.TimerControl, tc.display, tc.display+0x21, tc.timers)
		}
		if m.PanelTests == nil || m.PanelTests.Running != tc.testsRun || m.PanelTests.Volume != tc.testsRun+0x10 {
			t.Errorf("%s panel tests %+v, want running %#x", tc.model, m.PanelTests, tc.testsRun)
		}
		if m.Network.Base != 0 || m.Ricochet.Slots != 0 || m.WiredKeypads != nil {
			t.Errorf("%s keeps live memory its firmware didn't settle", tc.model)
		}
		sys, _ := m.Log("system")
		alarm, _ := m.Log("alarm")
		if sys.Base != tc.systemBase || sys.Entries != tc.systemN || alarm.Entries != tc.alarmN || sys.Pointer != 0x1FFE {
			t.Errorf("%s system log %#x x %d, alarm log x %d; want %#x x %d, x %d", tc.model,
				sys.Base, sys.Entries, alarm.Entries, tc.systemBase, tc.systemN, tc.alarmN)
		}
	}
	m640, _ := memmap.Resolve("Elite 640", "V6.06.02")
	if m640.TimerControl != 0 || m640.Display != 0 || m640.PanelTests != nil {
		t.Error("the Elite 640's live memory isn't known: it should be dropped")
	}
	for _, want := range []memmap.Log{
		{Key: "system", Pointer: 0xEFFE, Base: 0x20000, Entries: 5000},
		{Key: "mandatory", Pointer: 0xE98E, Base: 0x33A80, Entries: 500},
		{Key: "alarm", Pointer: 0xEFDC, PointerSize: 1, Base: 0x33880, Entries: 32},
	} {
		l, _ := m640.Log(want.Key)
		if l.Pointer != want.Pointer || l.PointerLen() != want.PointerLen() || l.Base != want.Base ||
			l.Entries != want.Entries || l.RecordSize != 16 || l.Connect != (want.Key == "system") {
			t.Errorf("Elite 640 %s log %+v", want.Key, l)
		}
	}
	m168, _ := memmap.Resolve("Elite 168", "V6.06.02")
	if l, _ := m168.Log("system"); l.HighAreas != 0xBE80 {
		t.Errorf("Elite 168 system log's area bytes at %#x, want 0xBE80", l.HighAreas)
	}
}

// TestTypedCodesProtected checks every model hides the code-entry slots of each keypad session
// and of the wired keypads' block (memmap.codeSlots), and that none of them overlaps live memory
// the service reads on purpose.
func TestTypedCodesProtected(t *testing.T) {
	for _, tc := range []struct {
		model       string
		first, step int
		slots       int
	}{
		{"Elite 64", 0x0C9F, 0x82, 5}, {"Elite 12", 0x0BF9, 0x82, 3}, {"Elite 24", 0x0C11, 0x82, 5},
		{"Elite 48", 0x0C7F, 0x82, 5}, {"Elite 88", 0x0D73, 0x82, 9}, {"Elite 168", 0x0F7D, 0x82, 9},
		{"Elite 640", 0x249D, 0xA0, 9},
	} {
		m, q := memmap.Resolve(tc.model, "V6.06.02")
		if q != memmap.MatchExact {
			t.Fatalf("%s: %v", tc.model, q)
		}
		if len(m.LiveProtected) != tc.slots {
			t.Errorf("%s: %d protected ranges, want %d", tc.model, len(m.LiveProtected), tc.slots)
			continue
		}
		for i, r := range m.LiveProtected {
			if want := tc.first + i*tc.step; r != [2]int{want, want + 8} {
				t.Errorf("%s slot %d: %#x-%#x, want %#x", tc.model, i, r[0], r[1], want)
			}
			reads := [][2]int{{m.Display, m.Display + 32}, {m.KeypadLEDs, m.KeypadLEDs + 1}, {m.TimerControl, m.TimerControl + 1}}
			for _, w := range m.WiredKeypads {
				reads = append(reads, [2]int{w, w + 32})
			}
			for _, rd := range reads {
				if rd[0] != 0 && rd[0] < r[1] && rd[1] > r[0] {
					t.Errorf("%s: live read %#x-%#x overlaps typed-code slot %#x", tc.model, rd[0], rd[1], r[0])
				}
			}
		}
	}
	// The Elite 64's wired keypad: its screen at 0x0EAF follows its code-entry bytes.
	if m := memmap.Elite64; m.WiredKeypads[0] != m.LiveProtected[4][1] {
		t.Errorf("Elite 64 wired keypad screen %#x, slots end %#x", m.WiredKeypads[0], m.LiveProtected[4][1])
	}
}
