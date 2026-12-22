package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/haauth"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

const token = "test-token"

type rig struct {
	panel  *fakepanel.Panel
	svc    *panel.Service
	mem    *panelmem.Memory
	keeper *history.Keeper
	url    string
	broker *testutil.Broker
	srv    *api.Server
	// haToken, when set, goes with every request as the signed-in Home Assistant user's token.
	haToken string
}

// rigDataDir, when set, is the data_dir of the next rig with history (startWith): a test can leave
// something there first.
var rigDataDir string

// memTiming is the rig's UDL timing; a test may change it before start and put it back after.
var memTiming = panelmem.Timing{Heartbeat: 100 * time.Millisecond, Hold: time.Minute, LoginBackoff: time.Minute, BusyWait: time.Minute}

func start(t *testing.T, writes bool, gatewayYAML ...string) *rig {
	t.Helper()
	return startWith(t, nil, writes, gatewayYAML...)
}

// startWith is start, with the log archive and snapshots in a temporary data_dir when timing
// isn't nil.
func startWith(t *testing.T, hist *history.Timing, writes bool, gatewayYAML ...string) *rig {
	t.Helper()
	return startPanel(t, nil, hist, writes, gatewayYAML...)
}

// startPanel is startWith, with setup changing the fake panel (another model, its memory) first.
func startPanel(t *testing.T, setup func(*fakepanel.Panel), hist *history.Timing, writes bool, gatewayYAML ...string) *rig {
	t.Helper()
	p := fakepanel.New("udl123")
	if setup != nil {
		setup(p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	cfg, err := config.Parse([]byte(`
bridge: {host: 127.0.0.1, port: ` + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) + `}
mqtt: {host: unused, username: t}
areas: [{number: 1}]
gateway:
  writes: ` + strconv.FormatBool(writes) + `
` + strings.Join(gatewayYAML, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	timing := panel.DefaultTiming()
	timing.Idle, timing.Power, timing.Settle = 100*time.Millisecond, 100*time.Millisecond, 0
	timing.Link = link.Options{CmdTimeout: 500 * time.Millisecond, UDLTimeout: 500 * time.Millisecond}
	broker := testutil.NewBroker()
	svc := panel.New(cfg, config.Secrets{UDLPassword: "udl123"}, broker, timing)
	mem := panelmem.New(svc, "udl123", memTiming)
	srv := api.New(svc, mem, token, cfg.Gateway)
	if cfg.Gateway.Clock { // as main does
		svc.SetClock = func(ctx context.Context) error { _, err := srv.SetClock(ctx); return err }
	}
	if ha := cfg.Gateway.HomeAssistant; ha.URL != "" { // as main does
		users, err := haauth.New(haauth.Defaults(ha.URL, ha.Users))
		if err != nil {
			t.Fatal(err)
		}
		srv.Users = users
	}
	srv.KeepAlive = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	var keeper *history.Keeper
	if hist != nil {
		dir := rigDataDir
		if dir == "" {
			dir = t.TempDir()
		}
		keeper, err = history.Open(dir, svc, mem, cfg.Gateway.Protected, *hist)
		if err != nil {
			t.Fatal(err)
		}
		srv.History = keeper
		go keeper.Run(ctx)
		if cfg.Gateway.Tests { // as main does
			srv.StopLeftoverTests(ctx)
		}
	}
	activity, err := history.OpenActivity("")
	if err != nil {
		t.Fatal(err)
	}
	srv.Activity = activity
	go activity.Run(ctx, svc)
	ts := httptest.NewServer(srv.Handler())
	go svc.Run(ctx)
	go mem.Heartbeat(ctx)
	go srv.WatchChanges(ctx)
	t.Cleanup(func() {
		cancel()
		ts.Close()
		ln.Close()
		if keeper != nil {
			keeper.Logs.Close()
		}
	})
	testutil.Eventually(t, 5*time.Second, "session", svc.Alive)
	return &rig{panel: p, svc: svc, mem: mem, keeper: keeper, url: ts.URL, broker: broker, srv: srv}
}

func (r *rig) call(t *testing.T, method, path string, body any, tok string) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, r.url+path, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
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

func (r *rig) get(t *testing.T, path string) (int, map[string]any) {
	return r.call(t, "GET", path, nil, token)
}

func TestAuthAndHealth(t *testing.T) {
	r := start(t, false)
	if code, body := r.call(t, "GET", "/healthz", nil, ""); code != 200 || body["link"] != true {
		t.Errorf("healthz %d %v", code, body)
	}
	for _, tok := range []string{"", "wrong"} {
		if code, _ := r.call(t, "GET", "/v1/state", nil, tok); code != 401 {
			t.Errorf("token %q: %d", tok, code)
		}
	}
	if code, _ := r.get(t, "/v1/nope"); code != 404 {
		t.Errorf("unknown path: %d", code)
	}
}

func TestPanelAndState(t *testing.T) {
	r := start(t, false)
	_, info := r.get(t, "/v1/panel")
	if info["panel"].(map[string]any)["model"] != "Elite 64" || info["writes"] != false {
		t.Errorf("panel %v", info)
	}
	if mm := info["memory_map"].(map[string]any); mm["firmware"] != "V6.06.02" {
		t.Errorf("memory map %v", mm)
	}
	testutil.Eventually(t, 5*time.Second, "state", func() bool {
		_, st := r.get(t, "/v1/state")
		a1, _ := st["areas"].(map[string]any)["1"].(map[string]any)
		return a1 != nil && a1["state"] == "disarmed" && a1["ready"] == true
	})
	_, st := r.get(t, "/v1/state")
	if len(st["areas"].(map[string]any)) != 4 {
		t.Errorf("an Elite 64 has 4 areas: %v", st["areas"])
	}
	if z := st["zones"].(map[string]any)["9"].(map[string]any); z["name"] != "Front Door" || z["type_name"] != "Entry/Exit 1" {
		t.Errorf("zone 9 %v", z)
	}
	if st["power"].(map[string]any)["panel_voltage"] != 13.56 {
		t.Errorf("power %v", st["power"])
	}
}

func TestSchema(t *testing.T) {
	r := start(t, true)
	_, s := r.get(t, "/v1/schema")
	if s["panel"] != "Elite 64" {
		t.Fatalf("schema %v", s)
	}
	var zones map[string]any
	for _, res := range s["resources"].([]any) {
		if res.(map[string]any)["key"] == "zones" {
			zones = res.(map[string]any)
		}
	}
	writable := map[string]bool{}
	for _, f := range zones["fields"].([]any) {
		fm := f.(map[string]any)
		writable[fm["key"].(string)] = fm["writable"].(bool)
	}
	if !writable["name"] || !writable["type"] || !writable["chime"] || !writable["device_mode"] || !writable["seismic"] {
		t.Errorf("writable %v", writable)
	}
}

func TestConfigReadsLogInOnceAndKeepConnectWorking(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) {
		p.Interleave = true // a Connect event (zone 10 active) before every UDL reply
		p.Open[10] = true   // and the zone-state polls agree
	})
	code, zones := r.get(t, "/v1/config/zones")
	if code != 200 {
		t.Fatalf("zones %d %v", code, zones)
	}
	items := zones["items"].([]any)
	if len(items) != 64 {
		t.Fatalf("%d zones", len(items))
	}
	z9 := items[8].(map[string]any)
	v := z9["values"].(map[string]any)
	if z9["number"].(float64) != 9 || v["name"] != "Front Door" || v["type"].(float64) != 1 || v["wireless"] != true || v["device_mode"].(float64) != 0 {
		t.Errorf("zone 9 %v", z9)
	}
	_, one := r.get(t, "/v1/config/zones/10")
	if one["values"].(map[string]any)["name"] != "Living Room" {
		t.Errorf("zone 10 %v", one)
	}
	if code, _ := r.get(t, "/v1/config/zones/65"); code != 404 {
		t.Errorf("zone 65: %d", code)
	}
	if code, _ := r.get(t, "/v1/config/nope"); code != 404 {
		t.Errorf("unknown resource: %d", code)
	}
	_, users := r.get(t, "/v1/config/users")
	u := users["items"].([]any)
	if v := u[2].(map[string]any)["values"].(map[string]any); v["name"] != "Alex" || v["code"] != "2468" {
		t.Errorf("user 2 %v", v)
	}
	if v := u[3].(map[string]any)["values"].(map[string]any); v["code"] != "" {
		t.Errorf("user 3 has no code: %v", v)
	}
	var logins int
	r.panel.Lock(func(p *fakepanel.Panel) { logins = p.UDLLogins })
	if logins != 1 {
		t.Errorf("%d UDL logins; want one, reused", logins)
	}
	time.Sleep(350 * time.Millisecond) // heartbeats keep it; Connect keeps running alongside
	r.panel.Lock(func(p *fakepanel.Panel) { logins = p.UDLLogins })
	if logins != 1 || !r.svc.Alive() {
		t.Errorf("logins %d, alive %v", logins, r.svc.Alive())
	}
	// The interleaved Connect messages still reached the service.
	_, st := r.get(t, "/v1/state")
	if st["zones"].(map[string]any)["10"].(map[string]any)["active"] != true {
		t.Error("zone 10 event lost")
	}
}

// Codes, tags and passwords are in the answers, so a backup is whole; an app hides them.
func TestAnswersHoldSecrets(t *testing.T) {
	r := start(t, false)
	_, users := r.get(t, "/v1/config/users")
	for u, want := range map[int]map[string]any{
		0: {"code": "1234", "tag": "", "keyfob": ""},
		3: {"code": "", "tag": "A1B2C3D5", "keyfob": "F0B1F0B2"},
	} {
		values := users["items"].([]any)[u].(map[string]any)["values"].(map[string]any)
		for key, v := range want {
			if values[key] != v {
				t.Errorf("user %d %s: %v, want %q", u, key, values[key], v)
			}
		}
	}
	if _, comms := r.get(t, "/v1/config/comms"); comms["items"].([]any)[0].(map[string]any)["values"].(map[string]any)["udl_password"] != "udl123" {
		t.Error("no UDL password")
	}
	_, raw := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0, "length": 0x8000}, token)
	data, _ := hex.DecodeString(raw["data"].(string))
	if len(data) != 0x8000 {
		t.Fatalf("raw read %d bytes", len(data))
	}
	if string(data[0x1668:0x1678]) != "udl123          " || !bytes.Equal(data[0x4190:0x4193], []byte{0x12, 0x34, 0xDD}) {
		t.Error("secrets missing from the raw read")
	}
	// It says where they are, for whoever shows it: the UDL password, codes and tags, the GPRS
	// password and keyfobs, the Unique ID, the second code table, module PINs.
	if len(raw["redacted"].([]any)) != 0 || len(raw["secret"].([]any)) != 6 {
		t.Errorf("redacted %v, secret %v", raw["redacted"], raw["secret"])
	}
	if code, _ := r.call(t, "POST", "/v1/raw/read", map[string]any{"region": "flash", "address": 0, "length": 1}, token); code != 400 {
		t.Errorf("bad region: %d", code)
	}
	if code, _ := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0x7FFF, "length": 2}, token); code != 400 {
		t.Errorf("past the end: %d", code)
	}
	code, live := r.call(t, "POST", "/v1/raw/read", map[string]any{"region": "live", "address": 0, "length": 16}, token)
	if code != 200 || len(live["redacted"].([]any)) != 0 {
		t.Errorf("live read %d %v", code, live)
	}
}

