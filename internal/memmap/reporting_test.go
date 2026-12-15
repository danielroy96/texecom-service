package memmap_test

import (
	"testing"

	"github.com/danielroy96/texecom-service/internal/memmap"
)

// Report codes are indexes into the code tables, placed as Wintex's editor reads them. The bytes
// here are what the lab's Elite 64 holds for these rows (its defaults).
func TestReportCodes(t *testing.T) {
	mem := make([]byte, 0x8000)
	mem[0x1B80+9], mem[0x1C00+9] = 4, 115                   // Fire: 110 Fire Alarm, 571 Fire Bypass
	mem[0x1C20+18], mem[0x1C21+18] = 5, 6                   // FA, FH
	mem[0x1B96], mem[0x1C4C], mem[0x1C4D] = 1, 1, 2         // event 0, Keypad Medical: 100, MA, MH
	mem[0x5950+0], mem[0x5982], mem[0x5983] = 141, 128, 129 // event 103, Port Forwarding: 666, UN, UP

	zr, _ := memmap.Elite64.Resource("zone_reports")
	er, _ := memmap.Elite64.Resource("event_reports")
	if zr.Count != 22 || zr.Names[9] != "Fire Alarm" || er.Count != 117 || er.Names[0] != "Keypad Medical" ||
		er.Names[103] != "Port Forwarding" || er.Names[116] != "Remote Access Denied" {
		t.Fatalf("rows: %d %q, %d %q %q %q", zr.Count, zr.Names[9], er.Count, er.Names[0], er.Names[103], er.Names[116])
	}
	label := func(f memmap.Field, i int) string {
		v := f.Decode(mem[f.Addr(i) : f.Addr(i)+f.Size]).(int)
		for _, o := range f.Options {
			if o.Value == v {
				return o.Label
			}
		}
		return "?"
	}
	for _, c := range []struct {
		res  memmap.Resource
		key  string
		item int
		want string
	}{
		{zr, "contact_id", 9, "110 Fire Alarm"}, {zr, "contact_id_bypass", 9, "571 Fire bypass"},
		{zr, "sia_alarm", 9, "FA Fire Alarm"}, {zr, "sia_restore", 9, "FH Fire Alarm Restore"},
		{er, "contact_id", 0, "100 Medical"}, {er, "sia_alarm", 0, "MA Medical Alarm"}, {er, "sia_restore", 0, "MH Medical Alarm Restore"},
		{er, "contact_id", 103, "666 Port Forwarding"}, {er, "sia_alarm", 103, "UN Port Forwarding Failure"},
		{er, "sia_restore", 103, "UP Port Forwarding Success"},
	} {
		f, _ := c.res.Field(c.key)
		if got := label(f, c.item); got != c.want {
			t.Errorf("%s.%s %d = %q, want %q", c.res.Key, c.key, c.item, got, c.want)
		}
		if !f.Writable() || f.Risk == "" {
			t.Errorf("%s.%s: writable %v, risk %q; want writable behind a risk", c.res.Key, c.key, f.Writable(), f.Risk)
		}
	}
	// The last event in the first tables, and where the second ones start.
	f, _ := er.Field("contact_id")
	if f.Addr(102) != 0x1BFC || f.Addr(103) != 0x5950 || f.Addr(116) != 0x595D {
		t.Errorf("event addresses %#x %#x %#x", f.Addr(102), f.Addr(103), f.Addr(116))
	}
	s, _ := er.Field("sia_restore")
	if s.Addr(102) != 0x1D19 || s.Addr(116) != 0x599D {
		t.Errorf("SIA restore addresses %#x %#x", s.Addr(102), s.Addr(116))
	}
}
