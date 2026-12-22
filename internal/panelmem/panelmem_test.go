package panelmem_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/testutil"
	"github.com/danielroy96/texecom-service/internal/udl"
)

const zoneName = 0x0000 // zone 1's name in config memory (the fake panel's layout doesn't matter here)

var fast = panelmem.Timing{Heartbeat: 100 * time.Millisecond, Hold: time.Minute, LoginBackoff: time.Minute,
	LoginRetry: 50 * time.Millisecond, BusyWait: 300 * time.Millisecond}

// rig is the fake panel, a Connect session to it, and the memory on top.
func rig(t *testing.T, timing panelmem.Timing, password string) (*fakepanel.Panel, *panelmem.Memory) {
	t.Helper()
	p := fakepanel.New("udl123")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	cfg, err := config.Parse([]byte("bridge: {host: 127.0.0.1, port: " + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) +
		"}\nmqtt: {host: unused, username: t}\nareas: [{number: 1}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	tm := panel.DefaultTiming()
	tm.Idle, tm.Power, tm.Settle = 100*time.Millisecond, 100*time.Millisecond, 0
	tm.Link = link.Options{CmdTimeout: 300 * time.Millisecond, UDLTimeout: 300 * time.Millisecond}
	svc := panel.New(cfg, config.Secrets{UDLPassword: "udl123"}, testutil.NewBroker(), tm)
	ctx, cancel := context.WithCancel(context.Background())
	go svc.Run(ctx)
	t.Cleanup(func() { cancel(); ln.Close() })
	testutil.Eventually(t, 5*time.Second, "session", svc.Alive)
	return p, panelmem.New(svc, password, timing)
}

func setMem(p *fakepanel.Panel, addr int, b []byte) {
	p.Lock(func(p *fakepanel.Panel) { copy(p.Mem[addr:], b) })
}

// Reads come from the cache while it's young enough, and from the panel when asked for fresh or
// after Invalidate; one login serves them all.
func TestReadsAreCachedOnOneLogin(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	setMem(p, zoneName, []byte("Front Door"))
	b, err := m.Read(ctx, link.Normal, zoneName, 10, time.Minute)
	if err != nil || string(b) != "Front Door" {
		t.Fatalf("read: %q %v", b, err)
	}
	setMem(p, zoneName, []byte("Back Door "))
	if b, _ := m.Read(ctx, link.Normal, zoneName, 10, time.Minute); string(b) != "Front Door" {
		t.Errorf("a cached read went to the panel: %q", b)
	}
	if b, _ := m.Read(ctx, link.Normal, zoneName, 10, 0); string(b) != "Back Door " {
		t.Errorf("a fresh read came from the cache: %q", b)
	}
	setMem(p, zoneName, []byte("Side Door "))
	m.Invalidate()
	if b, _ := m.Read(ctx, link.Normal, zoneName, 10, time.Minute); string(b) != "Side Door " {
		t.Errorf("a read after Invalidate came from the cache: %q", b)
	}
	if n := m.Logins(); n != 1 {
		t.Errorf("%d logins, want 1", n)
	}
	if up, banner := m.Status(); !up || banner == "" {
		t.Errorf("status: %v %q", up, banner)
	}
}

// A write reaches the panel, and reads straight after see it without going back to the panel.
func TestWritesReachThePanelAndTheCache(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(ctx, zoneName, []byte("Hall door ")); err != nil {
		t.Fatal(err)
	}
	var held []byte
	p.Lock(func(p *fakepanel.Panel) { held = bytes.Clone(p.Mem[zoneName : zoneName+10]) })
	if string(held) != "Hall door " {
		t.Errorf("the panel holds %q", held)
	}
	if b, _ := m.Read(ctx, link.Normal, zoneName, 10, time.Minute); string(b) != "Hall door " {
		t.Errorf("read after write: %q", b)
	}
}

// When the panel ignores logins (after a keypress at a keypad), requests get ErrBusy at once for
// BusyWait instead of each waiting on another login, then it's tried again.
func TestUnansweredLoginsAreBusy(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	p.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 1000 })
	ctx := context.Background()
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); !errors.Is(err, panelmem.ErrBusy) {
		t.Fatalf("first read: %v, want ErrBusy", err)
	}
	if m.BusyUntil().IsZero() {
		t.Error("BusyUntil isn't set")
	}
	start := time.Now()
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); !errors.Is(err, panelmem.ErrBusy) {
		t.Errorf("read while busy: %v, want ErrBusy", err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("a read while busy took %s: it should answer at once", d)
	}
	p.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 0 }) // the keypad's quiet again
	time.Sleep(fast.BusyWait)
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); err != nil {
		t.Errorf("read after the busy wait: %v", err)
	}
}

