package api_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

const zone9Name = 0x6090 + 8*32 // zones' name field: Base 0x6090, Stride 32

func setZone9(r *rig, name string) {
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Mem[zone9Name:zone9Name+32], name+strings.Repeat(" ", 32-len(name))) })
}

func configReads(r *rig) (n int) {
	r.panel.Lock(func(p *fakepanel.Panel) { n = p.ConfigReads })
	return n
}

func zone9(t *testing.T, body map[string]any) string {
	t.Helper()
	for _, it := range body["items"].([]any) {
		item := it.(map[string]any)
		if item["number"] == 9.0 {
			return strings.TrimSpace(item["values"].(map[string]any)["name"].(string))
		}
	}
	t.Fatal("no zone 9")
	return ""
}

// configEvents opens /v1/events and passes on its "config" events.
func configEvents(t *testing.T, r *rig) <-chan map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", r.url+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	out := make(chan map[string]any, 8)
	go func() {
		lines := bufio.NewScanner(resp.Body)
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var ev map[string]any
				json.Unmarshal([]byte(data), &ev)
				if ev["type"] == "config" {
					out <- ev
				}
			}
		}
	}()
	return out
}

func waitConfig(t *testing.T, events <-chan map[string]any, resource string) map[string]any {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev["resource"] == resource {
				return ev
			}
		case <-deadline:
			t.Fatalf("no config event for %s", resource)
		}
	}
}

// A page of outputs reads only the outputs' own bytes: they sit in two tables far apart (the
// panel's, and the expanders' near the top of memory), and reading from one to the other was
// 20 KB, 86 requests.
func TestOutputsReadOnlyTheirOwnBytes(t *testing.T) {
	r := start(t, false)
	before := configReads(r)
	code, body := r.get(t, "/v1/config/outputs?fresh=1")
	if code != 200 || len(body["items"].([]any)) == 0 {
		t.Fatalf("outputs: %d %v", code, body["error"])
	}
	if n := configReads(r) - before; n > 16 {
		t.Errorf("%d requests for a page of outputs, want at most 16", n)
	}
	if body["read_at"] == nil {
		t.Error("no read_at")
	}
}

// ?stale=1 answers from the cache at once, even after a change at the keypad made it stale, says
// so, reads the resource again behind the answer, and says which items changed with a "config"
// event. A change the panel logs (here, installer programming ending) has the settings someone
// has looked at read again too, while a dashboard is open.
func TestStaleAnswersAreCheckedBehind(t *testing.T) {
	r := start(t, false)
	events := configEvents(t, r)
	setZone9(r, "Front Door")
	if _, body := r.get(t, "/v1/config/zones"); zone9(t, body) != "Front Door" {
		t.Fatalf("zone 9 %q", zone9(t, body))
	}

	setZone9(r, "Back Door")
	r.mem.Invalidate() // as a change the panel logs does
	before := configReads(r)
	_, body := r.get(t, "/v1/config/zones?stale=1")
	if zone9(t, body) != "Front Door" || body["stale"] != true || body["checking"] != true || body["read_at"] == nil {
		t.Errorf("stale answer: zone 9 %q, stale %v, checking %v, read_at %v", zone9(t, body), body["stale"], body["checking"], body["read_at"])
	}
	if ev := waitConfig(t, events, "zones"); len(ev["items"].([]any)) != 1 || ev["items"].([]any)[0] != 9.0 {
		t.Errorf("config event %v, want zone 9 changed", ev)
	}
	if configReads(r) == before {
		t.Error("nothing was read again behind the stale answer")
	}
	_, body = r.get(t, "/v1/config/zones?stale=1")
	if zone9(t, body) != "Back Door" || body["stale"] != false || body["checking"] != false {
		t.Errorf("after the check: zone 9 %q, stale %v, checking %v", zone9(t, body), body["stale"], body["checking"])
	}

	setZone9(r, "Side Door")
	r.panel.Log(59, 0, 0, 0) // installer programming ended
	if ev := waitConfig(t, events, "zones"); len(ev["items"].([]any)) != 1 {
		t.Errorf("config event after the logged change %v", ev)
	}
	if _, body := r.get(t, "/v1/config/zones?stale=1"); zone9(t, body) != "Side Door" || body["stale"] != false {
		t.Errorf("after the logged change: zone 9 %q, stale %v", zone9(t, body), body["stale"])
	}
}

// After a restart the cache starts from the latest snapshot, so settings show at once while the
// panel isn't taking UDL logins; they're stale until read again.
func TestCacheWarmsFromTheLatestSnapshot(t *testing.T) {
	dir := t.TempDir()
	rigDataDir = dir
	defer func() { rigDataDir = "" }()
	first := startWith(t, fastHistory, false)
	setZone9(first, "Snapshot Door")
	if code, body := first.post(t, "/v1/snapshots", nil); code != 200 && code != 201 {
		t.Fatalf("snapshot: %d %v", code, body)
	}

	r := startPanel(t, func(p *fakepanel.Panel) { p.IgnoreLogins = 1 << 20 }, fastHistory, false)
	testutil.Eventually(t, 5*time.Second, "zones from the snapshot", func() bool {
		code, body := r.get(t, "/v1/config/zones?stale=1")
		return code == 200 && zone9(t, body) == "Snapshot Door" && body["stale"] == true
	})
	if code, _ := r.get(t, "/v1/config/zones"); code == 200 {
		t.Error("a cached (not stale) read was answered from the snapshot")
	}
}

// A change sent from one dashboard is a "config" event for the others.
func TestChangesAreConfigEvents(t *testing.T) {
	r := start(t, true)
	events := configEvents(t, r)
	code, body := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token)
	if code != 200 {
		t.Fatalf("patch: %d %v", code, body["error"])
	}
	if ev := waitConfig(t, events, "zones"); len(ev["items"].([]any)) != 1 || ev["items"].([]any)[0] != 9.0 {
		t.Errorf("config event %v, want zone 9", ev)
	}
}

// Pages that only show settings (the outputs' types and texts, the timers' areas and users, the
// zones on soak test) are served what's cached, however old, and it's read again behind: they
// don't wait on the panel for every zone and user whenever the cache is a minute old. Timed with
// the simulated panel as slow as the real one, where those reads take 2 s or more.
func TestShownSettingsDoNotWaitForThePanel(t *testing.T) {
	for _, path := range []string{"/v1/outputs", "/v1/tests"} {
		r := start(t, false, "  control: true", "  tests: true")
		if code, body := r.get(t, path); code != 200 {
			t.Fatalf("%s: %d %v", path, code, body)
		}
		r.panel.Lock(func(p *fakepanel.Panel) { p.SlowUDL = true })
		r.mem.Invalidate()
		before, asked := configReads(r), time.Now()
		if code, body := r.get(t, path); code != 200 {
			t.Fatalf("%s again: %d %v", path, code, body)
		}
		if took := time.Since(asked); took > time.Second {
			t.Errorf("%s took %v with everything it shows cached", path, took.Round(time.Millisecond))
		}
		testutil.Eventually(t, 5*time.Second, path+" read again behind", func() bool { return configReads(r) > before })
	}
}
