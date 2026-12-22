package api_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/testutil"
	"github.com/danielroy96/texecom-service/internal/wintex"
)

// post sends a file as the body.
func (r *rig) post(t *testing.T, path string, body []byte) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", r.url+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if r.haToken != "" {
		req.Header.Set(api.UserTokenHeader, r.haToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func waitForSnapshot(t *testing.T, r *rig) {
	t.Helper()
	testutil.Eventually(t, 5*time.Second, "the first snapshot", func() bool {
		_, s := r.get(t, "/v1/snapshots")
		return len(s["snapshots"].([]any)) >= 1
	})
}

// panelImage is the fake panel's config memory, changed by edit.
func panelImage(r *rig, edit func([]byte)) []byte {
	var img []byte
	r.panel.Lock(func(p *fakepanel.Panel) { img = bytes.Clone(p.Mem[:0x8000]) })
	edit(img)
	return img
}

// A Wintex file is compared with the panel, and what differs is put back, only through the
// fields PATCH may write, risky ones only once confirmed.
func TestCompareAndRestoreAWintexFile(t *testing.T) {
	r := startWith(t, fastHistory, true)
	waitForSnapshot(t, r)
	img := panelImage(r, func(m []byte) {
		copy(m[0x6090+32*8:], "Hall door       ")      // zone 9's name
		m[0x167D] = 8                                  // com port 2: Crestron (risky)
		copy(m[0x4190+3*2:], []byte{0x97, 0x53, 0xDD}) // user 2's code: gateway.codes is off
	})
	file := (&wintex.TDF{Key: 3, FilePassword: "1234", Image: img}).Bytes()
	code, cmp := r.post(t, "/v1/backups/compare?name=Shop.tdf", file)
	if code != 200 {
		t.Fatalf("compare: %d %v", code, cmp)
	}
	for _, c := range cmp["changes"].([]any) {
		if c := c.(map[string]any); c["resource"] == "users" && (c["field"] != "code" || c["old"] != "2468" || c["new"] != "9753") {
			t.Errorf("user 2: %v", c)
		}
	}
	if held := cmp["held"].([]any); len(held) != 1 || held[0].(map[string]any)["reason"] != "codes off" {
		t.Errorf("held %v", held)
	}
	plan := cmp["plan"].([]any)
	var zone, risky map[string]any
	for _, p := range plan {
		p := p.(map[string]any)
		if p["resource"] == "zones" && p["number"] == 9.0 {
			zone = p
		}
		if p["risks"] != nil {
			risky = p
		}
	}
	if len(plan) != 2 || zone == nil || risky == nil {
		t.Fatalf("plan %v", plan)
	}
	if zone["values"].(map[string]any)["name"] != "Hall door" || zone["expect"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("zone 9 %v", zone)
	}

	// Not confirmed: nothing is written.
	code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan}, token)
	if code != 428 || out["code"] != "confirm_risk" {
		t.Fatalf("unconfirmed: %d %v", code, out)
	}
	if writes(t, r) != 0 {
		t.Fatal("written before the risk was confirmed")
	}
	// The alarm set: refused.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	if code, _ := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan, "confirm_risk": true}, token); code != 423 {
		t.Fatalf("while armed: %d", code)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	testutil.Eventually(t, 5*time.Second, "unset", func() bool {
		_, st := r.get(t, "/v1/state")
		return st["areas"].(map[string]any)["1"].(map[string]any)["state"] == "disarmed"
	})

	code, out = r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan, "confirm_risk": true, "by": "test"}, token)
	if code != 200 || len(out["done"].([]any)) != 2 {
		t.Fatalf("restore: %d %v", code, out)
	}
	var com2 byte
	var code2 []byte
	r.panel.Lock(func(p *fakepanel.Panel) { com2, code2 = p.Mem[0x167D], bytes.Clone(p.Mem[0x4196:0x4199]) })
	if _, z := r.get(t, "/v1/config/zones/9?fresh=1"); z["values"].(map[string]any)["name"] != "Hall door" || com2 != 8 {
		t.Errorf("after: zone 9 %v, com 2 %d", z["values"].(map[string]any)["name"], com2)
	}
	if !bytes.Equal(code2, []byte{0x24, 0x68, 0xDD}) {
		t.Error("a user code was written with gateway.codes off")
	}
	if n := writes(t, r); n != 2 {
		t.Errorf("%d writes journalled", n)
	}
	// The same plan again: the panel no longer holds what it expects.
	code, out = r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan, "confirm_risk": true}, token)
	if code != 409 || out["stopped_at"] != 0.0 {
		t.Errorf("again: %d %v", code, out)
	}
}