// gateway.protected still keeps ranges in the service: only whether one is set gets out.
func TestProtectedRangesNeverLeave(t *testing.T) {
	r := startWith(t, fastHistory, true, "  codes: true", "  protected: [[0x1668, 0x1678], [0x4190, 0x4226]]")
	waitForSnapshot(t, r)
	_, users := r.get(t, "/v1/config/users")
	for u, set := range map[int]bool{0: true, 3: false} {
		if v := users["items"].([]any)[u].(map[string]any)["values"].(map[string]any); v["code"] != set {
			t.Errorf("user %d: %v", u, v["code"])
		}
	}
	_, raw := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0, "length": 0x8000}, token)
	data, _ := hex.DecodeString(raw["data"].(string))
	_, snap, err := r.keeper.Snapshots.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"raw read": data, "snapshot": snap} {
		if bytes.Contains(b, []byte("udl123")) || !bytes.Equal(b[0x4190:0x4226], make([]byte, 0x4226-0x4190)) {
			t.Errorf("a protected range is in the %s", name)
		}
	}
	// A code can still be set, but its bytes aren't journalled.
	if code, out := r.call(t, "POST", "/v1/users/5/code", map[string]any{"code": "1357", "authority": "5678"}, token); code != 200 {
		t.Fatalf("set: %d %v", code, out)
	}
	_, j := r.get(t, "/v1/writes")
	w := j["writes"].([]any)[0].(map[string]any)
	if w["secret"] != true || w["old"] != "" || w["new"] != "" || w["values"] != nil {
		t.Errorf("journal: %v", w)
	}
	if code, out := r.call(t, "POST", fmt.Sprintf("/v1/writes/%v/undo", w["id"]), map[string]any{}, token); code != 409 || out["code"] != "secret" {
		t.Errorf("undo a code whose bytes weren't kept: %d %v", code, out)
	}
	// Nor are they compared: the snapshot's zeros aren't cleared codes.
	if code, cmp := r.call(t, "POST", "/v1/backups/compare?snapshot=1", nil, token); code != 200 || len(cmp["changes"].([]any)) != 0 {
		t.Errorf("compare: %d %v", code, cmp)
	}
}

