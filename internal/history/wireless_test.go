package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWirelessHistoryIsKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wireless.jsonl")
	old := time.Now().Add(-WirelessKeep - time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(path, []byte(`{"at":"`+old+`","zones":{"9":{"signal":50}}}`+"\n"+`{"at":"2026-`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := OpenWireless(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !w.Last().IsZero() {
		t.Errorf("kept a sample past its time: %v", w.Last())
	}
	signal, temp := 84, 0
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 3 {
		err := w.Add(WirelessSample{At: now.Add(time.Duration(i-2) * time.Hour), Zones: map[int]WirelessReading{9: {Signal: &signal, Temperature: &temp}, 12: {}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	w.Close()

	if w, err = OpenWireless(dir); err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := w.Since(now.Add(-90 * time.Minute))
	if len(got) != 2 || !w.Last().Equal(now) {
		t.Fatalf("%d samples, last %v", len(got), w.Last())
	}
	r := got[1].Zones[9]
	if r.Signal == nil || *r.Signal != 84 || r.Temperature == nil || *r.Temperature != 0 {
		t.Errorf("zone 9 %+v", r) // 0 °C is a reading, not a missing one
	}
	if data, _ := os.ReadFile(path); strings.Count(string(data), "\n") != 3 {
		t.Errorf("file:\n%s", data)
	}
}