// A file for another model or firmware isn't compared.
func TestCompareRefusesAnotherPanelsFile(t *testing.T) {
	r := startWith(t, fastHistory, false)
	waitForSnapshot(t, r)
	def := (&wintex.TDF{Image: panelImage(r, func([]byte) {})}).Bytes()
	for _, name := range []string{"PE48_V6_ENG.def", "PE64_V4_ENG.def"} {
		if code, out := r.post(t, "/v1/backups/compare?name="+name, def); code != 422 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := r.post(t, "/v1/backups/compare?name=PE64_V6_ENG.def", def); code != 200 || out["file"].(map[string]any)["kind"] != "def" {
		t.Errorf("its own defaults: %d %v", code, out)
	}
	if code, _ := r.post(t, "/v1/backups/compare", (&wintex.TDF{Image: make([]byte, 0x10000)}).Bytes()); code != 422 {
		t.Errorf("a 64 KB image: %d", code)
	}
	if code, _ := r.post(t, "/v1/backups/compare", []byte("not a backup")); code != 422 {
		t.Errorf("junk: %d", code)
	}
	cif := (&wintex.CIF{Ref: "X", PanelType: 0x0D, Version: "6.06"}).Bytes()
	if code, out := r.post(t, "/v1/backups/compare", account(t, map[string][]byte{"X.cif": cif, "X.tdf": def})); code != 422 {
		t.Errorf("an Elite 24 account: %d %v", code, out)
	}
}

// A snapshot exports as a Wintex account that reads back as the same settings.
func TestExportForWintex(t *testing.T) {
	r := startWith(t, fastHistory, false)
	waitForSnapshot(t, r)
	req, _ := http.NewRequest("GET", r.url+"/v1/snapshots/1/wintex", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		files[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range files {
			yield(n)
		}
	})
	if !slices.Equal(names, []string{"README.txt", "Snapshot1.cif", "Snapshot1.tdf"}) {
		t.Fatalf("files %v", names)
	}
	c, err := wintex.ReadCIF(files["Snapshot1.cif"])
	if err != nil || c.Ref != "Snapshot1" || c.PanelType != 0x13 || c.Version != "6.06" || c.UDLPassword != "udl123" || c.FilePassword != "" {
		t.Errorf("cif %+v %v", c, err)
	}
	tdf, err := wintex.ReadTDF(files["Snapshot1.tdf"])
	if err != nil || len(tdf.Image) != 0x8000 || tdf.FilePassword != "" {
		t.Fatalf("tdf %v", err)
	}
	// The whole of config memory but the logs: codes, tags, passwords, keys and PINs.
	want := panelImage(r, func([]byte) {})
	for _, s := range [][2]int{{0x1668, 0x1678}, {0x4190, 0x4226 + 50*4}, {0x5300, 0x5320 + 50*4}, {0x5CF4, 0x5D14}, {0x5E49, 0x5E62}, {0x72C4, 0x72D4}} {
		if !bytes.Equal(tdf.Image[s[0]:s[1]], want[s[0]:s[1]]) {
			t.Errorf("%#x-%#x isn't in the export", s[0], s[1])
		}
	}
	if !bytes.Contains(files["README.txt"], []byte("KEEP IT PRIVATE")) {
		t.Error("the note doesn't say it holds codes")
	}
	// Back in, it's the same settings.
	code, out := r.post(t, "/v1/backups/compare?name=Snapshot1.zip", b)
	if code != 200 || len(out["changes"].([]any)) != 0 || out["file"].(map[string]any)["model"] != "Elite 64" {
		t.Errorf("compared back: %d %v", code, out)
	}
}

func writes(t *testing.T, r *rig) int {
	_, j := r.get(t, "/v1/writes")
	ws, _ := j["writes"].([]any)
	return len(ws)
}

func account(t *testing.T, files map[string][]byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, d := range files {
		w, _ := zw.Create(n)
		w.Write(d)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Compare sees the app's own writes since the latest snapshot (from the journal), and a restore's
// writes undo together.
func TestRestoreUndoesAsOneAndCompareSeesItsWrites(t *testing.T) {
	r := startWith(t, fastHistory, true)
	waitForSnapshot(t, r)
	img := panelImage(r, func(m []byte) {
		copy(m[0x6090+32*8:], "Hall door       ") // zone 9's name
		copy(m[0x6090+32*9:], "Back door       ") // zone 10's
	})
	file := (&wintex.TDF{Key: 3, FilePassword: "1234", Image: img}).Bytes()
	_, cmp := r.post(t, "/v1/backups/compare?name=Shop.tdf", file)
	plan := cmp["plan"].([]any)
	if len(plan) != 2 {
		t.Fatalf("plan %v", plan)
	}
	// In two parts, as the app sends a long plan: the second continues the first's group.
	code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan[:1], "by": "test"}, token)
	group, _ := out["group"].(string)
	if code != 200 || group == "" {
		t.Fatalf("restore: %d %v", code, out)
	}
	code, out = r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan[1:], "by": "test", "group": group}, token)
	if code != 200 || out["group"] != group {
		t.Fatalf("restore, part 2: %d %v (group %s)", code, out, group)
	}
	// Straight after (no new snapshot yet): nothing left to put back.
	if code, cmp := r.post(t, "/v1/backups/compare?name=Shop.tdf", file); code != 200 || len(cmp["plan"].([]any)) != 0 {
		t.Errorf("compare after the restore: %d, plan %v", code, cmp["plan"])
	}
	if code, out := r.call(t, "POST", "/v1/writes/undo-group", map[string]any{"group": group, "by": "test"}, token); code != 200 || len(out["undone"].([]any)) != 2 {
		t.Fatalf("undo the restore: %d %v", code, out)
	}
	if code, cmp := r.post(t, "/v1/backups/compare?name=Shop.tdf", file); code != 200 || len(cmp["plan"].([]any)) != 2 {
		t.Errorf("compare after undo: %d, plan %v", code, cmp["plan"])
	}
	for z, want := range map[string]string{"9": "Front Door", "10": "Back Door"} {
		if _, item := r.get(t, "/v1/config/zones/"+z+"?fresh=1"); item["values"].(map[string]any)["name"] == "Hall door" || item["values"].(map[string]any)["name"] == "Back door" {
			t.Errorf("zone %s after undo: %v (want %s)", z, item["values"].(map[string]any)["name"], want)
		}
	}
	if code, _ := r.call(t, "POST", "/v1/writes/undo-group", map[string]any{"group": group}, token); code != 404 {
		t.Errorf("undo it again: %d", code)
	}
}

