package memmap_test

import (
	"errors"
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
		{"users", "name", 2, "Dan"},
		{"users", "code", 2, true},
		{"users", "code", 3, false},
		{"areas", "exit_time", 1, 30},
		{"areas", "entry_time", 1, 45},
		{"messages", "part_arm_1", 1, "Evening Arm"},
		{"messages", "banner", 1, "Fake Panel"},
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
		{exit, []byte{0, 0}, 301.0},
		{areas, []byte{0}, []any{5.0}},
		{code, []byte{0, 0, 0}, "1234"},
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
	_, mode := field(t, "zones", "device_mode")
	_, name := field(t, "zones", "name")
	if code.Writable() || mode.Writable() || !chime.Writable() || !name.Writable() {
		t.Error("writability")
	}
}

func TestSecretRangesCoverEveryCode(t *testing.T) {
	rs := memmap.Ranges(memmap.Elite64.SecretRanges())
	if len(rs) != 1 || rs[0] != [2]int{0x4190, 0x4190 + 50*3} {
		t.Errorf("got %x", rs)
	}
}

func TestEveryFieldFitsInConfigMemory(t *testing.T) {
	for _, r := range memmap.Elite64.Resources {
		for _, f := range r.Fields {
			if end := f.Addr(r.Count-1) + f.Size; end > 0x8000 || f.Addr(0) < 0 {
				t.Errorf("%s.%s ends at %#x", r.Key, f.Key, end)
			}
		}
	}
}