func TestOtherLogs(t *testing.T) {
	r := start(t, false)
	_, schema := r.get(t, "/v1/schema")
	if logs := schema["logs"].([]any); len(logs) != 3 {
		t.Fatalf("logs %v", logs)
	}
	_, m := r.get(t, "/v1/log?log=mandatory")
	entries := m["entries"].([]any)
	if len(entries) != 2 || entries[0].(map[string]any)["panel_time"] != "2026-12-02 17:02:09" || m["ordered"] != true {
		t.Errorf("mandatory log %v", m)
	}
	_, a := r.get(t, "/v1/log?log=alarm")
	if entries := a["entries"].([]any); len(entries) != 1 || a["ordered"] != true {
		t.Errorf("alarm log %v", a)
	}
	if code, _ := r.get(t, "/v1/log?log=nope"); code != 404 {
		t.Errorf("unknown log: %d", code)
	}
}

func TestDerivedAndBankedFields(t *testing.T) {
	r := start(t, false)
	_, users := r.get(t, "/v1/config/users")
	if v := users["items"].([]any)[2].(map[string]any)["values"].(map[string]any); v["type"] != "Manager" || v["tag"] != "A1B2C3D4" || v["keyfob"] != "" {
		t.Errorf("user 2 %v", v)
	}
	_, outs := r.get(t, "/v1/config/outputs")
	if items := outs["items"].([]any); len(items) != 102 || items[0].(map[string]any)["values"].(map[string]any)["function"] != "Area: Bell SAB" {
		t.Errorf("outputs %v", items[0])
	}
	if code, _ := r.call(t, "PATCH", "/v1/config/users/2", map[string]any{"values": map[string]any{"type": "Master"}}, token); code == 200 {
		t.Error("a derived field was written")
	}
}

