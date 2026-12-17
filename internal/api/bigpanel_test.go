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

// Settings only derived from Wintex (every model but the Elite 64) are read, but changed only with
// gateway.writes_unverified.
func TestDerivedFieldsNeedWritesUnverified(t *testing.T) {
	elite48 := func(p *fakepanel.Panel) { p.Identity = "Elite 48     ENG->SW V6.06.02LS1" }
	for _, unverified := range []bool{false, true} {
		var extra []string
		if unverified {
			extra = []string{"  writes_unverified: true"}
		}
		r := startPanel(t, elite48, nil, true, extra...)
		_, schema := r.get(t, "/v1/schema")
		if schema["match"] != "exact" {
			t.Fatalf("match %v", schema["match"])
		}
		if w := fieldWritable(t, schema, "zones", "name"); w != unverified {
			t.Errorf("writes_unverified %v: zone name writable %v", unverified, w)
		}
		code, out := r.call(t, "PATCH", "/v1/config/zones/1", map[string]any{"values": map[string]any{"name": "Hall"}}, token)
		if unverified && code != 200 || !unverified && code != 403 {
			t.Errorf("writes_unverified %v: PATCH %d %v", unverified, code, out)
		}
	}
}

// An Elite 64 on firmware the map wasn't verified on: settings are shown, never changed.
func TestCompatibleFirmwareIsReadOnly(t *testing.T) {
	r := startPanel(t, func(p *fakepanel.Panel) { p.Identity = "Elite 64     ENG->SW V6.05.01LS1" }, nil, true)
	_, schema := r.get(t, "/v1/schema")
	if schema["match"] != "compatible" || fieldWritable(t, schema, "zones", "name") {
		t.Errorf("schema: match %v", schema["match"])
	}
	if code, zone := r.get(t, "/v1/config/zones/9"); code != 200 || zone["values"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("zone 9: %d %v", code, zone)
	}
	if code, _ := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall"}}, token); code != 403 {
		t.Errorf("PATCH on compatible firmware: %d", code)
	}
	_, info := r.get(t, "/v1/panel")
	if info["memory_map"].(map[string]any)["match"] != "compatible" {
		t.Errorf("panel %v", info["memory_map"])
	}
}

func fieldWritable(t *testing.T, schema map[string]any, resource, key string) bool {
	t.Helper()
	for _, res := range schema["resources"].([]any) {
		res := res.(map[string]any)
		if res["key"] != resource {
			continue
		}
		for _, f := range res["fields"].([]any) {
			if f := f.(map[string]any); f["key"] == key {
				return f["writable"] == true
			}
		}
	}
	t.Fatalf("no %s.%s in the schema", resource, key)
	return false
}

// The Elite 640's logs hold 16-byte records in its second EEPROM (memmap's logs640): the mandatory
// log's from 0x33A80, its pointer at 0xE98E. And its keypad sessions keep typed codes at 0x249D on.
func TestElite640LogsAndTypedCodes(t *testing.T) {
	r := startPanel(t, func(p *fakepanel.Panel) {
		p.Identity = "Elite 640    ENG->SW V6.06.02LS1"
		mem := make([]byte, 0x40000)
		for i := 0x33A80; i < 0x33A80+500*16; i++ {
			mem[i] = 0xFF
		}
		copy(mem[0x33A80:], []byte{3, 0x42, 0x2C, 0x01, 0x01, 0x10, 0x8C, 0x67, 0x05, 0, 0, 0, 0, 0, 0, 0})
		mem[0xE98E] = 1
		for i := 0x20000; i < 0x20000+5000*16; i++ {
			mem[i] = 0xFF
		}
		copy(mem[0x20000+16*7:], []byte{9, 0x41, 0x58, 0x02, 0x01, 0x10, 0x8C, 0x67, 0, 0, 0, 0, 0, 0, 0, 0x80})
		mem[0xEFFE] = 8
		p.Mem = mem
		copy(p.Live[0x249D:], "2468----")
	}, nil, false)

	code, m := r.get(t, "/v1/log?log=mandatory")
	entries, _ := m["entries"].([]any)
	if code != 200 || len(entries) != 1 {
		t.Fatalf("mandatory log: %d %v", code, m)
	}
	if e := entries[0].(map[string]any); e["parameter"] != float64(300) || e["areas"] != float64(5) {
		t.Errorf("entry %v", e)
	}

	// The system log: slot 7 holds the newest entry, parameter 600 (zone 600), area 64.
	code, sys := r.get(t, "/v1/log")
	entries, _ = sys["entries"].([]any)
	if code != 200 || len(entries) != 1 || entries[0].(map[string]any)["parameter"] != float64(600) {
		t.Errorf("system log: %d %v", code, sys)
	}

	code, out := r.call(t, "POST", "/v1/raw/read", map[string]any{"region": "live", "address": 0x2490, "length": 0x20}, token)
	if code != 200 || len(out["redacted"].([]any)) != 1 || out["data"].(string)[2*0xD:2*0x15] != "0000000000000000" {
		t.Errorf("typed code on the Elite 640: %d %v", code, out)
	}
}
