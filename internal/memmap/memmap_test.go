package memmap_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/memmap"
)

func field(t *testing.T, res, key string) (memmap.Resource, memmap.Field) {
	t.Helper()
	r, ok := memmap.Elite64.Resource(res)
	if !ok {
		t.Fatalf("no resource %s", res)
	}
	f, ok := r.Field(key)
	if !ok {
		t.Fatalf("no field %s.%s", res, key)
	}
	return r, f
}

func decode(t *testing.T, mem []byte, res, key string, number int) any {
	r, f := field(t, res, key)
	i, ok := r.Index(number)
	if !ok {
		t.Fatalf("%s %d out of range", res, number)
	}
	return f.Decode(mem[f.Addr(i) : f.Addr(i)+f.Size])
}

func TestOutputSummaryMatchesPicker(t *testing.T) {
	_, fn := field(t, "outputs", "function")
	for _, tc := range []struct {
		group       byte
		key, prefix string
	}{
		{3, "zone_group", ""},
		{5, "timer", ""},
		{6, "pc_output", ""},
		{7, "door", "Door control: "},
	} {
		_, picker := field(t, "outputs", tc.key)
		for _, choice := range picker.Options {
			got := fn.Decode([]byte{byte(choice.Value), tc.group})
			if want := tc.prefix + choice.Label; got != want {
				t.Errorf("%s %d: got %v, want %s", tc.key, choice.Value, got, want)
			}
		}
	}
	for group, want := range map[byte]string{3: "Zone: Type 255", 7: "Door control: Type 255"} {
		if got := fn.Decode([]byte{255, group}); got != want {
			t.Errorf("group %d: got %v, want %s", group, got, want)
		}
	}
}

func TestDecodeFixture(t *testing.T) {
	mem := fakepanel.Fixture("udl123")
	for _, tc := range []struct {
		res, key string
		number   int
		want     any
	}{
		{"zones", "name", 9, "Front Door"},
		{"zones", "type", 9, 1},
		{"zones", "type", 10, 3},
		{"zones", "type", 1, 0},
		{"zones", "device_mode", 9, 0}, // always awake: a contact
		{"zones", "wireless", 9, true},
		{"zones", "device_mode", 10, 2}, // auto: a motion sensor
		{"zones", "wireless", 1, false},
		{"zones", "wiring", 1, 2},   // double pole / EOL, the default
		{"keypads", "volume", 1, 4}, // stored 3, shown 4
		{"users", "name", 2, "Alex"},
		{"users", "code", 2, "2468"},
		{"users", "code", 3, ""},
		{"areas", "exit_time", 1, 30},
		{"areas", "entry_time", 1, 45},
		{"messages", "part_arm_1", 1, "Evening Arm"},
		{"messages", "banner", 1, "Fake Panel"},
		// From the real panel's tables (fakepanel/regions.go).
		{"areas", "arming_mode", 1, 0},    // Entry/Exit, as the keypad shows it
		{"areas", "bell_duration", 1, 10}, // area A's own, with area bell time on
		{"areas", "bell_duration", 2, 15},
		{"areas", "entry_2_time", 1, 45},
		{"areas", "second_entry_time", 1, 30},
		{"areas", "bell_delay", 1, 0},
		{"areas", "comms_delay", 1, 0},
		{"areas", "part_bell_delay", 1, 0},
		{"areas", "part_bell_delay", 4, 0},
		{"keypads", "zone_1", 1, 0},
		{"expanders", "volume", 1, 4},
		{"expanders", "aux_input", 1, 0},
		{"system_timers", "soak_test", 1, 14},
		{"system_timers", "keypad_lockout", 1, 90},
		{"system_timers", "supervision", 1, 120},
		{"system_config", "bell_type", 1, 0},   // SAB
		{"system_config", "summer_time", 1, 0}, // automatic
		{"system_config", "bell_timers", 1, 1}, // area bell time
		{"system_config", "nvm", 1, 0},         // unlocked
		{"system_config", "grade", 1, 0},       // grade 2
		{"system_options", "clock_adjust", 1, 0},
		{"users", "tag", 2, "A1B2C3D4"},
		{"users", "tag", 1, ""},
		{"users", "keyfob", 3, "F0B1F0B2"},
		{"users", "keyfob", 2, ""},
		{"wireless", "device_id", 1, "200001"},
		{"wireless", "device_id", 5, ""},
		{"wireless", "device_type", 1, 2}, // contact
		{"wireless", "device_type", 2, 1}, // PIR
		{"outputs", "function", 1, "Area: Bell SAB"},
		{"outputs", "function", 4, "System: Mains Power Off"}, // digi output 2
		{"outputs", "function", 15, "Area: Fire Alarm"},       // com channel 1
		{"comms", "sms_centre_1", 1, "07700900123"},
	} {
		if got := decode(t, mem, tc.res, tc.key, tc.number); !memmap.Equal(got, tc.want) {
			t.Errorf("%s %d %s: got %v, want %v", tc.res, tc.number, tc.key, got, tc.want)
		}
	}
	if got := decode(t, mem, "zones", "areas", 9).([]int); len(got) != 1 || got[0] != 1 {
		t.Errorf("zone 9 areas: %v", got)
	}
	if got := decode(t, mem, "zones", "attributes_1", 10).([]int); len(got) != 1 || got[0] != 1 {
		t.Errorf("zone 10 attributes: %v, want [1] (omittable)", got)
	}
	if got := decode(t, mem, "zones", "attributes_1", 9).([]int); len(got) != 0 {
		t.Errorf("zone 9 attributes: %v, want none", got)
	}
	if got := decode(t, mem, "zones", "attributes_2", 10).([]int); len(got) != 1 || got[0] != 6 {
		t.Errorf("zone 10 attributes 2: %v, want [6] (auto re-arm, bit 5)", got)
	}
}

func TestAreaOptionsAndTones(t *testing.T) {
	mem := fakepanel.Fixture("udl123")
	for key, want := range map[string][]int{"remote_arm": {1, 2, 3, 4}, "panel_tamper": {1}, "auto_arm": {}, "part_arm_enabled": {1, 2, 3, 4}} {
		if got := decode(t, mem, "area_options", key, 1); !memmap.Equal(got, want) {
			t.Errorf("area option %s: %v, want %v", key, got, want)
		}
	}
	for _, c := range []struct{ res, key string }{{"system_options", "speaker_tones"}, {"expanders", "sounder"}} {
		if got := decode(t, mem, c.res, c.key, 1).([]int); len(got) != 7 {
			t.Errorf("%s.%s: %v, want every tone", c.res, c.key, got)
		}
	}
}

func TestUserTypes(t *testing.T) {
	mem := fakepanel.Fixture("udl123")
	r, _ := memmap.Elite64.Resource("users")
	typ, _ := r.Field("type")
	for number, want := range map[int]string{0: "Engineer", 1: "Master", 2: "Manager", 3: "Manager", 4: "Standard"} {
		values := map[string]any{}
		for _, f := range r.Fields {
			if f.Stored() {
				values[f.Key] = f.Decode(mem[f.Addr(number) : f.Addr(number)+f.Size])
			}
		}
		if got := typ.Derive(values); got != want {
			t.Errorf("user %d: %v, want %s", number, got, want)
		}
	}
}

func TestNothingNewIsWritable(t *testing.T) {
	for _, r := range memmap.Elite64.Resources {
		for _, f := range r.Fields {
			if f.Writable() && (f.DecodeFn != nil || f.Derive != nil || f.Status != memmap.Verified) {
				t.Errorf("%s.%s is writable", r.Key, f.Key)
			}
		}
	}
}

func TestFieldsDontOverlapSecrets(t *testing.T) {
	secrets := memmap.Elite64.SecretRanges()
	for _, r := range memmap.Elite64.Resources {
		for _, f := range r.Fields {
			if f.Kind == memmap.Secret || !f.Stored() {
				continue
			}
			for i := range r.Count {
				for _, s := range secrets {
					if f.Addr(i) < s[1] && s[0] < f.Addr(i)+f.Size {
						t.Errorf("%s.%s item %d overlaps secret %x", r.Key, f.Key, i, s)
					}
				}
			}
		}
	}
}