// A refused Undo has its own journal entry. It didn't put the original
// value back, so a retry must still check and undo the original write.
func TestRetryRestoreUndoAfterRefusal(t *testing.T) {
	r := startWith(t, fastHistory, true)
	waitForSnapshot(t, r)
	plan := []map[string]any{{
		"resource": "zones", "number": 9,
		"values": map[string]any{"name": "Hall door"},
		"expect": map[string]any{"name": "Front Door"},
	}}
	code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan}, token)
	if code != 200 || out["group"] == nil {
		t.Fatalf("restore: %d %v", code, out)
	}
	body := map[string]any{"group": out["group"]}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseWrites = true })
	if code, out := r.call(t, "POST", "/v1/writes/undo-group", body, token); code == 200 || out["stopped_at"] != 0.0 {
		t.Fatalf("refused undo: %d %v", code, out)
	}
	_, log := r.get(t, "/v1/writes")
	attempt := log["writes"].([]any)[0].(map[string]any)
	if attempt["result"] != "failed" || attempt["undo_of"] != 1.0 {
		t.Fatalf("failed attempt: %v", attempt)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseWrites = false })
	code, out = r.call(t, "POST", "/v1/writes/undo-group", body, token)
	if code != 200 || !slices.Equal(out["undone"].([]any), []any{1.0}) {
		t.Fatalf("retry: %d %v", code, out)
	}
	if _, item := r.get(t, "/v1/config/zones/9?fresh=1"); item["values"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("after retry: %v", item["values"])
	}
	if code, _ := r.call(t, "POST", "/v1/writes/undo-group", body, token); code != 404 {
		t.Errorf("already undone: %d", code)
	}
}

