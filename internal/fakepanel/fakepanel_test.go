package fakepanel_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/udl"
)

func dial(t *testing.T, p *fakepanel.Panel) *link.Link {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	l := link.New(conn, link.Options{CmdTimeout: 100 * time.Millisecond, UDLTimeout: 100 * time.Millisecond}, func(link.Frame) {})
	t.Cleanup(func() { l.Close(); ln.Close() })
	return l
}

// The fake answers Connect and UDL as the panel does: a login with the UDL password, then reads.
func TestConnectAndUDL(t *testing.T) {
	p := fakepanel.New("devpw")
	l := dial(t, p)
	ctx := context.Background()
	if ok, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte("wrong")); err != nil || ok {
		t.Fatalf("wrong password: %v %v", ok, err)
	}
	if ok, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte("devpw")); err != nil || !ok {
		t.Fatalf("login: %v %v", ok, err)
	}
	id, err := l.Request(ctx, link.Normal, connect.CmdGetPanelIdentification, nil)
	if err != nil || len(id) < 8 || string(id[:8]) != "Elite 64" {
		t.Fatalf("identification %q %v", id, err)
	}
	if _, err := l.UDL(ctx, link.Normal, []byte{udl.Login}, 0); err != nil {
		t.Fatalf("UDL challenge: %v", err)
	}
	if _, err := l.UDL(ctx, link.Normal, append([]byte{udl.Login}, "devpw"...), 0); err != nil {
		t.Fatalf("UDL login: %v", err)
	}
	req := udl.ReadRequest(udl.Config, 0x6090+32*8, 16) // zone 9's text
	reply, err := l.UDL(ctx, link.Normal, req, 0)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := udl.ReadData(req, reply); err != nil || string(data[:10]) != "Front Door" {
		t.Errorf("zone 9 text %q %v", data, err)
	}
}

// LoseReplies: the fake acts on the request but the reply never comes, for that command only.
func TestLoseReplies(t *testing.T) {
	p := fakepanel.New("devpw")
	p.LoseReplies = map[byte]int{connect.CmdKeyPress: 1}
	l := dial(t, p)
	ctx := context.Background()
	if _, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte("devpw")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Acked(ctx, link.High, connect.CmdKeyPress, []byte{0x0F}); !errors.Is(err, link.ErrTimeout) {
		t.Errorf("first keypress: %v", err)
	}
	if ok, err := l.Acked(ctx, link.High, connect.CmdKeyPress, []byte{0x0F}); err != nil || !ok {
		t.Errorf("second keypress: %v %v", ok, err)
	}
	var keys int
	p.Lock(func(p *fakepanel.Panel) { keys = len(p.ConnectKeys) })
	if keys != 2 {
		t.Errorf("%d keys pressed, want 2 (one per request)", keys)
	}
}

// Opening the front door while armed runs both entry delays, then alarms; disarming stops it.
func TestEnter(t *testing.T) {
	p := fakepanel.New("devpw")
	l := dial(t, p)
	ctx := context.Background()
	if ok, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte("devpw")); err != nil || !ok {
		t.Fatalf("login: %v %v", ok, err)
	}
	p.Lock(func(p *fakepanel.Panel) {
		p.Mem[0x0C68], p.Mem[0x0C69] = 1, 0 // Entry 1 delay
		p.Mem[0x0CA8], p.Mem[0x0CA9] = 1, 0 // second entry delay
	})
	state := func() string {
		data, err := l.Request(ctx, link.Normal, connect.CmdGetAreaFlags, []byte{0, connect.AreaFlagCount})
		if err != nil {
			t.Fatal(err)
		}
		return connect.AreaFlags{Size: 1, Data: data}.State(1)
	}
	p.Enter(9)
	if s := state(); s != "disarmed" {
		t.Fatalf("a door opened while disarmed: %s", s)
	}
	p.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	p.Enter(9)
	if s := state(); s != "pending" {
		t.Fatalf("after the door opened: %s", s)
	}
	for _, want := range []string{"pending", "triggered"} {
		time.Sleep(1100 * time.Millisecond)
		if s := state(); s != want {
			t.Fatalf("got %s, want %s", s, want)
		}
	}
}
