package api_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

var fastHistory = &history.Timing{Every: time.Hour, Retry: 100 * time.Millisecond, AfterChange: 100 * time.Millisecond}

func entriesOf(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, e := range body["entries"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

// Task 01: the archive keeps events after the panel overwrites them.
func TestLogArchive(t *testing.T) {
	r := startWith(t, fastHistory, false)
	testutil.Eventually(t, 5*time.Second, "the first read of the panel's log", func() bool {
		_, lg := r.get(t, "/v1/log")
		return lg["read_at"] != nil && lg["total"] == 3.0
	})
	// An event as it happens: archived from Connect straight away.
	r.panel.Log(31, 0, 2, 1)
	testutil.Eventually(t, 5*time.Second, "the pushed event", func() bool {
		_, lg := r.get(t, "/v1/log")
		return lg["total"] == 4.0
	})
	// The panel goes round its 500 slots: everything it held is overwritten.
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	r.panel.Lock(func(p *fakepanel.Panel) {
		for i := range 500 {
			copy(p.Mem[0x2000+8*i:], append([]byte{83, 0, 3, 1}, fakepanel.Stamp(start.Add(time.Duration(i)*time.Minute))...))
		}
	})
	code, lg := r.get(t, "/v1/log?fresh=1&limit=100")
	if code != 200 || lg["total"] != 504.0 || len(entriesOf(lg)) != 100 || lg["next"] == "" {
		t.Fatalf("after the panel wrapped: %d total %v next %v", code, lg["total"], lg["next"])
	}
	if e := entriesOf(lg)[0]; e["on_panel"] != true || e["panel_time"] != "2027-01-01 08:19:00" {
		t.Errorf("newest %v", e)
	}
	// The old ones are still here, marked as no longer on the panel.
	_, old := r.get(t, "/v1/log?to=2026-12-31")
	es := entriesOf(old)
	if len(es) != 4 {
		t.Fatalf("before 2027: %d entries", len(es))
	}
	for _, e := range es {
		if e["on_panel"] != false {
			t.Errorf("overwritten entry still marked on the panel: %v", e)
		}
	}
	// Paging gets every entry once.
	seen, cursor := 0, ""
	for range 20 {
		_, p := r.get(t, "/v1/log?limit=150&cursor="+cursor)
		seen += len(entriesOf(p))
		if p["next"] == "" {
			break
		}
		cursor = fmt.Sprint(p["next"])
		cursor = urlEscape(cursor)
	}
	if seen != 504 {
		t.Errorf("paged through %d", seen)
	}
	if code, _ := r.get(t, "/v1/log?from=yesterday"); code != 400 {
		t.Errorf("bad from: %d", code)
	}
}

func urlEscape(s string) string {
	return string(bytes.ReplaceAll(bytes.ReplaceAll([]byte(s), []byte(" "), []byte("%20")), []byte("|"), []byte("%7C")))
}

// Task 02: a change at the keypad shows up as a readable diff.
func TestSnapshotsAfterSiteDataChanged(t *testing.T) {
	r := startWith(t, fastHistory, false)
	testutil.Eventually(t, 5*time.Second, "the first snapshot", func() bool {
		_, s := r.get(t, "/v1/snapshots")
		return len(s["snapshots"].([]any)) == 1
	})
	r.panel.Lock(func(p *fakepanel.Panel) {
		copy(p.Mem[0x6090+32*8:], "Hall Door       ")
		p.Mem[0x050+8] = 2 // zone 9 chime 2
	})
	r.panel.Log(100, 0, 0, 0) // Site Data Changed
	var newest map[string]any
	testutil.Eventually(t, 5*time.Second, "a snapshot after the change", func() bool {
		_, s := r.get(t, "/v1/snapshots")
		list := s["snapshots"].([]any)
		newest = list[0].(map[string]any)
		return len(list) == 2
	})
	if newest["reason"] != "site data changed" || newest["id"] != 2.0 {
		t.Errorf("newest %v", newest)
	}
	code, d := r.get(t, "/v1/snapshots/1/diff/2")
	if code != 200 {
		t.Fatalf("diff %d %v", code, d)
	}
	got := map[string]map[string]any{}
	for _, c := range d["changes"].([]any) {
		c := c.(map[string]any)
		if c["resource"] != "zones" || c["number"] != 9.0 {
			t.Errorf("unexpected change %v", c)
		}
		got[c["field"].(string)] = c
	}
	if c := got["name"]; c == nil || c["old"] != "Front Door" || c["new"] != "Hall Door" {
		t.Errorf("name %v", c)
	}
	if c := got["chime"]; c == nil || c["old"] != 0.0 || c["new"] != 2.0 {
		t.Errorf("chime %v", c)
	}
	if u := d["unmapped"].([]any); len(u) != 0 {
		t.Errorf("the log or something else showed as changed: %v", u)
	}
	// Nothing secret is kept.
	_, data, err := r.keeper.Snapshots.Get(2)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range [][]byte{[]byte("udl123"), []byte("UNIQUE-ID"), {0x12, 0x34, 0xDD, 0x56, 0x78}} {
		if bytes.Contains(data, secret) {
			t.Errorf("snapshot holds a secret % x", secret)
		}
	}
	// Taking one by hand with nothing changed keeps none.
	if code, s := r.call(t, "POST", "/v1/snapshots", map[string]any{}, token); code != 200 || s["new"] != false {
		t.Errorf("by hand: %d %v", code, s)
	}
	if code, _ := r.get(t, "/v1/snapshots/1/diff/9"); code != 404 {
		t.Errorf("missing snapshot: %d", code)
	}
}

func TestSnapshotsNeedADataDir(t *testing.T) {
	r := start(t, false)
	if code, _ := r.get(t, "/v1/snapshots"); code != 501 {
		t.Errorf("%d", code)
	}
}

// Task 03: system alerts, and a reset as the keypad would do it.
func TestAlertsAndReset(t *testing.T) {
	r := start(t, false, "  reset: true")
	_, a := r.get(t, "/v1/alerts")
	if area := a["areas"].([]any)[0].(map[string]any); area["reset_required"] != false || len(a["alarms"].([]any)) != 0 {
		t.Fatalf("quiet panel %v", a)
	}
	if a["system_flags"] != "0000000000000000" {
		t.Errorf("system flags %v", a["system_flags"])
	}
	// An earlier alarm, reset; then a new one on zone 9.
	r.panel.Log(45, 5, 0, 1)
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	r.panel.AlarmLog(1, 1, 3, 9, 1, time.Now().Add(time.Minute))
	_, a = r.get(t, "/v1/alerts")
	area := a["areas"].([]any)[0].(map[string]any)
	alarms := a["alarms"].([]any)
	if area["reset_required"] != true || area["resettable"] != true || len(alarms) != 1 ||
		alarms[0].(map[string]any)["parameter"] != 9.0 || a["last_reset"] == nil {
		t.Fatalf("after an alarm: %v", a)
	}

	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "not_resettable" {
		t.Errorf("reset while set: %d %v", code, body)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed, p.EngineerReset = false, true })
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "refused" {
		t.Errorf("engineer reset: %d %v", code, body)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.EngineerReset = false })
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 200 {
		t.Fatalf("reset: %d %v", code, body)
	}
	_, a = r.get(t, "/v1/alerts")
	if area := a["areas"].([]any)[0].(map[string]any); area["reset_required"] != false || len(a["alarms"].([]any)) != 0 {
		t.Errorf("after the reset: %v", a)
	}
	if code, body := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 409 || body["code"] != "not_resettable" {
		t.Errorf("reset with nothing to reset: %d %v", code, body)
	}
	if code, _ := r.call(t, "POST", "/v1/areas/9/reset", map[string]any{}, token); code != 404 {
		t.Errorf("area 9: %d", code)
	}
}