// A single item's fields can be separate writes. Keep the group when the
// first one reached the panel, even if there are no complete items yet.
func TestRestoreStopsPartwayThroughFirstItem(t *testing.T) {
	r := startWith(t, fastHistory, true)
	waitForSnapshot(t, r)
	_, item := r.get(t, "/v1/config/zones/9?fresh=1")
	values := item["values"].(map[string]any)
	chime := int(values["chime"].(float64))
	plan := []map[string]any{{
		"resource": "zones", "number": 9,
		"values": map[string]any{"chime": (chime + 1) % 4, "name": "Hall door"},
		"expect": map[string]any{"chime": chime, "name": values["name"]},
	}}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseWritesAfter = 1 })
	code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan}, token)
	group, _ := out["group"].(string)
	if code == 200 || out["stopped_at"] != 0.0 || group == "" || len(out["done"].([]any)) != 0 || !slices.Equal(out["written"].([]any), []any{"chime"}) {
		t.Fatalf("stopped restore: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.RefuseWritesAfter = 0 })
	code, out = r.call(t, "POST", "/v1/writes/undo-group", map[string]any{"group": group}, token)
	if code != 200 || !slices.Equal(out["undone"].([]any), []any{1.0}) {
		t.Fatalf("undo: %d %v", code, out)
	}
	_, after := r.get(t, "/v1/config/zones/9?fresh=1")
	for _, key := range []string{"name", "chime"} {
		if got := after["values"].(map[string]any)[key]; got != values[key] {
			t.Errorf("%s after undo: got %v, want %v", key, got, values[key])
		}
	}
}

// secretsRig is a panel with codes on, a snapshot taken, and the UDL password udl123.
func secretsRig(t *testing.T) *rig {
	t.Helper()
	r := startWith(t, fastHistory, true, "  codes: true")
	waitForSnapshot(t, r)
	return r
}

func compare(t *testing.T, r *rig, path string, file []byte) (plan, held []any, out map[string]any) {
	t.Helper()
	code, out := r.post(t, "/v1/backups/compare"+path, file)
	if code != 200 {
		t.Fatalf("compare: %d %v", code, out)
	}
	return out["plan"].([]any), out["held"].([]any), out
}

// A backup puts lost codes, tags and the UDL password back, and the restore undoes.
func TestRestorePutsSecretsBack(t *testing.T) {
	r := secretsRig(t)
	want := panelImage(r, func([]byte) {})
	// The panel loses its codes and tags.
	r.panel.Lock(func(p *fakepanel.Panel) {
		copy(p.Mem[0x4190+3*2:], []byte{0xFF, 0xEE, 0xDD})
		copy(p.Mem[0x4226+4*2:], []byte{0xFF, 0xFF, 0xFF, 0xFF})
		copy(p.Mem[0x4190:], []byte{0x99, 0x99, 0xDD}) // the engineer's changed
	})
	r.panel.Log(100, 0, 0, 0)
	testutil.Eventually(t, 5*time.Second, "a snapshot after the change", func() bool {
		_, s := r.get(t, "/v1/snapshots")
		return len(s["snapshots"].([]any)) == 2
	})
	lost := panelImage(r, func([]byte) {})
	plan, held, cmp := compare(t, r, "?snapshot=1", nil)
	if len(plan) != 2 || len(held) != 0 || cmp["file"].(map[string]any)["secrets"] != true {
		t.Fatalf("plan %v, held %v", plan, held)
	}
	// Who can disarm changes, so it must be confirmed.
	if code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan}, token); code != 428 {
		t.Fatalf("unconfirmed: %d %v", code, out)
	}
	code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan, "confirm_risk": true}, token)
	if code != 200 {
		t.Fatalf("restore: %d %v", code, out)
	}
	if got := panelImage(r, func([]byte) {}); !bytes.Equal(got[0x4190:0x4226+200], want[0x4190:0x4226+200]) {
		t.Error("the codes and tags aren't as they were")
	}
	_, j := r.get(t, "/v1/writes")
	for _, w := range j["writes"].([]any) {
		if w.(map[string]any)["secret"] != true {
			t.Errorf("not marked secret: %v", w)
		}
	}
	if code, out := r.call(t, "POST", "/v1/writes/undo-group", map[string]any{"group": out["group"]}, token); code != 200 {
		t.Fatalf("undo: %d %v", code, out)
	}
	if got := panelImage(r, func([]byte) {}); !bytes.Equal(got[0x4190:0x4226+200], lost[0x4190:0x4226+200]) {
		t.Error("the undo didn't put back what the restore replaced")
	}
}