func TestEncodeKeepsOtherBits(t *testing.T) {
	_, wiring := field(t, "zones", "wiring")
	_, wireless := field(t, "zones", "wireless")
	if wiring.When == nil || wiring.When.Field != "wireless" || wiring.When.Equals != false {
		t.Error("wiring only applies to wired zones")
	}
	b, err := wiring.Encode([]byte{0x80}, float64(2))
	if err != nil || b[0] != 0x82 {
		t.Fatalf("wiring: % x %v", b, err)
	}
	b, err = wireless.Encode(b, false)
	if err != nil || b[0] != 0x02 {
		t.Fatalf("wireless: % x %v", b, err)
	}
}

// The keypad's System Timers page on 2026-12-05: 38 timers in number order, each changed and read
// back at 0x1020 + 2n (0x1B50 + 2(n-32) from 32), with the units the screen showed.
func TestSystemTimersMatchTheKeypad(t *testing.T) {
	r, ok := memmap.Elite64.Resource("system_timers")
	if !ok {
		t.Fatal("no system_timers")
	}
	if len(r.Fields) != 38 {
		t.Errorf("%d system timers, the keypad shows 38", len(r.Fields))
	}
	units := map[string]string{"pulse_3": "min", "ats_fault": "min", "battery_test_time": "s", "service_interval": "weeks",
		"min_random": "s", "max_random": "s", "zone_response": "× 8 ms", "warning": "min", "fire_bell": "min",
		"poll_ip": "min", "confirmed_pa": "h", "activity": "h", "soak_test": "days", "seismic_1": "s"}
	skipped := map[string]bool{"ats_fault": true, "service_interval": true, "test_call": true, "poll_ip": true}
	for _, f := range r.Fields {
		var n int
		fmt.Sscanf(f.Ref, "System timers %d", &n)
		want := 0x1020 + 2*n
		if n >= 32 {
			want = 0x1B50 + 2*(n-32)
		}
		if f.Addr(0) != want {
			t.Errorf("%s (%02d) at %#x, want %#x", f.Key, n, f.Addr(0), want)
		}
		if u, ok := units[f.Key]; ok && f.Unit != u {
			t.Errorf("%s in %q, the keypad says %q", f.Key, f.Unit, u)
		}
		// The four not changed at the keypad are writable since 2026-12-13, behind a risk to confirm.
		if !f.Writable() || (f.Risk != "") != skipped[f.Key] {
			t.Errorf("%s writable %v, risk %q", f.Key, f.Writable(), f.Risk)
		}
	}
	mem := fakepanel.Fixture("udl123")
	for key, want := range map[string]int{"seismic_1": 120, "seismic_2": 180, "seismic_3": 60, "confirmed_pa": 8, "engineer_logoff": 60} {
		if got := decode(t, mem, "system_timers", key, 1); !memmap.Equal(got, want) {
			t.Errorf("%s: %v, want %d", key, got, want)
		}
	}
}

// Expander 1, the printer header and custom output text at the keypad on 2026-12-06; the output
// fields verified there too, and writable since 2026-12-13.
func TestExpandersTextAndOutputsMatchTheKeypad(t *testing.T) {
	for _, c := range []struct {
		res, key string
		addr     int
		writable bool
	}{
		{"expanders", "areas", 0x0F50, true},
		{"expanders", "name", 0x0E50, true},
		{"expanders", "volume", 0x0F90, true},
		{"expanders", "sounder", 0x0F80, true},
		{"expanders", "aux_input", 0x0F70, true}, // with a risk to confirm, since 2026-12-13
		{"messages", "printer_header", 0x11A0, true},
		{"messages", "custom_output_1", 0x1F80, true},
		{"messages", "custom_output_2", 0x1F90, true},
		{"outputs", "areas", 0x11B2, true},
		{"outputs", "attributes", 0x1470, true},
		{"outputs", "group", 0x11B1, true},
		{"outputs", "pc_output", 0x11B0, true},
	} {
		_, f := field(t, c.res, c.key)
		if f.Addr(0) != c.addr || f.Status != memmap.Verified || f.Writable() != c.writable {
			t.Errorf("%s.%s: %#x, %v, writable %v", c.res, c.key, f.Addr(0), f.Status, f.Writable())
		}
	}
}

// System Config and System Options at the keypad on 2026-12-05: which way round each option's two
// labels go (bit clear first), from the keypad's text in both states.
func TestSystemConfigMatchesTheKeypad(t *testing.T) {
	for key, want := range map[string][2]string{
		"clock":           {"12-hour", "24-hour"},                                  // "Clock is 12hour" / "Clock is 24hour"
		"engineer_access": {"Engineer code alone", "Needs a user to authorise it"}, // set: "User + Engineer"
		"bell_timers":     {"Area bell time", "Global bell time"},
		"text_entry":      {"Manual", "Predictive"},
		"en50131":         {"Disabled", "Enabled"},
		"arm_fail_bell":   {"No bell on arm fail", "Bell on arm fail"},
	} {
		_, f := field(t, "system_config", key)
		if f.Options[0].Label != want[0] || f.Options[1].Label != want[1] {
			t.Errorf("%s: %q / %q, want %q / %q", key, f.Options[0].Label, f.Options[1].Label, want[0], want[1])
		}
	}
	r, _ := memmap.Elite64.Resource("system_config")
	v, w := 0, 0
	for _, f := range r.Fields {
		if f.Status == memmap.Verified {
			v++
		}
		if f.Writable() {
			w++
		}
	}
	// All 59 read at the keypad and writable; the 30 not flipped there carry a risk to confirm.
	risky := 0
	for _, f := range r.Fields {
		if f.Risk != "" {
			risky++
		}
	}
	if v != 59 || w != 59 || risky != 30 {
		t.Errorf("%d system config options verified, %d writable and %d risky, want 59, 59 and 30", v, w, risky)
	}
	_, tones := field(t, "system_options", "speaker_tones")
	if tones.Addr(0) != 0x0C47 || !tones.Writable() {
		t.Errorf("speaker tones at %#x, writable %v", tones.Addr(0), tones.Writable())
	}
	for key, risky := range map[string]bool{"advisory_volume": false, "quick_count": false, "clock_adjust": true, "modem_level": true} {
		if _, f := field(t, "system_options", key); !f.Writable() || (f.Risk != "") != risky {
			t.Errorf("%s writable %v, risk %q", key, f.Writable(), f.Risk)
		}
	}
}

// System Outputs → Digi Channels on 2026-12-05: channel 1 (type, areas) wrote 0x1430/0x1432 and
// its attributes 0x1510; channel 9 wrote 0x5A02 and 0x5A20.
func TestDigiChannelsMatchTheKeypad(t *testing.T) {
	r, f := field(t, "outputs", "areas")
	_, attrs := field(t, "outputs", "attributes")
	_, fn := field(t, "outputs", "function")
	for _, c := range []struct {
		name               string
		fn, areas, attrsAt int
	}{
		{"Digi channel 1", 0x1430, 0x1432, 0x1510},
		{"Digi channel 8", 0x144C, 0x144E, 0x1517},
		{"Digi channel 9", 0x5A00, 0x5A02, 0x5A20},
		{"Digi channel 16", 0x5A1C, 0x5A1E, 0x5A27},
		{"Digi output 1", 0x11D0, 0x11D2, 0x1478},   // 2026-12-06
		{"Keypad output 1", 0x13F0, 0x13F2, 0x1500}, // 2026-12-06
		{"Panel output 1", 0x11B0, 0x11B2, 0x1470},  // read only: the pattern
	} {
		i := slices.Index(r.Names, c.name)
		if i < 0 {
			t.Fatalf("no %s in %v", c.name, r.Names)
		}
		if fn.Addr(i) != c.fn || f.Addr(i) != c.areas || attrs.Addr(i) != c.attrsAt {
			t.Errorf("%s: function %#x, areas %#x, attributes %#x", c.name, fn.Addr(i), f.Addr(i), attrs.Addr(i))
		}
	}
	mem := fakepanel.Fixture("udl123")
	for n, want := range map[int]string{15: "Area: Fire Alarm", 23: "Area: Tamper Alarm", 24: "System: Mains Power Off", 25: "Not used"} {
		if got := decode(t, mem, "outputs", "function", n); got != want {
			t.Errorf("output %d (%s): %v, want %s", n, r.Names[n-1], got, want)
		}
	}
}