func TestLog(t *testing.T) {
	r := start(t, false)
	code, lg := r.get(t, "/v1/log")
	if code != 200 {
		t.Fatalf("log %d %v", code, lg)
	}
	entries := lg["entries"].([]any)
	if len(entries) != 3 || lg["capacity"].(float64) != 500 {
		t.Fatalf("log %v", lg)
	}
	newest := entries[0].(map[string]any)
	if newest["name"] != "Open/Close (Away Armed)" || newest["panel_time"] != "2026-12-03 19:35:54" {
		t.Errorf("newest %v", newest)
	}
}

func TestWritesAreOffByDefault(t *testing.T) {
	r := start(t, false)
	code, _ := r.call(t, "PATCH", "/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}, token)
	var writes int
	r.panel.Lock(func(p *fakepanel.Panel) { writes = len(p.UDLWrites) })
	if code != 403 || writes != 0 {
		t.Errorf("%d, %d writes", code, writes)
	}
}

func TestWriteFlow(t *testing.T) {
	r := start(t, true)
	patch := func(path string, body map[string]any) (int, map[string]any) {
		return r.call(t, "PATCH", path, body, token)
	}
	// A stale expectation is refused, with the current values.
	code, out := patch("/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"},
		"expect": map[string]any{"name": "Something else"}})
	if code != 409 || out["current"].(map[string]any)["values"].(map[string]any)["name"] != "Front Door" {
		t.Errorf("stale expect: %d %v", code, out)
	}
	code, out = patch("/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door", "type": 2},
		"expect": map[string]any{"name": "Front Door"}})
	if code != 200 || out["changed"] != true {
		t.Fatalf("write: %d %v", code, out)
	}
	v := out["values"].(map[string]any)
	if v["name"] != "Hall door" || v["type"].(float64) != 2 {
		t.Errorf("after: %v", v)
	}
	var mem []byte
	r.panel.Lock(func(p *fakepanel.Panel) { mem = bytes.Clone(p.Mem) })
	if string(mem[0x6190:0x61B0]) != "Hall door                       " || mem[8] != 2 {
		t.Error("panel memory not written")
	}
	// The same again changes nothing.
	if _, out := patch("/v1/config/zones/9", map[string]any{"values": map[string]any{"name": "Hall door"}}); out["changed"] != false {
		t.Errorf("no-op: %v", out)
	}
	// Bad values, unknown and unverified fields, secrets.
	for _, tc := range []struct {
		path   string
		values map[string]any
		want   int
	}{
		{"/v1/config/zones/9", map[string]any{"type": 99}, 400},
		{"/v1/config/zones/9", map[string]any{"name": "far too long for the keypad, even across both lines"}, 400},
		{"/v1/config/zones/9", map[string]any{"nope": 1}, 400},
		{"/v1/config/wireless/1", map[string]any{"device_type": 1}, 403},
		{"/v1/config/users/2", map[string]any{"code": "1234"}, 403},
		{"/v1/config/zones/9", map[string]any{}, 400},
	} {
		if code, out := patch(tc.path, map[string]any{"values": tc.values}); code != tc.want {
			t.Errorf("%v: %d %v, want %d", tc.values, code, out, tc.want)
		}
	}
	// Armed: refused.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	if code, _ := patch("/v1/config/areas/1", map[string]any{"values": map[string]any{"exit_time": 45}}); code != 423 {
		t.Errorf("armed: %d", code)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = false })
	code, out = patch("/v1/config/areas/1", map[string]any{"values": map[string]any{"exit_time": 45}})
	if code != 200 || out["values"].(map[string]any)["exit_time"].(float64) != 45 {
		t.Errorf("exit time: %d %v", code, out)
	}
}

func TestRiskySettingsNeedConfirming(t *testing.T) {
	r := start(t, true)
	patch := func(body map[string]any) (int, map[string]any) {
		return r.call(t, "PATCH", "/v1/config/system_config/1", body, token)
	}
	var before byte
	r.panel.Lock(func(p *fakepanel.Panel) { before = p.Mem[0x1071] })
	want := 1 - int(before>>2&1) // engineer access: option 10, byte 0x1071 bit 2
	code, out := patch(map[string]any{"values": map[string]any{"engineer_access": want}})
	risks, _ := out["risks"].(map[string]any)
	if code != 428 || out["code"] != "confirm_risk" || risks["engineer_access"] == nil {
		t.Fatalf("unconfirmed: %d %v", code, out)
	}
	var mem byte
	r.panel.Lock(func(p *fakepanel.Panel) { mem = p.Mem[0x1071] })
	if mem != before {
		t.Fatal("written without confirming")
	}
	// A risky field that isn't changing needs no confirming, alongside one that isn't risky.
	if code, out := patch(map[string]any{"values": map[string]any{"engineer_access": int(before >> 2 & 1), "clock": 1}}); code != 200 {
		t.Errorf("unchanged risky field: %d %v", code, out)
	}
	code, out = patch(map[string]any{"values": map[string]any{"engineer_access": want}, "confirm_risk": true})
	if code != 200 || out["values"].(map[string]any)["engineer_access"].(float64) != float64(want) {
		t.Fatalf("confirmed: %d %v", code, out)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { mem = p.Mem[0x1071] })
	if mem != before^0x04 {
		t.Errorf("byte %02x, want %02x", mem, before^0x04)
	}
}

