package api_test

import (
	"context"
	"testing"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
)

// An Elite 640's config memory is 256 KB: its user names start at 0x130C8 and its zone text at
// 0x2080 (memmap's family640). Reads, the raw reader and snapshots reach past the Elite 64's 32 KB.
func TestElite640ConfigAbove32K(t *testing.T) {
	r := startPanel(t, func(p *fakepanel.Panel) {
		p.Identity = "Elite 640    ENG->SW V6.06.02LS1"
		mem := make([]byte, 0x40000)
		copy(mem[0x130C8:], "Engineer")
		copy(mem[0x130D0:], "Master  ")
		copy(mem[0x2080:], "Front Door                      ")
		mem[0x0000] = 1 // zone 1: Entry/Exit 1
		p.Mem = mem
	}, fastHistory, false)

	_, panel := r.get(t, "/v1/panel")
	if panel["config_size"] != float64(0x40000) {
		t.Errorf("config_size = %v, want %d", panel["config_size"], 0x40000)
	}

	// Users count from 0 (the engineer), so user 1 is the master, the 640's second name.
	code, user := r.get(t, "/v1/config/users/1")
	if code != 200 || user["values"].(map[string]any)["name"] != "Master" {
		t.Errorf("user 1: %d %v", code, user)
	}
	code, zone := r.get(t, "/v1/config/zones/1")
	if code != 200 || zone["values"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("zone 1: %d %v", code, zone)
	}

	code, raw := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0x130C8, "length": 8}, token)
	if code != 200 || raw["data"] != "456e67696e656572" {
		t.Errorf("raw read above 32 KB: %d %v", code, raw)
	}
	if code, _ := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0x3FFF8, "length": 16}, token); code != 400 {
		t.Errorf("a raw read past 256 KB should be refused, got %d", code)
	}

	snap, _, err := r.keeper.Snapshot(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	_, data, err := r.keeper.Snapshots.Get(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0x40000 || string(data[0x130C8:0x130D0]) != "Engineer" {
		t.Errorf("snapshot: %d bytes, user 1 %q", len(data), data[0x130C8:0x130D0])
	}
}