// Area Options on 2026-12-05: area D toggled on 31 of the 40, each read back at 0x0DD8 + 2n.
func TestAreaOptionsMatchTheKeypad(t *testing.T) {
	r, ok := memmap.Elite64.Resource("area_options")
	if !ok {
		t.Fatal("no area_options")
	}
	held := map[string]bool{"remote_arm": true, "remote_disarm": true, "udl_keypad": true, "panel_tamper": true,
		"bell_tamper": true, "aux_tamper": true, "auto_arm": true, "auto_part_arm": true, "two_wire_smoke": true}
	verified := 0
	for _, f := range r.Fields {
		var n int
		fmt.Sscanf(f.Ref, "Area options %d", &n)
		if f.Addr(0) != 0x0DD8+2*n {
			t.Errorf("%s (%02d) at %#x", f.Key, n, f.Addr(0))
		}
		if !f.Writable() || (f.Risk != "") != held[f.Key] {
			t.Errorf("%s writable %v, risk %q", f.Key, f.Writable(), f.Risk)
		}
		if f.Status == memmap.Verified {
			verified++
		}
	}
	// All 40 read at the keypad; the 9 held ones are verified but read-only.
	if verified != 40 {
		t.Errorf("%d verified, want 40", verified)
	}
	// Area D alone is bit 3: "...D" was 0800 on the panel.
	_, f := field(t, "area_options", "part_arm_instant")
	if b, err := f.Encode(make([]byte, 2), []any{float64(4)}); err != nil || fmt.Sprintf("%x", b) != "0800" {
		t.Errorf("area D: %x %v", b, err)
	}
}

// Setup Users on user 5 (no code), 2026-12-05: area B on, Eng. Reset (options 1, 4), Door Strike
// (options 2, 5) and System tests (config 4). Verified; writable since 2026-12-06.
func TestUserFieldsMatchTheKeypad(t *testing.T) {
	for _, c := range []struct {
		key  string
		addr int
		val  []any
		want string
	}{
		{"areas", 0x42F8, []any{float64(1), float64(2)}, "0300"},
		{"options_1", 0x435C, []any{float64(1), float64(2), float64(3), float64(4), float64(8)}, "8f"},
		{"options_2", 0x435D, []any{float64(1), float64(5), float64(8)}, "91"},
		{"config", 0x43BB, []any{float64(1), float64(2), float64(4), float64(6)}, "2b"},
	} {
		r, f := field(t, "users", c.key)
		i, _ := r.Index(5)
		if f.Addr(i) != c.addr {
			t.Errorf("%s at %#x, want %#x", c.key, f.Addr(i), c.addr)
		}
		b, err := f.Encode(make([]byte, f.Size), c.val)
		if got := fmt.Sprintf("%x", b); err != nil || got != c.want {
			t.Errorf("%s = %v: %s %v, want %s", c.key, c.val, got, err, c.want)
		}
		if f.Status != memmap.Verified || !f.Writable() { // writable since 2026-12-06
			t.Errorf("%s: status %v, writable %v; want verified and writable", c.key, f.Status, f.Writable())
		}
	}
	// The type last chosen at the keypad: user 5's went 00 -> 03 when Standard was saved.
	r, f := field(t, "users", "type_chosen")
	if i, _ := r.Index(5); f.Addr(i) != 0x5AE9 || f.Writable() || f.Decode([]byte{3}) != 3 {
		t.Errorf("type_chosen: %#x, writable %v", f.Addr(i), f.Writable())
	}
}

// Keypad Setup on keypad 1, 2026-12-05: zone mapping Z1 063 and Z2 064 (saved together once Z2 is
// confirmed), and sounder options with tones 4 and 7 turned off.
func TestKeypadSetupMatchesTheKeypad(t *testing.T) {
	for _, c := range []struct {
		key  string
		addr int
		val  any
		want string
	}{
		{"zone_1", 0x0FC0, float64(63), "3f"},
		{"zone_2", 0x0FC1, float64(64), "40"},
		{"sounder", 0x1010, []any{float64(1), float64(2), float64(3), float64(5), float64(6), float64(8)}, "b7"},
	} {
		r, f := field(t, "keypads", c.key)
		i, _ := r.Index(1)
		if f.Addr(i) != c.addr {
			t.Errorf("%s at %#x, want %#x", c.key, f.Addr(i), c.addr)
		}
		b, err := f.Encode(make([]byte, f.Size), c.val)
		if got := fmt.Sprintf("%x", b); err != nil || got != c.want {
			t.Errorf("%s = %v: %s %v, want %s", c.key, c.val, got, err, c.want)
		}
		if !f.Writable() {
			t.Errorf("%s isn't writable", c.key)
		}
	}
}

// What the keypad wrote on the real panel on 2026-12-05 (docs/memory-map.md): each value typed in
// area A's engineer menu, and the bytes that changed.
func TestAreaTimersMatchTheKeypad(t *testing.T) {
	for _, c := range []struct {
		key  string
		addr int
		val  float64
		want string
	}{
		{"entry_2_time", 0x0C88, 47, "2f00"},
		{"second_entry_time", 0x0CA8, 33, "2100"},
		{"bell_delay", 0x0CC8, 3, "0300"},
		{"bell_duration", 0x0CE8, 13, "0d00"},
		{"comms_delay", 0x0D08, 5, "0500"},
		{"part_bell_delay", 0x1830, 300, "2c01"},
		{"arming_mode", 0x0D28, 2, "02"}, // Timed Exit
	} {
		r, f := field(t, "areas", c.key)
		i, _ := r.Index(1)
		if f.Addr(i) != c.addr {
			t.Errorf("%s at %#x, want %#x", c.key, f.Addr(i), c.addr)
		}
		b, err := f.Encode(make([]byte, f.Size), c.val)
		if got := fmt.Sprintf("%x", b); err != nil || got != c.want {
			t.Errorf("%s = %v: %s %v, want %s", c.key, c.val, got, err, c.want)
		}
		if !f.Writable() {
			t.Errorf("%s isn't writable", c.key)
		}
	}
}

func TestEncodeValidates(t *testing.T) {
	_, name := field(t, "zones", "name")
	_, typ := field(t, "zones", "type")
	_, volume := field(t, "keypads", "volume")
	_, exit := field(t, "areas", "exit_time")
	_, areas := field(t, "zones", "areas")
	_, code := field(t, "users", "code")
	cur := make([]byte, 32)
	if b, err := name.Encode(cur, "Hall"); err != nil || len(b) != 32 || string(b[:5]) != "Hall " {
		t.Errorf("name: %q %v", b, err)
	}
	// What was typed at the keypad in the 2026-12-03 check: one field across both lines.
	if b, err := name.Encode(cur, "Bathroom 123456789"); err != nil || b[16] != '8' {
		t.Errorf("name past 16: %q %v", b, err)
	}
	// Volume 6 on the keypad is stored as 5 (checked by diff).
	if b, err := volume.Encode([]byte{3}, 6.0); err != nil || b[0] != 5 {
		t.Errorf("volume: % x %v", b, err)
	}
	if _, err := volume.Encode([]byte{3}, 0.0); !errors.Is(err, memmap.ErrInvalid) {
		t.Errorf("volume 0: %v", err)
	}
	for _, tc := range []struct {
		f   memmap.Field
		cur []byte
		v   any
	}{
		{name, cur, "a name much too long for the keypad, both lines"},
		{name, cur, "Café"},
		{name, cur, 5.0},
		{typ, []byte{0}, 99.0},
		{typ, []byte{0}, 1.5},
		{exit, []byte{0, 0}, 1000.0},
		{areas, []byte{0}, []any{5.0}},
		{code, []byte{0, 0, 0}, "123"},
	} {
		if _, err := tc.f.Encode(tc.cur, tc.v); !errors.Is(err, memmap.ErrInvalid) {
			t.Errorf("%s = %v: got %v, want ErrInvalid", tc.f.Key, tc.v, err)
		}
	}
	b, err := exit.Encode([]byte{0, 0}, 260.0)
	if err != nil || b[0] != 4 || b[1] != 1 { // little-endian 260
		t.Errorf("exit: % x %v", b, err)
	}
	b, err = areas.Encode([]byte{0}, []any{1.0, 3.0})
	if err != nil || b[0] != 0b101 {
		t.Errorf("areas: % x %v", b, err)
	}
}