// A backup made without secrets (a snapshot or export from before they were kept) holds zeros
// there. They must never be taken for "no code".
func TestABackupWithoutSecretsClearsNothing(t *testing.T) {
	r := secretsRig(t)
	img := panelImage(r, func(m []byte) {
		for _, s := range [][2]int{{0x1668, 0x1678}, {0x4190, 0x4226 + 50*4}, {0x5300, 0x5320 + 50*4}, {0x5CF4, 0x5D14}, {0x5E49, 0x5E62}, {0x72C4, 0x72D4}} {
			clear(m[s[0]:s[1]])
		}
		copy(m[0x4000+8*2:], "Alexa   ") // user 2's name, a real change to the same item
	})
	plan, held, cmp := compare(t, r, "?name=Old.tdf", (&wintex.TDF{Image: img}).Bytes())
	if cmp["file"].(map[string]any)["secrets"] != false || cmp["unmapped"] != 0.0 {
		t.Errorf("file %v, unmapped %v", cmp["file"], cmp["unmapped"])
	}
	for _, x := range slices.Concat(cmp["changes"].([]any), held) {
		if f := x.(map[string]any)["field"]; f == "code" || f == "tag" || f == "keyfob" || f == "udl_password" || f == "gprs_password" {
			t.Errorf("a missing secret was compared: %v", x)
		}
	}
	for _, p := range plan {
		for key := range p.(map[string]any)["values"].(map[string]any) {
			if key == "code" || key == "tag" || key == "udl_password" {
				t.Errorf("the plan would clear %s: %v", key, p)
			}
		}
	}
	// Even asked for outright, the engineer's and master's codes are never cleared.
	for _, u := range []int{0, 1} {
		ask := []map[string]any{{"resource": "users", "number": u, "values": map[string]any{"code": ""}}}
		if code, _ := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": ask, "confirm_risk": true}, token); code != 403 {
			t.Errorf("clear user %d's code: %d", u, code)
		}
	}
}