// A refused login (a wrong UDL password) pauses UDL rather than trying again on every request:
// wrong passwords can lock UDL out on the panel.
func TestRefusedLoginsPause(t *testing.T) {
	_, m := rig(t, fast, "wrong")
	ctx := context.Background()
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); !errors.Is(err, panelmem.ErrLoginRefused) {
		t.Fatalf("first read: %v, want ErrLoginRefused", err)
	}
	if _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); !errors.Is(err, panelmem.ErrLoginPaused) {
		t.Errorf("second read: %v, want ErrLoginPaused", err)
	}
	if n := m.Logins(); n != 1 {
		t.Errorf("%d logins, want 1", n)
	}
	if m.PausedUntil().IsZero() {
		t.Error("PausedUntil isn't set")
	}
}

// Live memory is written only where memmap.LiveControl says, and only on the exact firmware it was
// confirmed on: UDL's live write would put bytes anywhere in the panel's RAM.
func TestLiveWritesOnlyConfirmedControls(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	const model, fw = "Elite 64", "V6.06.02LS1"
	for _, w := range []struct {
		model, fw string
		addr      int
		data      []byte
	}{
		{model, fw, 0x394E, []byte{1}}, {model, fw, 0x3950, []byte{1}}, {model, fw, 0x394F, []byte{1, 2}}, {model, fw, 0x394F, nil},
		{model, fw, 0x0C0A, []byte("hello")}, {model, fw, 0, []byte{1}},
		{model, fw, 0x394D, []byte{1}}, {model, fw, 0x3907, []byte{1}}, // V6.06.03's addresses
		{model, fw, 0x38F9, []byte{1}},            // the tests' bits are only read
		{model, "V6.06.03LS1", 0x394D, []byte{1}}, // known from the firmware, not confirmed
		{model, "V6.06.03LS1", 0x394F, []byte{1}}, // V6.06.02's address
		{model, "V6.05.02LS1", 0x394F, []byte{1}}, // not known
		{"Elite 48", fw, 0x3645, []byte{1}}, {"", "", 0x394F, []byte{1}}, {"Elite 640", fw, 0, []byte{1}},
	} {
		if err := m.WriteLive(ctx, w.model, w.fw, w.addr, w.data); !errors.Is(err, panelmem.ErrLiveWrite) {
			t.Errorf("%s %s: % x at %#x: %v", w.model, w.fw, w.data, w.addr, err)
		}
	}
	for _, addr := range []int{0x394F, 0x3909} {
		if err := m.WriteLive(ctx, model, fw, addr, []byte{0x05}); err != nil {
			t.Fatal(err)
		}
	}
	p.Lock(func(p *fakepanel.Panel) {
		if len(p.LiveWrites) != 2 || p.Live[0x394F] != 0x05 || p.Live[0x3909] != 0x05 {
			t.Errorf("live writes %v, 0x394F %02x, 0x3909 %02x", p.LiveWrites, p.Live[0x394F], p.Live[0x3909])
		}
	})
}

func configReads(p *fakepanel.Panel) (n int) {
	p.Lock(func(p *fakepanel.Panel) { n = p.ConfigReads })
	return n
}