func TestOnlyVerifiedFieldsAreWritable(t *testing.T) {
	_, code := field(t, "users", "code")
	_, chime := field(t, "zones", "chime")
	_, devType := field(t, "wireless", "device_type") // read-only: set when a device is learned
	_, name := field(t, "zones", "name")
	_, tag := field(t, "users", "tag")
	_, fob := field(t, "users", "keyfob")
	_, udl := field(t, "comms", "udl_password")
	if code.Writable() || tag.Writable() || udl.Writable() || devType.Writable() || !chime.Writable() || !name.Writable() {
		t.Error("writability")
	}
	// A restore puts back the secrets whose place is certain.
	if !code.Restorable() || !tag.Restorable() || !udl.Restorable() || fob.Restorable() || devType.Restorable() || !name.Restorable() {
		t.Error("restorability")
	}
}

func TestSecretRangesCoverEveryCode(t *testing.T) {
	rs := memmap.Ranges(memmap.Elite64.SecretRanges())
	// The UDL password; codes, then tags straight after: one range; the GPRS password, then
	// keyfobs. Plus the secrets no field covers.
	want := [][2]int{{0x1668, 0x1678}, {0x4190, 0x4226 + 50*4}, {0x5300, 0x5320 + 50*4}, {0x5CF4, 0x5D14}, {0x5E49, 0x5E62}, {0x72C4, 0x72D4}}
	if !slices.Equal(rs, want) {
		t.Errorf("got %x", rs)
	}
}

func TestEveryFieldFitsInConfigMemory(t *testing.T) {
	for _, r := range memmap.Elite64.Resources {
		if r.Names != nil && len(r.Names) != r.Count {
			t.Errorf("%s: %d names for %d items", r.Key, len(r.Names), r.Count)
		}
		keys := map[string]bool{}
		for _, f := range r.Fields {
			if keys[f.Key] {
				t.Errorf("%s.%s twice", r.Key, f.Key)
			}
			keys[f.Key] = true
			if f.Addrs != nil && len(f.Addrs) != r.Count {
				t.Errorf("%s.%s: %d addresses for %d items", r.Key, f.Key, len(f.Addrs), r.Count)
			}
			if !f.Stored() {
				continue
			}
			if lo, hi := f.Span(r.Count); hi > 0x8000 || lo < 0 {
				t.Errorf("%s.%s spans %#x-%#x", r.Key, f.Key, lo, hi)
			}
		}
	}
}

// What the keypad wrote on 2026-12-06, each change set back afterwards.
func TestRemainingSettingsMatchTheKeypad(t *testing.T) {
	mem := make([]byte, 0x8000)
	put := func(addr int, hex string) {
		var b []byte
		for i := 0; i < len(hex); i += 2 {
			var v byte
			fmt.Sscanf(hex[i:i+2], "%02x", &v)
			b = append(b, v)
		}
		copy(mem[addr:], b)
	}
	put(0x0077, "05")                         // zone 40: chime 1, Remote Test On
	put(0x0207, "01")                         // zone 40: group 1
	put(0x0DCB, "01")                         // suite 4: Exit Terminator
	put(0x0618, "61")                         // suite 4 text "a"
	put(0x17F0, "4236")                       // holiday 1: 02/02/27
	put(0x17FE, "6336")                       // holiday 8: 03/03/27
	put(0x5A2E, "8436")                       // holiday 9: 04/04/27
	put(0x5A4C, "9935")                       // holiday 24: 25/12/26
	put(0x10B0, "d2043709010266003001040800") // timer 4
	put(0x1080, "0100")                       // timer 1a on 00:01
	put(0x0260, "61")                         // PC output 4 text "a"
	put(0x43ED, "08")                         // user 5 locked by timer 4

	for _, c := range []struct {
		res, key string
		number   int
		want     any
	}{
		{"zones", "chime", 40, 1},
		{"zones", "remote_test", 40, true},
		{"zones", "group", 40, 1},
		{"suites", "arming_mode", 4, 1},
		{"suites", "name", 4, "a"},
		{"holidays", "day", 1, 2}, {"holidays", "month", 1, 2}, {"holidays", "year", 1, 27},
		{"holidays", "day", 8, 3},
		{"holidays", "day", 9, 4}, {"holidays", "month", 9, 4},
		{"holidays", "day", 24, 25}, {"holidays", "month", 24, 12}, {"holidays", "year", 24, 26},
		{"control_timers", "a_on", 1, 1},
		{"control_timers", "a_on", 4, 1234},
		{"control_timers", "a_off", 4, 2359},
		{"control_timers", "a_on_days", 4, []int{1}},  // Sunday
		{"control_timers", "a_off_days", 4, []int{2}}, // Monday
		{"control_timers", "b_on", 4, 102},
		{"control_timers", "b_off", 4, 304},
		{"control_timers", "b_on_days", 4, []int{3}},
		{"control_timers", "b_off_days", 4, []int{4}},
		{"messages", "pc_output_4", 1, "a"},
		{"users", "time_lock", 5, []int{4}},
	} {
		got := decode(t, mem, c.res, c.key, c.number)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s %d %s = %v, want %v", c.res, c.number, c.key, got, c.want)
		}
	}

	// Writing chime keeps remote test, and the other way round.
	_, chime := field(t, "zones", "chime")
	if b, err := chime.Encode([]byte{0x05}, 2.0); err != nil || b[0] != 0x06 {
		t.Errorf("chime 2 over 05: % x %v", b, err)
	}
	// A holiday's day, month and year share two bytes.
	_, day := field(t, "holidays", "day")
	if b, err := day.Encode([]byte{0x99, 0x35}, 31.0); err != nil || fmt.Sprintf("%x", b) != "9f35" {
		t.Errorf("day 31 over 25/12/26: %x %v", b, err)
	}
	// Users are managed from the app; their codes only through their own path.
	_, lock := field(t, "users", "time_lock")
	_, code := field(t, "users", "code")
	if !lock.Writable() || code.Writable() {
		t.Errorf("time lock writable %v, code writable %v", lock.Writable(), code.Writable())
	}
}

// The settings mapped from the panel firmware's keypad menus (V6.06.03, read in Ghidra on
// 2026-12-11, docs/memory-map.md "Firmware"), decoded from bytes laid out as its editors write them.
func TestSettingsFromTheFirmware(t *testing.T) {
	mem := make([]byte, 0x8000)
	mem[0x0D3E] = 0x05                            // suite 4: areas A and C
	mem[0x0E29] = 0x09                            // area B armed by control timers 1 and 4
	mem[0x0E3A] = 0x02                            // area C disarmed by control timer 2
	mem[0x1A71] = 0x7F                            // monitor hardware: all seven, the factory default
	mem[0x0050+39] = 0xA9                         // zone 40: chime 1, Internal, Enable comms, Warning required
	mem[0x5BAC+39] = 0x30                         // zone 40: seismic zone, reference seismic
	mem[0x18B0+2*5], mem[0x18B1+2*5] = 0x01, 0x80 // user 5: doors 1.1 and 2.8
	for _, c := range []struct {
		res, key string
		number   int
		want     any
	}{
		{"suites", "areas", 4, []int{1, 3}},
		{"suites", "areas", 1, []int{}},
		{"areas", "time_arm", 2, []int{1, 4}},
		{"areas", "time_disarm", 3, []int{2}},
		{"system_options", "monitor_hardware", 1, []int{1, 2, 3, 4, 5, 6, 7}},
		{"zones", "chime", 40, 1},
		{"zones", "custom_attributes", 40, []int{4, 6, 8}},
		{"zones", "seismic", 40, []int{5, 6}},
		{"users", "doors", 5, []int{1, 16}},
	} {
		if got := decode(t, mem, c.res, c.key, c.number); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s %d %s = %v, want %v", c.res, c.number, c.key, got, c.want)
		}
	}
	// Custom alarm attributes and seismic only apply to Custom alarm zones.
	for _, key := range []string{"custom_attributes", "seismic"} {
		if _, f := field(t, "zones", key); f.When == nil || f.When.Field != "type" || f.When.Equals != 19 {
			t.Errorf("%s applies %v", key, f.When)
		}
	}
	// The area Confirm PA timer was a guess at 0x0D38, which is the suites' areas.
	if r, _ := memmap.Elite64.Resource("areas"); func() bool { _, ok := r.Field("confirm_pa_time"); return ok }() {
		t.Error("areas still has confirm_pa_time")
	}
	// The output banks from the firmware's tables, after the first five so the numbering stays.
	r, f := field(t, "outputs", "function")
	if r.Count != 102 || r.Names[29] != "Digi channel 16" || r.Names[30] != "Pin output 1" ||
		r.Names[38] != "Expander 1 output 1" || r.Names[61] != "Expander 3 output 8" ||
		r.Names[62] != "Custom output 1 type 1" || r.Names[94] != "X-10 output 1" {
		t.Errorf("outputs: %d %q", r.Count, r.Names)
	}
	for i, want := range map[int]int{30: 0x1450, 38: 0x11F0, 46: 0x1210, 62: 0x1980, 70: 0x19A0, 78: 0x0B40, 86: 0x0B60, 94: 0x1B20} {
		if f.Addr(i) != want {
			t.Errorf("output %d (%s) at %#x, want %#x", i+1, r.Names[i], f.Addr(i), want)
		}
	}
	_, attrs := field(t, "outputs", "attributes")
	if attrs.Addr(31) != 0x1519 || attrs.Addr(39) != 0x1481 || attrs.Addr(101) != 0x1B47 {
		t.Errorf("attributes at %#x %#x %#x", attrs.Addr(31), attrs.Addr(39), attrs.Addr(101))
	}
	// All of it has been changed at the keypad since: time arming, monitor hardware, door control,
	// device modes and suite areas on 2026-12-14, Custom alarm and seismic attributes on 2026-12-15.
	// Custom alarm attributes carry a risk (Monitor 24 hr).
	if _, f := field(t, "zones", "custom_attributes"); !f.Writable() || f.Risk == "" {
		t.Errorf("custom_attributes: writable %v, risk %q", f.Writable(), f.Risk)
	}
	for _, k := range [][2]string{{"areas", "time_arm"}, {"areas", "time_disarm"}, {"system_options", "monitor_hardware"},
		{"users", "doors"}, {"zones", "device_mode"}, {"suites", "areas"}, {"zones", "seismic"}} {
		if _, f := field(t, k[0], k[1]); !f.Writable() || f.Risk != "" {
			t.Errorf("%s.%s: writable %v, risk %q", k[0], k[1], f.Writable(), f.Risk)
		}
	}
}

