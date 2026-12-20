package panel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// The zone details are saved, and the next start comes up on them at once, reading them again
// behind: a zone renamed or taken out meanwhile is announced again, or taken off.
func TestSessionStartsFromSavedZones(t *testing.T) {
	dir := t.TempDir()
	first := startOn(t, testTiming(), fakepanel.New("udl123"), dir)
	first.online(t)
	if n := first.panel.Count(connect.CmdGetZoneDetails); n != fakepanel.Zones {
		t.Errorf("first start asked for %d zones' details, want all %d", n, fakepanel.Zones)
	}
	if _, err := os.Stat(filepath.Join(dir, ZonesFile)); err != nil {
		t.Fatal(err)
	}

	p := fakepanel.New("udl123")
	p.Lock(func(p *fakepanel.Panel) {
		copy(p.Mem[0x6090+32*10:], []byte("Landing         ")) // zone 11 renamed
		p.Mem[0x000+9] = 0                                     // zone 10 no longer used
	})
	r := startOn(t, testTiming(), p, dir)
	b := r.broker
	z10 := "homeassistant/binary_sensor/texecom/zone_010/config"
	z11 := "homeassistant/binary_sensor/texecom/zone_011/config"
	testutil.Eventually(t, wait, "zone 11 renamed", func() bool { return strings.Contains(get(b, z11), "Landing") })
	testutil.Eventually(t, wait, "zone 10 taken off", func() bool { return get(b, z10) == "" })
	if n := p.Count(connect.CmdGetZoneDetails); n != fakepanel.Zones {
		t.Errorf("read %d zones' details behind, want %d", n, fakepanel.Zones)
	}
	// It came up on the saved names, before reading the new ones.
	online, saved, renamed := -1, -1, -1
	for i, m := range b.Published() {
		switch {
		case m[0] == "texecom/status" && m[1] == "online" && online < 0:
			online = i
		case m[0] == z11 && strings.Contains(m[1], "Bedroom") && saved < 0:
			saved = i
		case m[0] == z11 && strings.Contains(m[1], "Landing") && renamed < 0:
			renamed = i
		}
	}
	if saved < 0 || online < 0 || !(saved < online && online < renamed) {
		t.Errorf("announced the saved name at %d, online at %d, the new name at %d", saved, online, renamed)
	}
}

func get(b *testutil.Broker, topic string) string {
	v, _ := b.Get(topic)
	return v
}