func TestReadsSeeKeypadChanges(t *testing.T) {
	r := start(t, false)
	_, before := r.get(t, "/v1/config/messages/1")
	if before["values"].(map[string]any)["banner"] != "Fake Panel" {
		t.Fatalf("banner %v", before)
	}
	// Someone changes it at the keypad: the panel logs installer programming ending.
	r.panel.Lock(func(p *fakepanel.Panel) { copy(p.Mem[0x1180:], "Changed         ") })
	r.panel.Push(append([]byte{connect.MsgLog, 59, 0, 0, 1}, 0, 0, 0, 0x68))
	testutil.Eventually(t, 5*time.Second, "cache cleared", func() bool {
		_, after := r.get(t, "/v1/config/messages/1")
		return after["values"].(map[string]any)["banner"] == "Changed"
	})
}

func TestPanelStatusStream(t *testing.T) {
	r := start(t, false)
	req, _ := http.NewRequest("GET", r.url+"/v1/events?status=1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	next := func(link, ready, reset bool, state string) {
		t.Helper()
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var ev map[string]any
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatal(err)
				}
				if ev["type"] != "status" {
					continue
				}
				a := ev["areas"].(map[string]any)["1"].(map[string]any)
				if ev["link"] != link || a["ready"] != ready || a["reset_required"] != reset ||
					a["state"] != state || ev["conditions"] == nil {
					t.Fatalf("unexpected status: %v", ev)
				}
				return
			}
		}
		t.Fatalf("no status reading: %v", lines.Err())
	}
	next(true, true, false, "disarmed") // initial reading
	r.panel.Lock(func(p *fakepanel.Panel) { p.Open[10] = true })
	r.panel.Push([]byte{connect.MsgZone, 10, 1})
	next(true, false, false, "disarmed")
	r.panel.Lock(func(p *fakepanel.Panel) { delete(p.Open, 10) })
	r.panel.Push([]byte{connect.MsgZone, 10, 0})
	next(true, true, false, "disarmed")
	r.panel.Lock(func(p *fakepanel.Panel) { p.ResetRequired = true })
	next(true, true, true, "disarmed")
	// The HTTP stream itself stays open through a panel reconnect. Simulate a
	// brief armed state with the disarm event lost during the interruption.
	r.panel.Push([]byte{connect.MsgArea, 1, 3})
	testutil.Eventually(t, 5*time.Second, "armed", func() bool {
		return r.svc.Snapshot()["areas"].(map[int]any)[1].(map[string]any)["state"] == "armed_away"
	})
	r.svc.Link().Close()
	next(false, true, true, "armed_away")
	next(true, true, true, "disarmed")
}

func TestEventStream(t *testing.T) {
	r := start(t, false)
	req, _ := http.NewRequest("GET", r.url+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Scan() // ": connected"
	r.panel.Push([]byte{connect.MsgZone, 11, 0x01})
	deadline := time.After(5 * time.Second)
	got := make(chan map[string]any, 1)
	go func() {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var ev map[string]any
				json.Unmarshal([]byte(data), &ev)
				if ev["type"] == "zone" || ev["type"] == "status" {
					got <- ev
					return
				}
			}
		}
	}()
	select {
	case ev := <-got:
		if ev["type"] == "status" {
			t.Fatal("status updates must be requested explicitly")
		}
		if ev["zone"].(float64) != 11 || ev["active"] != true || ev["condition"] != "active" {
			t.Errorf("event %v", ev)
		}
	case <-deadline:
		t.Fatal("no zone event")
	}
}

// A zone omitted over Connect gets no ZONE message from the panel, so the service's own read of
// the zone has to reach the event stream, or the app shows the change only after a reload.
func TestOmitReachesTheEventStream(t *testing.T) {
	r := start(t, false, "  control: true")
	req, _ := http.NewRequest("GET", r.url+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	lines.Scan() // ": connected"
	got := make(chan map[string]any, 4)
	go func() {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var ev map[string]any
				json.Unmarshal([]byte(data), &ev)
				if ev["type"] == "zone" {
					got <- ev
				}
			}
		}
	}()
	for _, step := range []struct {
		path string
		want bool
	}{{"/v1/zones/10/omit", true}, {"/v1/zones/10/reinstate", false}} {
		if code, out := r.call(t, "POST", step.path, map[string]any{"code": "2468"}, token); code != 200 {
			t.Fatalf("%s: %d %v", step.path, code, out)
		}
		select {
		case ev := <-got:
			if ev["zone"].(float64) != 10 || ev["bypassed"] != step.want {
				t.Errorf("%s: event %v", step.path, ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no zone event", step.path)
		}
	}
}

func TestWrongUDLPasswordPausesLogins(t *testing.T) {
	r := start(t, false)
	r.panel.SetPassword("other") // Connect stays logged in; UDL logins now fail
	for range 3 {
		if code, _ := r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0, "length": 4}, token); code != 503 {
			t.Errorf("got %d", code)
		}
	}
	var logins int
	r.panel.Lock(func(p *fakepanel.Panel) { logins = p.UDLLogins })
	if logins != 1 {
		t.Errorf("%d logins: no retry storm that could lock UDL out", logins)
	}
	if !r.svc.Alive() {
		t.Error("Connect should be unaffected")
	}
}

