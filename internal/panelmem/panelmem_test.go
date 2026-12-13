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
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/testutil"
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

// Live memory is written only where LiveWritable allows (the control timers' byte): UDL's live
// write would put bytes anywhere in the panel's RAM.
func TestLiveWritesOnlyTimerControl(t *testing.T) {
	p, m := rig(t, fast, "udl123")
	ctx := context.Background()
	for _, w := range []struct {
		addr int
		data []byte
	}{{0x394E, []byte{1}}, {0x394C, []byte{1}}, {0x394D, []byte{1, 2}}, {0x394D, nil}, {0x0C0A, []byte("hello")}} {
		if err := m.WriteLive(ctx, w.addr, w.data); !errors.Is(err, panelmem.ErrLiveWrite) {
			t.Errorf("% x at %#x: %v", w.data, w.addr, err)
		}
	}
	if err := m.WriteLive(ctx, memmap.Elite64.TimerControl, []byte{0x05}); err != nil {
		t.Fatal(err)
	}
	var writes []fakepanel.LiveWrite
	var held byte
	p.Lock(func(p *fakepanel.Panel) { writes, held = p.LiveWrites, p.Live[0x394D] })
	if len(writes) != 1 || held != 0x05 {
		t.Errorf("live writes %v, 0x394D %02x", writes, held)
	}
}
