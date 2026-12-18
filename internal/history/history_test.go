package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/udl"
)

func ev(code int, at string) connect.LogEvent {
	return connect.LogEvent{Code: code, Name: connect.LogEventName(code), Parameter: 2, Areas: 1, Timestamp: at}
}

func recs(evs ...connect.LogEvent) []Record {
	out := make([]Record, len(evs))
	for i, e := range evs {
		out[i] = Record{i, e}
	}
	return out
}

func TestMergeKeepsWhatThePanelForgets(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenLogs(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := ev(37, "2026-12-01 08:00:00"), ev(31, "2026-12-01 17:00:00"), ev(83, "2026-12-02 08:00:00")
	if n, _ := l.Merge("system", recs(a, b), nil); n != 2 {
		t.Fatalf("first read added %d", n)
	}
	// Pushed as it happened, then found on the panel: one entry, not two.
	if err := l.Add("system", c, false, ""); err != nil {
		t.Fatal(err)
	}
	// The panel has overwritten a; c is there, and so (twice, in the same second) is d.
	d := ev(53, "2026-12-02 09:00:00")
	if n, _ := l.Merge("system", recs(b, c, d, d), nil); n != 2 {
		t.Fatalf("second read added %d, want the two d's", n)
	}
	page := l.Find(Query{Log: "system"})
	if page.Total != 5 {
		t.Fatalf("archive holds %d entries, want 5: %+v", page.Total, page.Entries)
	}
	if page.Entries[0].PanelTime != d.Timestamp || page.Entries[4].Code != 37 {
		t.Errorf("not newest first: %+v", page.Entries)
	}
	if on := page.Entries[4].OnPanel; on == nil || *on {
		t.Errorf("a should be archived only, on_panel %v", on)
	}
	if on := page.Entries[2].OnPanel; on == nil || !*on {
		t.Errorf("c is still on the panel, on_panel %v", on)
	}

	// A restart keeps everything, and reading the panel again adds nothing.
	l.Close()
	l, err = OpenLogs(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if n, _ := l.Merge("system", recs(b, c, d, d), nil); n != 0 {
		t.Errorf("after a restart the same read added %d", n)
	}
	if got := l.Find(Query{Log: "system"}).Total; got != 5 {
		t.Errorf("after restart: %d entries", got)
	}
	// Other logs are kept apart.
	if got := l.Find(Query{Log: "alarm"}).Total; got != 0 {
		t.Errorf("alarm log: %d", got)
	}
}

func TestFindPagesAndFilters(t *testing.T) {
	l, err := OpenLogs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var rs []connect.LogEvent
	for d := 1; d <= 9; d++ {
		rs = append(rs, ev(31, "2026-12-0"+string(rune('0'+d))+" 12:00:00"))
	}
	l.Merge("system", recs(rs...), nil)
	seen := 0
	cursor := ""
	for range 10 {
		p := l.Find(Query{Log: "system", Limit: 4, Cursor: cursor})
		seen += len(p.Entries)
		if p.Next == "" {
			break
		}
		cursor = p.Next
	}
	if seen != 9 {
		t.Errorf("paged through %d, want 9", seen)
	}
	p := l.Find(Query{Log: "system", From: "2026-12-03", To: "2026-12-05"})
	if p.Total != 3 || p.Entries[0].PanelTime != "2026-12-05 12:00:00" {
		t.Errorf("date range: %+v", p)
	}
	if p := l.Find(Query{Log: "system", Codes: []int{45}}); p.Total != 0 {
		t.Errorf("codes filter: %d", p.Total)
	}
}

func TestTruncatedLineIsSkipped(t *testing.T) {
	dir := t.TempDir()
	l, _ := OpenLogs(dir)
	l.Add("system", ev(31, "2026-12-01 08:00:00"), false, "")
	l.Close()
	f, _ := os.OpenFile(filepath.Join(dir, "log.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":2,"log":"sys`)
	f.Close()
	l, err := OpenLogs(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Add("system", ev(31, "2026-12-01 09:00:00"), false, "")
	if got := l.Find(Query{Log: "system"}).Total; got != 2 {
		t.Errorf("%d entries", got)
	}
}

func TestSnapshotsAndDiff(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenSnapshots(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := memmap.Elite64
	a := make([]byte, udl.ConfigSize)
	copy(a[0x6090+32*8:], "Front Door                      ") // zone 9's text
	a[8] = 1                                                  // zone 9: entry/exit 1
	first, added, err := s.Add(a, "service started", "Elite 64", "V6.06.02")
	if err != nil || !added || first.ID != 1 {
		t.Fatalf("first: %+v %v %v", first, added, err)
	}
	if _, added, _ := s.Add(a, "daily", "Elite 64", "V6.06.02"); added {
		t.Error("an unchanged snapshot was kept")
	}
	// Only the panel's own diagnostics changed: masked like the keeper does, nothing new.
	noisy := append([]byte(nil), a...)
	noisy[0x5530] = 0x7F
	Mask(noisy, m.LogRanges())
	if _, added, _ := s.Add(noisy, "daily", "Elite 64", "V6.06.02"); added {
		t.Error("a change to the Ricochet diagnostics made a new snapshot")
	}
	b := append([]byte(nil), a...)
	copy(b[0x6090+32*8:], "Hall Door                       ")
	b[0x050+8] = 2      // zone 9 chime 2
	b[0x7F00] = 0xAB    // nothing maps this
	b[0x2000+16] = 0x11 // the system log: ignored
	b[0x5520] = 0x22    // Ricochet diagnostics: volatile, ignored
	second, added, _ := s.Add(b, "site data changed", "Elite 64", "V6.06.02")
	if !added || second.ID != 2 {
		t.Fatalf("second: %+v", second)
	}
	s, _ = OpenSnapshots(dir) // survives a restart
	if got := s.List(); len(got) != 2 || got[0].ID != 2 {
		t.Fatalf("list %+v", got)
	}
	_, da, _ := s.Get(1)
	_, db, _ := s.Get(2)
	d := Compare(m, m.LogRanges(), da, db)
	byField := map[string]FieldChange{}
	for _, c := range d.Changes {
		byField[c.Field] = c
		if c.Resource != "zones" || c.Number != 9 {
			t.Errorf("unexpected change %+v", c)
		}
	}
	if c := byField["name"]; c.Old != "Front Door" || c.New != "Hall Door" || c.Item != "Hall Door" {
		t.Errorf("name change %+v", c)
	}
	if c := byField["chime"]; c.Old != 0 || c.New != 2 {
		t.Errorf("chime change %+v", c)
	}
	if len(d.Unmapped) != 1 || d.Unmapped[0].Address != 0x7F00 || d.Unmapped[0].New != "ab" {
		t.Errorf("unmapped %+v", d.Unmapped)
	}
}

func TestActivitySurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenActivity(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	a.Record(10, true, "active", at)
	a.Record(10, true, "active", at.Add(time.Second)) // still active: not a new activation
	a.Record(10, false, "secure", at.Add(2*time.Second))
	a.Record(10, true, "active", at.Add(3*time.Second))
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	b, err := OpenActivity(dir)
	if err != nil {
		t.Fatal(err)
	}
	since, zones := b.Get()
	z := zones[10]
	if z.Count != 2 || !z.LastActive.Equal(at.Add(3*time.Second)) || !since.Equal(func() time.Time { s, _ := a.Get(); return s }()) {
		t.Errorf("after a restart: %+v since %v", z, since)
	}
}