// The real panel once refused the right password just after the app typed a code at the virtual
// keypad (2026-12-06), so a first refusal waits RefusalRetry and only a second waits LoginBackoff.
func TestOneRefusedLoginRetriesSoon(t *testing.T) {
	saved := memTiming
	memTiming.RefusalRetry = 300 * time.Millisecond
	t.Cleanup(func() { memTiming = saved })
	r := start(t, false)
	read := func() (int, map[string]any) {
		return r.call(t, "POST", "/v1/raw/read", map[string]any{"address": 0, "length": 4}, token)
	}
	logins := func() (n int) {
		r.panel.Lock(func(p *fakepanel.Panel) { n = p.UDLLogins })
		return n
	}
	r.panel.SetPassword("other")
	if code, body := read(); code != 503 || body["code"] != "udl_refused" {
		t.Fatalf("refused: %d %v", code, body)
	}
	if code, body := read(); code != 503 || body["retry_after"] != 1.0 || logins() != 1 {
		t.Fatalf("paused: %d %v, %d logins", code, body, logins())
	}
	// Refused again after the short wait: now the long one.
	time.Sleep(400 * time.Millisecond)
	read()
	if code, body := read(); code != 503 || body["retry_after"].(float64) < 50 || logins() != 2 {
		t.Fatalf("second refusal: %d %v, %d logins", code, body, logins())
	}
}

func TestDisplay(t *testing.T) {
	r := start(t, false)
	code, s := r.get(t, "/v1/display")
	lines, _ := s["lines"].([]any)
	if code != 200 || len(lines) != 2 || lines[0] != "Fake Panel      " || s["source"] != "connect" {
		t.Fatalf("display %d %v", code, s)
	}
	if l2 := lines[1].(string); len(l2) != 16 || l2[2] != ':' || l2[5] != '.' {
		t.Errorf("second line %q, want the time", l2)
	}
}

// The keypad's lights come with the screen once they've been read (live memory, in the
// background): armed, ready, attention and omitted as the panel's keypad routine sets them.
func TestDisplayLEDs(t *testing.T) {
	r := start(t, false)
	leds := func() map[string]any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			code, s := r.get(t, "/v1/display")
			if l, ok := s["leds"].(map[string]any); code == 200 && ok {
				return l
			}
			if time.Now().After(deadline) {
				t.Fatalf("no lights with the screen: %d %v", code, s)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	if l := leds(); l["raw"] != 4.0 || l["ready"] != true || l["armed"] != false || l["mains_off"] != false {
		t.Errorf("quiet panel's lights %v", l)
	}
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed, p.SystemFlags = true, []int{connect.SysMainsOff} })
	deadline := time.Now().Add(5 * time.Second)
	for l := leds(); l["raw"] != 3.0; l = leds() {
		if time.Now().After(deadline) {
			t.Fatalf("set, on battery: %v", l)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestDisplayFallsBackToLiveMemory(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) { p.NoLCD = true })
	code, s := r.get(t, "/v1/display")
	if code != 200 || s["source"] != "udl" || s["lines"].([]any)[0] != "Fake Panel      " {
		t.Fatalf("display %d %v", code, s)
	}
	// It remembers: the next read goes straight to live memory.
	before := r.panel.Count(connect.CmdGetLCDDisplay)
	r.get(t, "/v1/display")
	if after := r.panel.Count(connect.CmdGetLCDDisplay); after != before {
		t.Errorf("asked Connect again (%d -> %d)", before, after)
	}
}

func TestDisplayStreamReadsOnlyWhileWatched(t *testing.T) {
	r := start(t, false)
	req, _ := http.NewRequest("GET", r.url+"/v1/display/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	var got string
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			got = line
			break
		}
	}
	if !strings.Contains(got, `"Fake Panel      "`) {
		t.Fatalf("first update %q", got)
	}
	cancel()
	resp.Body.Close()
	time.Sleep(1500 * time.Millisecond) // let the hub notice and stop
	before := r.panel.Count(connect.CmdGetLCDDisplay)
	time.Sleep(2500 * time.Millisecond)
	if after := r.panel.Count(connect.CmdGetLCDDisplay); after != before {
		t.Errorf("still reading the screen with nobody watching (%d -> %d)", before, after)
	}
}

// A watcher's first screen comes with the keypad's lights: their read starts with the screen's.
func TestFirstScreenHasTheLights(t *testing.T) {
	r := start(t, false)
	req, _ := http.NewRequest("GET", r.url+"/v1/display/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			if !strings.Contains(line, `"leds"`) {
				t.Errorf("first screen without the lights: %s", line)
			}
			return
		}
	}
	t.Fatal("no screen")
}