// Wintex's factory defaults hold the factory's codes: never offered.
func TestFactoryDefaultsLeaveSecretsAlone(t *testing.T) {
	r := secretsRig(t)
	img := panelImage(r, func(m []byte) {
		copy(m[0x4190+3*2:], []byte{0xFF, 0xEE, 0xDD})
		copy(m[0x1668:], "                ")
		m[0x050+8] = 2 // zone 9 chime
	})
	plan, held, _ := compare(t, r, "?name=PE64_V6_ENG.def", (&wintex.TDF{Image: img}).Bytes())
	if len(plan) != 1 || plan[0].(map[string]any)["resource"] != "zones" || len(held) != 0 {
		t.Errorf("plan %v, held %v", plan, held)
	}
}

// The UDL password goes last, and only over the one the service logs in with.
func TestRestoreTheUDLPassword(t *testing.T) {
	r := secretsRig(t)
	file := func(pw string) []byte {
		return (&wintex.TDF{Image: panelImage(r, func(m []byte) {
			copy(m[0x1668:], (pw + "                ")[:16])
			copy(m[0x4190+3*2:], []byte{0x97, 0x53, 0xDD})
		})}).Bytes()
	}
	// Too short to log in with: held.
	if _, held, _ := compare(t, r, "?name=A.tdf", file("abc")); len(held) != 1 || held[0].(map[string]any)["reason"] != "unreadable" {
		t.Errorf("held %v", held)
	}
	plan, _, _ := compare(t, r, "?name=A.tdf", file("other-pass"))
	if len(plan) != 2 || plan[1].(map[string]any)["resource"] != "comms" {
		t.Fatalf("plan %v", plan)
	}
	if code, out := r.call(t, "POST", "/v1/backups/restore", map[string]any{"plan": plan, "confirm_risk": true}, token); code != 200 {
		t.Fatalf("restore: %d %v", code, out)
	}
	if got := panelImage(r, func([]byte) {}); string(got[0x1668:0x1678]) != "other-pass      " {
		t.Errorf("stored %q", got[0x1668:0x1678])
	}
	// The service's own password no longer matches the panel's: it isn't written over again.
	if _, held, _ := compare(t, r, "?name=A.tdf", file("third-pass")); len(held) != 1 || held[0].(map[string]any)["reason"] != "not the login" {
		t.Errorf("held %v", held)
	}
}

// Two users may swap codes, even in separate parts; a real clash stops before anything is written.
func TestRestoreChecksCodesForClashes(t *testing.T) {
	r := secretsRig(t)
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Mem[0x4190+3*3:], []byte{0x13, 0x57, 0xDD}) }) // user 3
	swap := func(u int, code string) map[string]any {
		return map[string]any{"resource": "users", "number": u, "values": map[string]any{"code": code}}
	}
	send := func(body map[string]any) (int, map[string]any) {
		body["confirm_risk"] = true
		return r.call(t, "POST", "/v1/backups/restore", body, token)
	}
	if code, out := send(map[string]any{"plan": []any{swap(2, "1357")}}); code != 409 || out["code"] != "in_use" || out["number"] != 2.0 || writes(t, r) != 0 {
		t.Fatalf("a clash: %d %v", code, out)
	}
	if code, out := send(map[string]any{"plan": []any{swap(2, "1357")}, "codes_to_come": map[string]string{"3": "2468"}}); code != 200 {
		t.Fatalf("first part: %d %v", code, out)
	}
	if code, out := send(map[string]any{"plan": []any{swap(3, "2468")}}); code != 200 {
		t.Fatalf("second part: %d %v", code, out)
	}
	if userCode(r, 2) != "1357dd" || userCode(r, 3) != "2468dd" {
		t.Errorf("stored %s, %s", userCode(r, 2), userCode(r, 3))
	}
}