func TestDecodeRicochet(t *testing.T) {
	// The test panel's contact and a PIR as read on 2026-12-09.
	st, ok := memmap.DecodeRicochet(0, 9, []byte{0x21, 0x22, 0x02, 0x00, 0x00, 0x2e, 0x4a},
		[]byte{0x00, 0x06, 0, 0, 0, 0, 0x0e, 0x0e, 0, 0, 0})
	if !ok || st.TypeName != "Contact" || st.LowBattery || *st.LastMessageSeconds != 690 ||
		len(st.Signal) != 1 || st.Signal[0] != 84 || *st.Repeaters != 0 {
		t.Errorf("contact %+v", st)
	}
	st, _ = memmap.DecodeRicochet(1, 9, []byte{0x12, 0x33, 0x03, 0x00, 0x10, 0xF5, 0x4e},
		[]byte{0x01, 0x06, 3, 0, 0x44, 0, 0xf9, 0x0d, 0, 0, 0})
	if st.TypeName != "PIR" || !st.LowBattery || !st.OverAnHour || st.LastMessageSeconds != nil ||
		*st.Repeaters != 1 || len(st.Signal) != 2 || st.Signal[0] != 100 || st.Signal[1] != 61 {
		t.Errorf("PIR %+v", st)
	}
	// A message record for another device doesn't count.
	if st, _ := memmap.DecodeRicochet(2, 9, []byte{0x12, 0x33, 0x03, 0, 0, 0xFF, 0x4e}, []byte{0x01, 0x06, 0, 0, 0, 0, 0x44, 0, 0, 0, 0}); st.Signal != nil || st.LastMessageSeconds != nil {
		t.Errorf("other device's message %+v", st)
	}
	if _, ok := memmap.DecodeRicochet(4, 0, []byte{0xFF, 0, 0, 0, 0, 0xFF, 0xFF}, nil); ok {
		t.Error("empty slot decoded")
	}
}

func TestRicochetRoutes(t *testing.T) {
	// The test panel's contact on 2026-12-21: straight to the receiver, the three PIRs in range.
	rec := []byte{0x21, 0x22, 0x02, 0, 0, 0x15, 0x3b}
	st, _ := memmap.DecodeRicochet(0, 9, rec, []byte{0x00, 0x06, 0, 0, 0, 0, 0x15, 0x0e, 0, 0, 0})
	if st.Model != "Premier Elite Micro Contact-W" || st.Fault || st.Via != nil || !slices.Equal(st.InRange, []int{10, 11, 12}) {
		t.Errorf("contact %+v", st)
	}
	// Relayed through the receiver's devices 2 and 32, nothing reported in range yet.
	msg := []byte{0x00, 0x02, 2, 32, 0, 0, 0x15, 0x0e, 0, 0, 0}
	if st, _ = memmap.DecodeRicochet(0, 9, rec, msg); !slices.Equal(st.Via, []int{10, 40}) || st.InRange != nil {
		t.Errorf("relayed %+v", st)
	}
	// Without knowing the receiver there are no zones to name, but the signal still counts.
	if st, _ = memmap.DecodeRicochet(0, 0, rec, msg); st.Via != nil || *st.Repeaters != 2 {
		t.Errorf("receiver not known %+v", st)
	}
	// Reported, and nothing in range: an empty list, not nil.
	if st, _ = memmap.DecodeRicochet(0, 9, rec, []byte{0x00, 0x06, 0, 0, 0, 0, 0x15, 0, 0, 0, 0}); st.InRange == nil || len(st.InRange) != 0 {
		t.Errorf("alone %+v", st)
	}
	if st, _ = memmap.DecodeRicochet(1, 9, []byte{0x12, 0x33, 3, 0, 0x08, 1, 0xFF}, nil); !st.Fault || st.LowBattery {
		t.Errorf("device fault %+v", st)
	}
	// On an Optex beam that flag is the detector's battery.
	if st, _ = memmap.DecodeRicochet(1, 9, []byte{0xA0, 0x33, 3, 0, 0x08, 1, 0xFF}, nil); st.Fault || !st.LowBattery {
		t.Errorf("beam %+v", st)
	}
	// Receivers of 32, 8 and 8 zones: the second starts at zone 41, the third at 49.
	blocks := []byte{0, 0, 0, 0, 3, 1, 0xFF, 0xFF}
	for device, want := range map[int]int{0: 9, 31: 9, 32: 41, 39: 41, 40: 49, 48: 0, 64: 0} {
		if got := memmap.ReceiverFirstZone(blocks, device); got != want {
			t.Errorf("device %d: first zone %d, not %d", device, got, want)
		}
	}
	if memmap.ReceiverFirstZone(nil, 0) != 0 {
		t.Error("no table: the first zone isn't known")
	}
}

// The mode a device reports, and the one the panel expects of it.
func TestRicochetMode(t *testing.T) {
	for _, tc := range []struct {
		model, modes       byte
		mode               string
		walkTest, updating bool
	}{
		{0x21, 0x22, "awake", false, false}, // the test panel's contact and PIRs, 2026-12-09
		{0x12, 0x33, "auto", false, false},
		{0x12, 0x32, "awake", false, true}, // awake, and the panel wants auto
		{0x12, 0x03, "auto", false, false}, // the panel expects nothing in particular
		{0x12, 0x30, "", false, true},      // it hasn't said yet
		{0x12, 0xAA, "awake", true, false},
		{0x40, 0x11, "", false, false}, // a smoke detector: bit 0 is its sounder
		{0xD2, 0x10, "", false, true},
		{0x77, 0x11, "asleep", false, false}, // a model not on the list
	} {
		st, ok := memmap.DecodeRicochet(0, 9, []byte{tc.model, tc.modes, 0, 0, 0, 0, 0xFF}, nil)
		if !ok || st.Mode != tc.mode || st.WalkTest != tc.walkTest || st.Updating != tc.updating {
			t.Errorf("model %02X, modes %02X: mode %q, walk test %v, updating %v", tc.model, tc.modes, st.Mode, st.WalkTest, st.Updating)
		}
	}
}