// After a keypress the screen is read back to back for a while, not once a second, so it
// follows the keys.
func TestDisplayFollowsKeypresses(t *testing.T) {
	r := start(t, false, "  keypad: true")
	req, _ := http.NewRequest("GET", r.url+"/v1/display/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reads := func() (n int) { // over Connect, or over UDL once the keypress has logged it in
		r.panel.Lock(func(p *fakepanel.Panel) { n = p.LiveReads })
		return n + r.panel.Count(connect.CmdGetLCDDisplay)
	}
	time.Sleep(200 * time.Millisecond)
	if code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no"}, token); code != 200 {
		t.Fatalf("press: %d %v", code, body)
	}
	before := reads()
	time.Sleep(time.Second)
	if n := reads() - before; n < 4 {
		t.Errorf("%d screen reads in the second after a keypress, want several", n)
	}
	time.Sleep(3 * time.Second) // back to once a second
	before = reads()
	time.Sleep(2 * time.Second)
	if n := reads() - before; n > 3 {
		t.Errorf("%d screen reads in 2 s long after a keypress, want about 2", n)
	}
}

// The wired keypad's screen comes from live memory, read-only, set or not.
func TestWiredKeypadScreen(t *testing.T) {
	r := start(t, false, "  keypad: true", "  keypad_names: [Hall]")
	r.panel.Lock(func(p *fakepanel.Panel) { p.WiredScreen = []byte(" Alarm Engineer Working On Site.") })
	code, body := r.get(t, "/v1/display/screens")
	if code != 200 {
		t.Fatalf("screens: %d %v", code, body)
	}
	screens, _ := json.Marshal(body["screens"])
	want := `[{"id":"app","keys":true,"label":"This app"},{"id":"keypad1","keys":false,"label":"Hall"}]`
	if string(screens) != want {
		t.Errorf("screens %s", screens)
	}
	code, body = r.get(t, "/v1/display?screen=keypad1")
	if code != 200 {
		t.Fatalf("hall screen: %d %v", code, body)
	}
	if l := body["lines"].([]any); l[0] != " Alarm Engineer " || l[1] != "Working On Site." || body["source"] != "udl" {
		t.Errorf("hall screen %v", body)
	}
	if code, body = r.get(t, "/v1/display"); code != 200 || body["lines"].([]any)[0] != "Fake Panel      " {
		t.Errorf("the app's screen: %d %v", code, body)
	}
	if code, _ = r.get(t, "/v1/display?screen=keypad9"); code != 404 {
		t.Errorf("no such keypad: %d", code)
	}

	// Being set doesn't stop UDL on the real panel: the hall screen still reads.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	r.mem.Invalidate()
	if code, body = r.get(t, "/v1/display?screen=keypad1"); code != 200 {
		t.Errorf("hall screen while set: %d %v", code, body)
	}
}

// While the panel ignores UDL logins (someone's typing at a keypad), requests say so at once,
// with a code the app can show and a time to try again, instead of each waiting on a login.
func TestUDLBusyAnswersAtOnce(t *testing.T) {
	r := start(t, false, "  keypad: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 1000 })
	code, body := r.get(t, "/v1/config/areas?fresh=1")
	if code != 503 || body["code"] != "udl_busy" || body["retry_after"] == nil {
		t.Fatalf("first read while busy: %d %v", code, body)
	}
	var challenges int
	r.panel.Lock(func(p *fakepanel.Panel) { challenges = p.IgnoreLogins })
	began := time.Now()
	for _, p := range []string{"/v1/config/zones?fresh=1", "/v1/log?log=mandatory&fresh=1", "/v1/display?screen=keypad1"} {
		if code, body := r.get(t, p); code != 503 || body["code"] != "udl_busy" {
			t.Errorf("%s while busy: %d %v", p, code, body)
		}
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("three requests while busy took %v: they waited on logins", took)
	}
	var left int
	r.panel.Lock(func(p *fakepanel.Panel) { left = p.IgnoreLogins })
	if left != challenges {
		t.Errorf("%d more login attempts while busy", challenges-left)
	}
	_, panelInfo := r.get(t, "/v1/panel")
	if panelInfo["udl"].(map[string]any)["busy_until"] == nil {
		t.Errorf("panel doesn't say UDL is busy: %v", panelInfo["udl"])
	}
	// The system log is read over Connect (Get Log Events), so it doesn't need UDL at all.
	if code, body := r.get(t, "/v1/log?log=system&fresh=1"); code != 200 || len(body["entries"].([]any)) == 0 {
		t.Errorf("system log while UDL is busy: %d %v", code, body)
	}
}

func TestKeypadOffByDefault(t *testing.T) {
	r := start(t, false)
	if code, _ := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "yes"}, token); code != 403 {
		t.Errorf("keypress with gateway.keypad off: %d", code)
	}
	if len(r.panel.Keys) != 0 {
		t.Errorf("keys reached the panel: %v", r.panel.Keys)
	}
}