// ReadSpans reads scattered ranges in as few requests as Gap allows, and serves them from the
// cache afterwards; each span gets its own bytes.
func TestReadSpansMergesNearbyRanges(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	setMem(p, 0x100, []byte("AB"))
	setMem(p, 0x140, []byte("CD")) // 0x3E bytes after the first: under Gap, one request
	setMem(p, 0x900, []byte("EF")) // far off: a request of its own
	spans := []panelmem.Span{{0x100, 0x102}, {0x140, 0x142}, {0x900, 0x902}}
	before := configReads(p)
	got, info, err := m.ReadSpans(ctx, link.Normal, spans, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if string(got[0])+string(got[1])+string(got[2]) != "ABCDEF" {
		t.Errorf("read %q", got)
	}
	if n := configReads(p) - before; n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	if info.Oldest.IsZero() || info.Invalidated {
		t.Errorf("info %+v", info)
	}
	before = configReads(p)
	if _, _, err := m.ReadSpans(ctx, link.Normal, spans, time.Minute); err != nil || configReads(p) != before {
		t.Errorf("a second read went to the panel (%v)", err)
	}
}

// After Invalidate, an AnyAge read still gets the old bytes at once, and says they're from before
// it; after a write, the written bytes are read again even then.
func TestAnyAgeServesStaleButNotWrittenBytes(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	setMem(p, zoneName, []byte("Front Door"))
	setMem(p, 0x400, []byte("Garage    "))
	spans := []panelmem.Span{{zoneName, zoneName + 10}, {0x400, 0x40A}}
	if _, _, err := m.ReadSpans(ctx, link.Normal, spans, time.Minute); err != nil {
		t.Fatal(err)
	}
	setMem(p, 0x400, []byte("Workshop  ")) // changed at the keypad
	m.Invalidate()
	before := configReads(p)
	got, info, err := m.ReadSpans(ctx, link.Normal, spans, panelmem.AnyAge)
	if err != nil || string(got[1]) != "Garage    " || !info.Invalidated || configReads(p) != before {
		t.Errorf("AnyAge after Invalidate: %q %+v %v, %d requests", got, info, err, configReads(p)-before)
	}
	if err := m.Write(ctx, zoneName, []byte("Hall door ")); err != nil {
		t.Fatal(err)
	}
	got, _, err = m.ReadSpans(ctx, link.Normal, spans, panelmem.AnyAge)
	if err != nil || string(got[0]) != "Hall door " || string(got[1]) != "Garage    " {
		t.Errorf("AnyAge after a write: %q %v", got, err)
	}
	if b, _ := m.Read(ctx, link.Normal, 0x400, 10, time.Minute); string(b) != "Workshop  " {
		t.Errorf("a maxAge read after Invalidate: %q", b)
	}
}

// A long read goes in 248-byte requests, the most a frame carries, and comes back whole.
func TestReadRawTakesFullFrames(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	want := make([]byte, 2*udl.MaxRead)
	for i := range want {
		want[i] = byte(i * 7)
	}
	setMem(p, 0x2000, want)
	before := configReads(p)
	got, err := m.ReadRaw(context.Background(), link.Normal, udl.Config, 0x2000, len(want))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if n := configReads(p) - before; n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// The panel can leave a login unanswered for several seconds. Asking whether one is up (GET
// /v1/panel does, for the dashboard's banner) doesn't wait for it, and only one login is sent
// however many reads want one.
func TestStatusDoesNotWaitForALogin(t *testing.T) {
	slow := fast
	slow.LoginRetry = 700 * time.Millisecond
	p, m := rig(t, slow, "udl123")
	p.Lock(func(p *fakepanel.Panel) { p.IgnoreLogins = 100 })
	ctx := context.Background()
	done := make(chan error, 3)
	for range 3 {
		go func() { _, err := m.Read(ctx, link.Normal, zoneName, 10, 0); done <- err }()
	}
	time.Sleep(100 * time.Millisecond) // the login is under way
	start := time.Now()
	up, _ := m.Status()
	m.BusyUntil()
	m.PausedUntil()
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Errorf("the status waited %v for the login", took.Round(time.Millisecond))
	}
	if up {
		t.Error("logged in, with the login unanswered")
	}
	for range 3 {
		if err := <-done; !errors.Is(err, panelmem.ErrBusy) {
			t.Errorf("a read while the panel ignores logins: %v, want ErrBusy", err)
		}
	}
	left := 0
	p.Lock(func(p *fakepanel.Panel) { left = p.IgnoreLogins; p.IgnoreLogins = 0 })
	if asked := 100 - left; asked > 4 { // a login, its second try, and the link resending each once
		t.Errorf("%d login requests for three reads at once, want one read's 4", asked)
	}
}