// Models whose bits differ from the usual, from Ricochet Monitor's list.
func TestRicochetAttributes(t *testing.T) {
	for _, tc := range []struct {
		model, data, status   byte
		sensors, conditions   string // the active ones in capitals
		alarm, battery, fault bool
	}{
		{0x21, 0x00, 0x00, "contact", "device fault, low battery", false, false, false},
		{0x12, 0x01, 0x10, "MOVEMENT", "device fault, LOW BATTERY", true, true, false},
		{0x20, 0x04, 0x00, "magnet contact, input 1, INPUT 2", "device fault, low battery", true, false, false},
		{0x30, 0x02, 0x08, "magnet contact, SHOCK", "DEVICE FAULT, low battery", true, false, true},
		{0x2F, 0x10, 0x00, "SHOCK", "device fault, low battery", true, false, false},
		{0x3E, 0x80, 0x00, "contact, t1, SHOCK", "device fault, low battery", true, false, false},
		{0x40, 0x00, 0x04, "smoke, heat, freeze, test", "DIRTY, device fault, low battery", false, false, false},
		{0x40, 0x08, 0x00, "smoke, heat, freeze, TEST", "dirty, device fault, low battery", false, false, false},
		{0x93, 0x00, 0x04, "movement", "MASKED, device fault, low battery", false, false, false},
		{0xA0, 0x00, 0x0C, "beam", "POOR VISIBILITY (DQ), LOW SENSOR BATTERY, low radio module battery", false, true, false},
		{0xA1, 0x00, 0x10, "", "low sensor battery, LOW RADIO MODULE BATTERY", false, true, false},
		{0x42, 0x00, 0x04, "fire", "POWER FAULT, device fault, low battery", false, false, false},
		{0x52, 0x00, 0x10, "fog active", "device fault, LOW FLUID", false, false, false},
		{0x60, 0x00, 0x08, "panic", "low battery", false, false, false},
		{0xD2, 0x00, 0x18, "", "", false, false, false},
		{0x4F, 0x02, 0x10, "", "device fault, LOW BATTERY", true, true, false}, // not in the list
	} {
		st, ok := memmap.DecodeRicochet(0, 9, []byte{tc.model, 0, 0, tc.data, tc.status, 0, 0xFF}, nil)
		var sensors, conditions []string
		show := func(label string, on bool) string {
			if on {
				return strings.ToUpper(label)
			}
			return strings.ToLower(label)
		}
		for _, s := range st.Sensors {
			sensors = append(sensors, show(s.Label, s.Active))
		}
		for _, c := range st.Conditions {
			conditions = append(conditions, show(c.Label, c.Active))
		}
		if !ok || strings.Join(sensors, ", ") != tc.sensors || strings.Join(conditions, ", ") != tc.conditions ||
			st.Alarm != tc.alarm || st.LowBattery != tc.battery || st.Fault != tc.fault {
			t.Errorf("%02X %02X %02X: %q, %q, %+v", tc.model, tc.data, tc.status, sensors, conditions, st)
		}
	}
}

func TestDecodeReceiver(t *testing.T) {
	// The test panel's receiver as read on 2026-12-21, on another network number.
	rec := make([]byte, memmap.ReceiverRecordSize)
	copy(rec, []byte{0x00, 0x20, 0x20, 0x00, 0x05})
	copy(rec[0x1D:], []byte{0x82, 3, 1, 15, 0x10})
	r, ok := memmap.DecodeReceiver(rec)
	if !ok || r.Expander != 1 || r.FirstZone != 9 || r.LastZone != 40 || r.Version != "3.1.15" || r.Network != 5 ||
		*r.FrequencyMHz != 868 || r.Tamper || r.Jamming || r.NetworkClash {
		t.Errorf("receiver %+v", r)
	}
	// A second one with eight zones on 433 MHz, its cover off, jammed, sharing a network number.
	copy(rec, []byte{0x04, 0x08, 0x08, 0x01, 0x45, 0x82, 0x01})
	r, _ = memmap.DecodeReceiver(rec)
	if r.Expander != 5 || r.FirstZone != 41 || r.LastZone != 48 || r.Network != 5 || *r.FrequencyMHz != 433 ||
		!r.Tamper || !r.Jamming || !r.NetworkClash {
		t.Errorf("second receiver %+v", r)
	}
	rec[4] = 0xC5
	copy(rec[0x1E:], []byte{0, 0, 0})
	if r, _ = memmap.DecodeReceiver(rec); r.FrequencyMHz != nil || r.Version != "" {
		t.Errorf("unknown band, no version yet: %+v", r)
	}
	if _, ok := memmap.DecodeReceiver(make([]byte, memmap.ReceiverRecordSize)); ok {
		t.Error("empty record decoded")
	}
}

// The UDL/Digi Options menu's settings, from its editors in the firmware (docs/memory-map.md,
// Communications). The test panel's ARCs all hold the factory values, so this checks the layout:
// ARCs 1-3 and 4-5 live in different blocks.
func TestCommsFromTheFirmware(t *testing.T) {
	mem := make([]byte, 0x8000)
	copy(mem[0x1520+24:], "01234567890")  // ARC 2 primary number
	copy(mem[0x5C65+24:], "09876543210")  // ARC 5 primary number
	copy(mem[0x5C95:], "1234")            // ARC 4 account
	copy(mem[0x0D58+6*4:], "C5")          // ARC 5 client ID
	mem[0x1582], mem[0x5CA5] = 2, 8       // ARC 1 Contact ID, ARC 4 SIA DC-09
	mem[0x1587], mem[0x5CA8] = 3, 5       // dial attempts: ARC 3 and ARC 5
	mem[0x159B], mem[0x5CB6] = 0x77, 0x80 // reports: ARC 1 the factory's, ARC 5 restores
	mem[0x1592], mem[0x5CB1] = 0x0F, 0x02 // report areas: ARC 1 A-D, ARC 5 B
	mem[0x158E], mem[0x5CAE] = 0x08, 0x01 // open/close: ARC 1 channel 4, ARC 5 channel 1
	mem[0x5A2D], mem[0x5CEC] = 0x80, 0x01 // ARC 3 restoring 16, ARC 5 restoring 9
	mem[0x5CE7] = 0x03                    // ARC 4 over com ports 1 and 2
	mem[0x1580] = 0x21                    // digi options: enabled, dial all numbers
	mem[0x5A4E] = 4                       // com port 3: ComIP
	mem[0x15A0+8*2] = '7'                 // area C account
	mem[0x1B18], mem[0x1B19] = 3, 30      // AV: 3 attempts, 30 between
	copy(mem[0x1A10:], "0800")            // Radio-Pad ARC 3 primary number
	mem[0x1678], mem[0x1679] = 0x05, 8    // UDL: DL attended, call defeat on; 8 rings
	mem[0x167B], mem[0x167D] = 2, 7       // onboard Com2400, com port 2 GSM
	mem[0x167E] = 1                       // expansion port: AV module
	copy(mem[0x1620+48:], "0123")         // call-back number 3
	for _, c := range []struct {
		res, key string
		number   int
		want     any
	}{
		{"arcs", "primary_number", 2, "01234567890"},
		{"arcs", "primary_number", 5, "09876543210"},
		{"arcs", "account", 4, "1234"},
		{"arcs", "client_id", 5, "C5"},
		{"arcs", "protocol", 1, 2},
		{"arcs", "protocol", 4, 8},
		{"arcs", "dial_attempts", 3, 3},
		{"arcs", "dial_attempts", 5, 5},
		{"arcs", "reports", 1, []int{1, 2, 3, 5, 6, 7}},
		{"arcs", "reports", 5, []int{8}},
		{"arcs", "report_areas", 1, []int{1, 2, 3, 4}},
		{"arcs", "report_areas", 5, []int{2}},
		{"arcs", "open_close", 1, []int{4}},
		{"arcs", "open_close", 5, []int{1}},
		{"arcs", "restoring_9_16", 3, []int{8}},
		{"arcs", "restoring_9_16", 5, []int{1}},
		{"arcs", "config_2", 4, []int{1, 2}},
		{"comms", "digi_options", 1, []int{1, 6}},
		{"comms", "com_port_3", 1, 4},
		{"areas", "account", 3, "7"},
		{"comms", "av_dial_attempts", 1, 3},
		{"comms", "av_redial_delay", 1, 30},
		{"comms", "radiopad_3_primary", 1, "0800"},
		{"comms", "udl_options", 1, []int{1, 3}},
		{"comms", "udl_rings", 1, 8},
		{"comms", "onboard_digicom", 1, 2},
		{"comms", "com_port_2", 1, 7},
		{"comms", "expansion_port", 1, 1},
		{"comms", "udl_callback_3", 1, "0123"},
	} {
		if got := decode(t, mem, c.res, c.key, c.number); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s %d %s = %v, want %v", c.res, c.number, c.key, got, c.want)
		}
	}
	// No two ARC fields share a byte, in any ARC.
	r, _ := memmap.Elite64.Resource("arcs")
	owner := map[int]string{}
	for _, f := range r.Fields {
		for i := range r.Count {
			for a := f.Addr(i); a < f.Addr(i)+f.Size; a++ {
				if o, ok := owner[a]; ok {
					t.Errorf("%#x: %s and %s.%d", a, o, f.Key, i+1)
				}
				owner[a] = fmt.Sprintf("%s.%d", f.Key, i+1)
			}
		}
	}
	// Comms was changed and set back at the keypad on 2026-12-14, the ARCs, com ports and encrypted
	// ports on 2026-12-15 (com port 1, the bridge's, by the address rule). Digi and UDL options, the
	// modules, encrypted ports and the ARCs' protocol and numbers carry a risk.
	risky := map[string]bool{"digi_options": true, "udl_options": true, "encrypted_ports": true, "com_port_1": true,
		"com_port_2": true, "com_port_3": true, "onboard_digicom": true, "expansion_port": true, "udl_password": true}
	arcRisky := map[string]bool{"protocol": true, "primary_number": true, "secondary_number": true}
	r, _ = memmap.Elite64.Resource("arcs")
	for _, f := range r.Fields {
		if !f.Writable() || (f.Risk != "") != arcRisky[f.Key] {
			t.Errorf("arcs.%s: writable %v, risk %q", f.Key, f.Writable(), f.Risk)
		}
	}
	r, _ = memmap.Elite64.Resource("comms")
	for _, f := range r.Fields {
		if f.Writable() != (f.Kind != memmap.Secret) || (f.Risk != "") != risky[f.Key] {
			t.Errorf("comms.%s: writable %v, risk %q", f.Key, f.Writable(), f.Risk)
		}
	}
	if _, f := field(t, "comms", "modem_speed"); len(f.Options) != 5 || f.Options[4].Label != "38400" {
		t.Errorf("modem speeds %v", f.Options)
	}
}