func TestResetOffByDefault(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	if code, _ := r.call(t, "POST", "/v1/areas/1/reset", map[string]any{}, token); code != 403 {
		t.Errorf("%d", code)
	}
	if r.panel.Count(connect.CmdResetAreas) != 0 {
		t.Error("the panel got a reset")
	}
}

// Task 04: the panel's clock, and setting it.
func TestClock(t *testing.T) {
	r := start(t, false, "  clock: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.ClockOffset = 90 * time.Second })
	code, c := r.get(t, "/v1/clock")
	if d := c["drift_seconds"].(float64); code != 200 || d < 89 || d > 91 || c["settable"] != true {
		t.Fatalf("clock %d %v", code, c)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	if code, _ := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 423 {
		t.Errorf("set while armed: %d", code)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	code, c = r.call(t, "POST", "/v1/clock", map[string]any{}, token)
	if d := c["drift_seconds"].(float64); code != 200 || d < -1 || d > 1 || c["drift_before_seconds"].(float64) < 89 {
		t.Fatalf("after setting: %d %v", code, c)
	}
	if n := r.panel.Count(connect.CmdSetDateTime); n != 1 {
		t.Errorf("set %d times", n)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseClock = true })
	if code, body := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 409 {
		t.Errorf("refused: %d %v", code, body)
	}
}

func TestClockSettingOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, c := r.get(t, "/v1/clock"); code != 200 || c["settable"] != false {
		t.Errorf("read: %d %v", code, c)
	}
	if code, _ := r.call(t, "POST", "/v1/clock", map[string]any{}, token); code != 403 {
		t.Errorf("set: %d", code)
	}
}

// Task 12: every write is journalled, with the bytes before and after, before it's sent.
func TestWritesAreJournalled(t *testing.T) {
	r := startWith(t, fastHistory, true)
	code, _ := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{
		"values": map[string]any{"name": "Hall door"}, "expect": map[string]any{"name": "Front Door"}, "by": "test"}, token)
	if code != 200 {
		t.Fatalf("write: %d", code)
	}
	_, out := r.get(t, "/v1/writes")
	ws := out["writes"].([]any)
	if len(ws) != 1 {
		t.Fatalf("journal: %v", out)
	}
	w := ws[0].(map[string]any)
	if w["resource"] != "zones" || w["number"] != 9.0 || w["by"] != "test" ||
		!strings.HasPrefix(w["old"].(string), "46726f6e7420446f6f72") || // "Front Door"
		!strings.HasPrefix(w["new"].(string), "48616c6c20646f6f72") { // "Hall door"
		t.Errorf("journal entry: %v", w)
	}
	// Writing the same value again changes nothing, so it isn't journalled.
	r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token)
	if _, out := r.get(t, "/v1/writes"); len(out["writes"].([]any)) != 1 {
		t.Errorf("an unchanged write was journalled: %v", out)
	}
}

