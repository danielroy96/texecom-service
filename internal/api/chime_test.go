package api_test

import (
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// Chime, by the Chime key, confirmed from live memory.
func TestChimeUnmapped(t *testing.T) {
	r := start(t, false, "  chime: true")
	if _, out := r.get(t, "/v1/chime"); out["mapped"] != false {
		t.Errorf("chime %v", out)
	}
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 501 || out["code"] != "not_mapped" {
		t.Errorf("set chime unmapped: %d %v", code, out)
	}
	if k := connectKeys(r); len(k) != 0 {
		t.Errorf("%d keys pressed", len(k))
	}
}

func TestChime(t *testing.T) {
	memmap.Elite64.Chime = fakepanel.ChimeAddr // where the simulator keeps it
	t.Cleanup(func() { memmap.Elite64.Chime = 0 })
	r := start(t, false, "  chime: true", "  control: true")
	chime := func() any {
		_, out := r.get(t, "/v1/chime")
		return out["areas"].(map[string]any)["1"]
	}
	if chime() != false {
		t.Fatal("chime starts on")
	}
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 200 || out["changed"] != true {
		t.Fatalf("chime on: %d %v", code, out)
	}
	if chime() != true || !slices.Equal(connectKeys(r), keys("chime")) {
		t.Fatalf("after chime on: %v, keys % x", chime(), connectKeys(r))
	}
	// Already on: nothing pressed.
	if code, out := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 200 || out["changed"] != false {
		t.Errorf("chime on again: %d %v", code, out)
	}
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": false}, token); code != 200 || chime() != false {
		t.Errorf("chime off: %d, now %v", code, chime())
	}
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{}, token); code != 400 {
		t.Errorf("no on: %d", code)
	}
	// Never while set.
	r.call(t, "POST", "/v1/areas/1/arm", map[string]any{"mode": "full"}, token)
	testutil.Eventually(t, 5*time.Second, "armed", func() bool { return areaState(t, r) == "armed_away" })
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 423 {
		t.Errorf("chime while set: %d", code)
	}
	if n := len(connectKeys(r)); n != 2 {
		t.Errorf("%d keys pressed, want 2", n)
	}
}

func TestChimeIsOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/areas/1/chime", map[string]any{"on": true}, token); code != 403 {
		t.Errorf("chime with gateway.chime off: %d", code)
	}
	_, info := r.get(t, "/v1/panel")
	if info["controls"].(map[string]any)["chime"] != false {
		t.Errorf("controls %v", info["controls"])
	}
}