// The test panel's network status, read on 2026-12-11: keypad 1 and expander 1 fitted, present and
// confirmed, the expander with 4 errors, no volts reported and its aux input low.
func TestDecodeNetwork(t *testing.T) {
	block := make([]byte, memmap.NetworkSpan)
	block[0x00], block[0x10], block[0x30] = 0x32, 0x32, 4
	block[0x40], block[0x42], block[0x44] = 0x09, 0x01, 0x01
	block[0x5A] = 0xFF
	kout, eout, conf := []byte{0xFF, 0x00}, make([]byte, 16), []byte{0x01, 0x00, 0x01, 0x00}
	k := memmap.DecodeNetwork(false, 0, block, kout, conf)
	if !k.Fitted || !k.Present || !k.Confirmed || k.Missing || k.Tamper || k.Errors != 0 || k.Output == nil || !*k.Output || k.Network != 1 || k.Device != 1 {
		t.Errorf("keypad 1: %+v", k)
	}
	if k := memmap.DecodeNetwork(false, 1, block, kout, conf); k.Fitted || k.Present || k.Confirmed {
		t.Errorf("keypad 2: %+v", k)
	}
	e := memmap.DecodeNetwork(true, 0, block, eout, conf)
	if !e.Fitted || !e.Present || e.Missing || e.Errors != 4 || e.Volts != nil || e.AuxInputLow == nil || !*e.AuxInputLow || e.PSU != nil || len(e.Outputs) != 0 {
		t.Errorf("expander 1: %+v", e)
	}
	// A lost, tampered expander 2 (slot 1) with a PSU and outputs 1 and 3 on.
	conf[2] = 0x03
	block[0x4E], block[0x5B], block[0x6B] = 0x02, 174, 0xC0
	block[0xBC] = 0x02
	block[0xBF], block[0xCF], block[0xDF] = 0x80|0x01|0x10, 174, 40
	eout[1] = 0x05
	e = memmap.DecodeNetwork(true, 1, block, eout, conf)
	if !e.Missing || !e.Tamper || e.Volts == nil || *e.Volts != 13.6 || *e.AuxInputLow || fmt.Sprint(e.Outputs) != "[1 3]" ||
		e.PSU == nil || e.PSU.Volts != 13.6 || e.PSU.CurrentMA != 505 || e.PSU.Flags != "A...T" {
		t.Errorf("expander 2: %+v %+v", e, e.PSU)
	}
	if e := memmap.DecodeNetwork(true, 9, block, eout, conf); e.Network != 2 || e.Device != 2 {
		t.Errorf("slot 9: network %d device %d", e.Network, e.Device)
	}
}

// The output editor stores PC output n as type n-1.
func TestPCControlOutputType(t *testing.T) {
	m := memmap.Elite64
	res, _ := m.Resource("outputs")
	f := res.Fields[0]
	if got := f.DecodeFn([]byte{1, 6}); got != "PC control 2" {
		t.Errorf("type 1, group 6: %v", got)
	}
}

// Control timer outputs store timer n as type n-1, like PC control.
func TestControlTimerOutputType(t *testing.T) {
	res, _ := memmap.Elite64.Resource("outputs")
	if got := res.Fields[0].DecodeFn([]byte{3, 5}); got != "Control timer 4" {
		t.Errorf("type 3, group 5: %v", got)
	}
}

// Each output group has its own picker on the type byte, shown only for that group, and writing
// one sets the same byte the keypad does.
func TestOutputTypePickers(t *testing.T) {
	res, _ := memmap.Elite64.Resource("outputs")
	byKey := map[string]memmap.Field{}
	for _, f := range res.Fields {
		byKey[f.Key] = f
	}
	for key, group := range map[string]int{"system_type": 1, "area_type": 2, "zone_group": 3, "timer": 5, "pc_output": 6, "door": 7} {
		f, ok := byKey[key]
		if !ok || f.When == nil || f.When.Equals != group || f.Addr(0) != 0x11B0 || f.Size != 1 || !f.Writable() {
			t.Errorf("%s: %+v", key, f)
		}
	}
	b, err := byKey["pc_output"].Encode([]byte{0}, 1.0) // JSON numbers arrive as float64
	if err != nil || b[0] != 1 {
		t.Fatalf("PC control 2: % x %v", b, err)
	}
	if got := byKey["function"].DecodeFn([]byte{b[0], 6}); got != "PC control 2" {
		t.Errorf("reads back as %v", got)
	}
	if _, err := byKey["timer"].Encode([]byte{0}, 4.0); err == nil {
		t.Error("control timer 5 accepted")
	}
	if o := byKey["area_type"].Options[21]; o.Value != 21 || o.Label != "Armed" {
		t.Errorf("area type 21: %v", o)
	}
}

// The Ricochet device mode takes five bits under the wireless flag: zone 12 at the keypad
// (2026-12-14) read 82 for Auto, 81 for Hybrid and 91 for Exp O/P 8.
func TestRicochetDeviceMode(t *testing.T) {
	_, f := field(t, "zones", "device_mode")
	for b, want := range map[byte]float64{0x82: 2, 0x81: 1, 0x91: 17, 0x80: 0} {
		if got := f.Decode([]byte{b}); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%02x decodes to %v, want %v", b, got, want)
		}
	}
	b, err := f.Encode([]byte{0x82}, 17.0)
	if err != nil || b[0] != 0x91 {
		t.Errorf("Exp O/P 8 on a wireless Auto zone: % x %v", b, err)
	}
	if len(f.Options) != 18 || f.Options[17].Label != "Exp O/P 8" {
		t.Errorf("modes %v", f.Options)
	}
}