// Task 12: a journalled write can be undone, only while the panel still holds what it sent.
func TestUndoAWrite(t *testing.T) {
	r := startWith(t, fastHistory, true)
	if code, _ := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token); code != 200 {
		t.Fatalf("write: %d", code)
	}
	code, out := r.call(t, "POST", "/v1/writes/1/undo", map[string]any{"by": "test"}, token)
	if code != 200 {
		t.Fatalf("undo: %d %v", code, out)
	}
	if _, item := r.get(t, "/v1/config/zones/9?fresh=1"); item["values"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("after the undo: %v", item["values"])
	}
	_, j := r.get(t, "/v1/writes")
	ws := j["writes"].([]any)
	if len(ws) != 2 || ws[0].(map[string]any)["undo_of"] != 1.0 || ws[0].(map[string]any)["by"] != "test" {
		t.Errorf("journal: %v", ws)
	}
	// Undoing it again: the panel no longer holds what write 1 sent.
	if code, out := r.call(t, "POST", "/v1/writes/1/undo", map[string]any{}, token); code != 409 || out["code"] != "changed_since" {
		t.Errorf("second undo: %d %v", code, out)
	}
	if code, _ := r.call(t, "POST", "/v1/writes/99/undo", map[string]any{}, token); code != 404 {
		t.Errorf("no such write: %d", code)
	}
}