func TestKeypad(t *testing.T) {
	r := start(t, false, "  keypad: true")
	if code, _ := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "launch"}, token); code != 400 {
		t.Errorf("unknown key: %d", code)
	}
	began := time.Now()
	for _, k := range []string{"menu", "no", "0"} {
		if code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": k, "via": "udl"}, token); code != 200 {
			t.Fatalf("%s: %d %v", k, code, body)
		}
	}
	var keys []byte
	r.panel.Lock(func(p *fakepanel.Panel) { keys = slices.Clone(p.Keys) })
	if !bytes.Equal(keys, []byte{0x0C, 0x0F, 0x0A}) {
		t.Errorf("panel got % x", keys)
	}
	if code, _ := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no", "keypad": 3, "via": "udl"}, token); code != 200 {
		t.Errorf("keypad 3: %d", code)
	}
	if code, _ := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no", "keypad": 17, "via": "udl"}, token); code != 400 {
		t.Errorf("keypad 17: %d", code)
	}
	var pads []byte
	r.panel.Lock(func(p *fakepanel.Panel) { pads = slices.Clone(p.KeyPads) })
	if !bytes.Equal(pads, []byte{1, 1, 1, 3}) {
		t.Errorf("keypad numbers % x", pads)
	}
	if took := time.Since(began); took < 2*api.KeyGap {
		t.Errorf("three presses in %v: not spaced out", took)
	}
}

func TestKeypadOverConnect(t *testing.T) {
	r := start(t, false, "  keypad: true")
	logins := r.mem.Logins()
	for _, k := range []string{"menu", "no"} {
		if code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": k}, token); code != 200 {
			t.Fatalf("%s: %d %v", k, code, body)
		}
	}
	var keys []byte
	r.panel.Lock(func(p *fakepanel.Panel) { keys = slices.Clone(p.ConnectKeys) })
	if !bytes.Equal(keys, []byte{0x0C, 0x0F}) {
		t.Errorf("Connect keys % x", keys)
	}
	if r.mem.Logins() != logins+1 {
		t.Errorf("%d UDL logins for two keypresses, want one (before the first)", r.mem.Logins()-logins)
	}
	if code, _ := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "no", "via": "carrier pigeon"}, token); code != 400 {
		t.Errorf("bad via: %d", code)
	}
}

// After a keypress the panel ignores new UDL logins for about a minute, so the service logs in
// before pressing: the settings pages carry on working straight after.
func TestKeypressLogsInFirst(t *testing.T) {
	for _, via := range []string{"connect", "udl"} {
		t.Run(via, func(t *testing.T) {
			r := start(t, false, "  keypad: true")
			r.panel.Lock(func(p *fakepanel.Panel) { p.KeyLockout = time.Hour })
			if code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": "1", "via": via}, token); code != 200 {
				t.Fatalf("press: %d %v", code, body)
			}
			if code, body := r.get(t, "/v1/config/areas"); code != 200 {
				t.Fatalf("settings straight after a keypress: %d %v", code, body)
			}
			if r.mem.Logins() != 1 {
				t.Errorf("%d logins, want 1", r.mem.Logins())
			}
		})
	}
}

// A keypress still goes through when the panel won't take a UDL login (someone's typing at a
// keypad), without waiting for the login every time.
func TestKeypressWithoutLogin(t *testing.T) {
	r := start(t, false, "  keypad: true")
	r.panel.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 100 })
	for i, k := range []string{"no", "no"} {
		began := time.Now()
		if code, body := r.call(t, "POST", "/v1/keypad", map[string]any{"key": k}, token); code != 200 {
			t.Fatalf("press %d: %d %v", i, code, body)
		}
		if took := time.Since(began); i == 1 && took > time.Second {
			t.Errorf("second press took %v: it waited for a login again", took)
		}
	}
	var keys []byte
	r.panel.Lock(func(p *fakepanel.Panel) { keys = slices.Clone(p.ConnectKeys) })
	if len(keys) != 2 {
		t.Errorf("Connect keys % x", keys)
	}
}

func TestUDLLoginRetriesOnce(t *testing.T) {
	r := start(t, false)
	r.panel.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 1 })
	if code, body := r.get(t, "/v1/config/areas"); code != 200 {
		t.Fatalf("first read after an unanswered login: %d %v", code, body)
	}
	if r.mem.Logins() != 1 {
		t.Errorf("%d logins, want 1 (after one unanswered challenge)", r.mem.Logins())
	}
}

// Report codes read as the test panel holds them, and change only once the risk is confirmed.
func TestReportCodes(t *testing.T) {
	r := start(t, true)
	_, fire := r.get(t, "/v1/config/zone_reports/9")
	if v := fire["values"].(map[string]any); v["contact_id"] != 4.0 || v["sia_alarm"] != 5.0 || v["sia_restore"] != 6.0 {
		t.Fatalf("fire: %v", fire)
	}
	_, denied := r.get(t, "/v1/config/event_reports/116")
	if v := denied["values"].(map[string]any); v["contact_id"] == 0.0 || v["sia_alarm"] == 0.0 {
		t.Errorf("remote access denied: %v", denied)
	}
	patch := func(body map[string]any) (int, map[string]any) {
		return r.call(t, "PATCH", "/v1/config/zone_reports/9", body, token)
	}
	if code, out := patch(map[string]any{"values": map[string]any{"contact_id": 5}}); code != 428 {
		t.Fatalf("unconfirmed: %d %v", code, out)
	}
	if code, out := patch(map[string]any{"values": map[string]any{"contact_id": 5}, "confirm_risk": true}); code != 200 {
		t.Fatalf("confirmed: %d %v", code, out)
	}
	var b byte
	r.panel.Lock(func(p *fakepanel.Panel) { b = p.Mem[0x1B89] })
	if b != 5 {
		t.Errorf("0x1B89 = %d, want 5 (111 Smoke)", b)
	}
}