// Communications lists its sections in the keypad's order, each section's fields together, and
// the com ports in Com Port Setup's order (the dashboard shows fields in the map's order).
func TestCommsOrder(t *testing.T) {
	for _, m := range memmap.Registered() {
		r, ok := m.Resource("comms")
		if !ok {
			continue
		}
		var sections []string
		for _, f := range r.Fields {
			if len(sections) == 0 || sections[len(sections)-1] != f.Section {
				sections = append(sections, f.Section)
			}
		}
		if want := []string{"Digi", "UDL", "Radio-Pad", "AV module", "GPRS", "Modules", "Com ports"}; !slices.Equal(sections, want) {
			t.Errorf("%s: sections %v, want %v", m.Panel, sections, want)
		}
	}
	r, _ := memmap.Elite64.Resource("comms")
	var ports []string
	for _, f := range r.Fields {
		if f.Section == "Com ports" {
			ports = append(ports, f.Key)
		}
	}
	if want := []string{"onboard_digicom", "com_port_1", "com_port_2", "com_port_3", "expansion_port", "encrypted_ports"}; !slices.Equal(ports, want) {
		t.Errorf("com ports in the order %v, want %v", ports, want)
	}
}

// Help is plain words: not the keypad's run of option letters (" E P 3 B U A"), which reads as a
// glitch away from the keypad.
func TestHelpQuotesNoKeypadLetters(t *testing.T) {
	letters := regexp.MustCompile(`(?:^|[\s"])(?:[A-Z0-9*] ){3,}[A-Z0-9*](?:$|[\s"])`)
	for _, m := range memmap.Registered() {
		for _, r := range m.Resources {
			for _, f := range r.Fields {
				if letters.MatchString(f.Help) {
					t.Errorf("%s %s.%s help: %q", m.Panel, r.Key, f.Key, f.Help)
				}
			}
		}
	}
}

func TestReportTemperature(t *testing.T) {
	for _, c := range []struct {
		report []byte
		want   any
	}{
		{[]byte{4, 0x15, 0xA7, 0, 0x0E, 0, 0, 0, 0}, 21},
		{[]byte{4, 0xFB, 0xA7, 0, 0x0E, 0, 0, 0, 0}, -5},
		{[]byte{0, 0x15, 0, 0, 0, 0, 0, 0, 0}, nil},    // nothing reported
		{[]byte{4, 0x7F, 0xA7, 0, 0, 0, 0, 0, 0}, nil}, // not a temperature
		{nil, nil},
	} {
		got := memmap.ReportTemperature(c.report)
		if (got == nil) != (c.want == nil) || got != nil && *got != c.want {
			t.Errorf("% x: %v, not %v", c.report, got, c.want)
		}
	}
}

func TestWirelessZones(t *testing.T) {
	m, _ := memmap.Resolve("Elite 64", "V6.06.02LS1")
	mem := make([]byte, m.ConfigBytes())
	for i := range 64 {
		copy(mem[0x51EA+3*i:], []byte{0xFF, 0xFF, 0xFF})
		mem[0x06E8+i] = 0xFF
	}
	learn := func(zone int) { copy(mem[0x51EA+3*(zone-9):], []byte{2, 0x3C, 1}); mem[0x06E8+zone-9] = 0x12 }
	learn(9)
	learn(10)
	learn(11)
	mem[0x0F0+8], mem[0x0F0+9], mem[0x0F0+11] = 0x80, 0x80, 0x80 // zones 9, 10 and 12 are wireless
	mem[0x06E8+1] = 0xFF                                         // zone 10's device deleted, its ID left
	if got := m.WirelessZones(mem); !slices.Equal(got, []int{9}) {
		t.Errorf("wireless zones %v, not [9]", got)
	}
	if got := m.WirelessZones(nil); got != nil {
		t.Errorf("no memory: %v", got)
	}
}

func TestCommunicationsGuidance(t *testing.T) {
	for key, letters := range map[string]string{"digi_options": "EP3BUA", "udl_options": "AMDLAK"} {
		_, flags := field(t, "comms", key)
		for i, letter := range letters {
			if !strings.HasPrefix(flags.OptionHelp[i+1], string(letter)+" · ") {
				t.Errorf("%s option %d should show keypad character %c", key, i+1, letter)
			}
		}
	}
	arcs, protocol := field(t, "arcs", "protocol")
	for _, o := range protocol.Options {
		if protocol.OptionHelp[o.Value] == "" {
			t.Errorf("no explanation for %q", o.Label)
		}
	}
	for _, f := range arcs.Fields {
		if f.Key == "protocol" {
			continue
		}
		if f.UsedWhen == nil || f.UsedWhen.Field != "protocol" || slices.Contains(f.UsedWhen.In, any(0)) {
			t.Errorf("%s should be inactive when the ARC is disabled", f.Key)
		}
		if !f.Applies(map[string]any{"protocol": 0}) {
			t.Errorf("%s must remain accessible when the ARC is disabled", f.Key)
		}
	}
	for _, tc := range []struct {
		protocol int
		key      string
		active   bool
	}{
		{1, "reporting_1_8", true}, {1, "restoring_9_16", true}, {1, "open_close", true},
		{1, "reports", false}, {1, "report_areas", false}, {2, "report_areas", true},
		{2, "open_close", false}, {2, "client_id", false}, {3, "reports", true},
		{4, "config_1", false}, {4, "config_2", false}, {7, "account", false},
		{8, "client_id", true}, {8, "reports", true}, {8, "report_areas", true},
	} {
		_, f := field(t, "arcs", tc.key)
		if f.UsedWhen == nil || slices.Contains(f.UsedWhen.In, any(tc.protocol)) != tc.active {
			t.Errorf("%s on protocol %d: want active %t", tc.key, tc.protocol, tc.active)
		}
	}
	_, interval := field(t, "system_timers", "test_call")
	link := interval.UsedIf
	if link == nil || link.Resource != "system_config" || link.Number != 1 || link.Field != "test_call" || link.Equals != 0 {
		t.Errorf("test call interval should depend on System config 24: %+v", link)
	}
}

// Secrets read as text and write back as the same bytes, or are refused.
func TestSecretsAsText(t *testing.T) {
	for _, c := range []struct {
		resource, key string
		bytes         []byte
		text          string
		same          bool // writing the text gives those bytes back
	}{
		{"users", "code", []byte{0x12, 0x34, 0xDD}, "1234", true},
		{"users", "code", []byte{0x12, 0x34, 0xD5}, "51234", true},
		{"users", "code", []byte{0x12, 0x34, 0x56}, "561234", true},
		{"users", "code", []byte{0xFF, 0xEE, 0xDD}, "", true},
		{"users", "code", []byte{0xFF, 0xFF, 0xFF}, "", false},
		{"users", "code", []byte{0xAB, 0x34, 0xDD}, "0xAB34DD", false},
		{"users", "tag", []byte{0xA1, 0xB2, 0xC3, 0xD4}, "A1B2C3D4", true},
		{"users", "tag", []byte{0xFF, 0xFF, 0xFF, 0xFF}, "", true},
		{"comms", "udl_password", []byte("udl123          "), "udl123", true},
		{"comms", "udl_password", []byte("sixteen-letters!"), "sixteen-letters!", true},
		{"comms", "udl_password", []byte("                "), "", true},
	} {
		_, f := field(t, c.resource, c.key)
		if got := f.Decode(c.bytes); got != c.text {
			t.Errorf("%s % x reads %q, want %q", c.key, c.bytes, got, c.text)
		}
		b, err := f.Encode(make([]byte, f.Size), c.text)
		if (err == nil && string(b) == string(c.bytes)) != c.same {
			t.Errorf("%s %q writes % x (%v)", c.key, c.text, b, err)
		}
	}
	_, code := field(t, "users", "code")
	for _, bad := range []any{"123", "1234567", "12a4", "000000", true, 1234.0} {
		if b, err := code.Encode(make([]byte, 3), bad); err == nil {
			t.Errorf("code %v wrote % x", bad, b)
		}
	}
	_, udl := field(t, "comms", "udl_password")
	for _, bad := range []string{"seventeen-letters", "caf\u00e9"} {
		if _, err := udl.Encode(make([]byte, 16), bad); err == nil {
			t.Errorf("UDL password %q taken", bad)
		}
	}
}

// Every secret field on every model can be read as text, and the password the service logs in
// with is known on each.
func TestEveryModelsSecretsRead(t *testing.T) {
	for _, m := range memmap.Registered() {
		logins := 0
		for _, r := range m.Resources {
			for _, f := range r.Fields {
				if f.Kind == memmap.Secret && f.Secret == nil {
					t.Errorf("%s %s.%s has no text", m.Panel, r.Key, f.Key)
				}
				if f.PanelLogin {
					logins++
				}
			}
		}
		if logins != 1 {
			t.Errorf("%s has %d login passwords", m.Panel, logins)
		}
	}
}
