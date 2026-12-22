package api_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

// The archive keeps events after the panel overwrites them.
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

// A change at the keypad shows up as a readable diff.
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
	// It's the whole panel, codes and passwords too, and says so.
	sn, data, err := r.keeper.Snapshots.Get(2)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range [][]byte{[]byte("udl123"), []byte("UNIQUE-ID"), {0x12, 0x34, 0xDD, 0x56, 0x78}} {
		if !bytes.Contains(data, secret) {
			t.Errorf("snapshot is missing % x", secret)
		}
	}
	if !sn.Secrets || newest["secrets"] != true {
		t.Error("the snapshot doesn't say it holds the codes")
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

// Every write is journalled, with the bytes before and after, before it's sent.
func TestWritesAreJournalled(t *testing.T) {
	r := startWith(t, fastHistory, true)
	// An empty journal is an empty list, not null.
	if _, out := r.get(t, "/v1/writes"); out["writes"] == nil {
		t.Fatalf("empty journal: %v", out)
	}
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
	if w["result"] != "sent" {
		t.Errorf("result %v, want sent", w["result"])
	}
	// Its fields, decoded, so the app can show values rather than bytes.
	if v, _ := w["values"].(map[string]any)["name"].(map[string]any); v["old"] != "Front Door" || v["new"] != "Hall door" {
		t.Errorf("decoded values: %v", w["values"])
	}
	// Writing the same value again changes nothing, so it isn't journalled.
	r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token)
	if _, out := r.get(t, "/v1/writes"); len(out["writes"].([]any)) != 1 {
		t.Errorf("an unchanged write was journalled: %v", out)
	}
}

// A write the panel refuses is journalled as failed, and there's nothing to undo.
func TestFailedWritesAreJournalledAsFailed(t *testing.T) {
	r := startWith(t, fastHistory, true)
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseWrites = true })
	if code, _ := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token); code == 200 {
		t.Fatal("a refused write succeeded")
	}
	_, out := r.get(t, "/v1/writes")
	w := out["writes"].([]any)[0].(map[string]any)
	if w["result"] != "failed" || w["error"] == "" {
		t.Fatalf("journal entry: %v", w)
	}
	if code, out := r.call(t, "POST", fmt.Sprintf("/v1/writes/%v/undo", w["id"]), map[string]any{}, token); code != 409 || out["code"] != "not_sent" {
		t.Errorf("undoing a failed write: %d %v", code, out)
	}
}

// A journalled write can be undone, only while the panel still holds what it sent.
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

// A snapshot reads all of config memory, about a minute on the real panel. Reading a log meanwhile
// goes in between the snapshot's reads instead of waiting for the end of it.
func TestLogReadDuringASnapshot(t *testing.T) {
	r := startWith(t, &history.Timing{Every: time.Hour, Retry: time.Second, AfterChange: time.Hour}, false)
	testutil.Eventually(t, 10*time.Second, "the first snapshot", func() bool { return len(r.keeper.Snapshots.List()) > 0 })
	r.panel.Lock(func(p *fakepanel.Panel) { p.SlowUDL = true })
	before := configReads(r)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, _, err := r.keeper.Snapshot(ctx, "test"); done <- err }()
	testutil.Eventually(t, 5*time.Second, "the snapshot under way", func() bool { return configReads(r) > before })
	asked := time.Now()
	code, body := r.get(t, "/v1/log?log=system&fresh=1")
	took := time.Since(asked)
	if len(done) > 0 {
		t.Errorf("the log waited %v, until the snapshot was over", took.Round(time.Millisecond))
	}
	if code != 200 || body["error"] != nil {
		t.Errorf("log: %d %v", code, body["error"])
	}
	cancel()
	<-done
}
