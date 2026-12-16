package link

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/udl"
)

func logMessage(seq byte) []byte {
	payload := append([]byte{connect.MsgLog, 53, 0x09, 1, 1}, binary.LittleEndian.AppendUint32(nil, 0x691a4d17)...)
	return connect.MessageFrame(seq, payload)
}

func TestParserSeparatesConnectMessageFromUDLReply(t *testing.T) {
	// Captured shape: straight after the UDL login, a Connect log message ("Download Start")
	// came ahead of the UDL banner on the same line.
	p := Parser{UDLPending: true}
	out := p.Feed(append(logMessage(0x7D), udl.Frame([]byte("ZElite 64    V6.06.02"))...))
	if len(out) != 2 {
		t.Fatalf("got %d items", len(out))
	}
	f := out[0].(Frame)
	if f.Kind != 'M' || connect.DecodeMessage(f.Payload).(connect.LogEvent).Name != "Download Start" {
		t.Errorf("first item %+v", f)
	}
	if r := out[1].(UDLReply); string(r.Body) != "ZElite 64    V6.06.02" {
		t.Errorf("second item %q", r.Body)
	}
}

func TestParserReadsUDLReplyThatStartsWithT(t *testing.T) {
	// A 109-byte read's reply is 116 = 't' bytes long. Its second byte is 'I', never R/M/C.
	req := udl.ReadRequest(udl.Config, 0, 109)
	data := make([]byte, 109)
	for i := range data {
		data[i] = byte(i)
	}
	reply := udl.Frame(append(append([]byte{'I'}, req[1:]...), data...))
	if reply[0] != 't' {
		t.Fatal("test setup")
	}
	p := Parser{UDLPending: true}
	if out := p.Feed(reply[:50]); len(out) != 0 {
		t.Fatalf("partial: %v", out)
	}
	out := p.Feed(reply[50:])
	if len(out) != 1 || !bytes.Equal(out[0].(UDLReply).Body, reply[1:len(reply)-1]) {
		t.Errorf("got %v", out)
	}
}

func TestParserIgnoresUDLWhenNoneIsDue(t *testing.T) {
	var p Parser
	if out := p.Feed(udl.Frame(udl.HeartbeatReply)); len(out) != 0 || p.Dropped != 5 {
		t.Errorf("got %v, dropped %d", out, p.Dropped)
	}
}

func TestParserNoiseSplitFramesAndHangup(t *testing.T) {
	var p Parser
	resp := connect.ResponseFrame(1, []byte{connect.CmdLogin, connect.ACK})
	if out := p.Feed(append([]byte("\x00\xffxyz"), resp[:3]...)); len(out) != 0 {
		t.Fatal("partial frame returned")
	}
	bad := append(bytes.Clone(resp[:len(resp)-1]), 0)
	out := p.Feed(append(append(append(resp[3:], "junk"...), bad...), "+++"...))
	if len(out) != 2 || out[0].(Frame).Seq != 1 {
		t.Fatalf("got %v", out)
	}
	if _, ok := out[1].(Hangup); !ok {
		t.Errorf("no hangup: %v", out)
	}
}

// panelEnd answers each Connect command after a delay, and records the order it got them.
type panelEnd struct {
	conn  net.Conn
	mu    sync.Mutex
	order []byte
}

func (p *panelEnd) run(delay time.Duration) {
	var parser Parser
	buf := make([]byte, 1024)
	for {
		n, err := p.conn.Read(buf)
		if err != nil {
			return
		}
		for _, it := range parser.Feed(buf[:n]) {
			f := it.(Frame)
			p.mu.Lock()
			p.order = append(p.order, f.Payload[0])
			p.mu.Unlock()
			time.Sleep(delay)
			p.conn.Write(connect.ResponseFrame(f.Seq, []byte{f.Payload[0], connect.ACK}))
		}
	}
}

func TestHighPriorityGoesFirst(t *testing.T) {
	a, b := net.Pipe()
	end := &panelEnd{conn: b}
	go end.run(30 * time.Millisecond)
	l := New(a, Options{}, func(Frame) {})
	defer l.Close()
	ctx := context.Background()
	var wg sync.WaitGroup
	// One request in flight, three low-priority ones waiting, then a high-priority one.
	start := func(p Priority, cmd byte) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Request(ctx, p, cmd, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	start(Normal, 1)
	time.Sleep(10 * time.Millisecond)
	for _, cmd := range []byte{20, 22, 23} {
		start(Low, cmd)
	}
	time.Sleep(10 * time.Millisecond)
	start(High, 9)
	wg.Wait()
	end.mu.Lock()
	defer end.mu.Unlock()
	if end.order[0] != 1 || end.order[1] != 9 {
		t.Errorf("order %v: the high-priority request should go straight after the one in flight", end.order)
	}
}

func TestTimeoutAndClose(t *testing.T) {
	a, b := net.Pipe()
	go func() { // a panel that never answers
		buf := make([]byte, 64)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
		}
	}()
	l := New(a, Options{CmdTimeout: 20 * time.Millisecond, CmdRetries: 2}, func(Frame) {})
	if _, err := l.Request(context.Background(), Normal, 1, nil); err == nil {
		t.Error("no timeout")
	}
	b.Close()
	select {
	case <-l.Done():
	case <-time.After(time.Second):
		t.Error("link didn't notice the connection closing")
	}
	if _, err := l.Request(context.Background(), Normal, 1, nil); err == nil {
		t.Error("request on a closed link")
	}
}

// The commands that could reboot the panel, sound the bell or change users never leave the link.
func TestForbiddenCommandsAreNeverSent(t *testing.T) {
	a, b := net.Pipe()
	sent := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64)
		n, err := b.Read(buf)
		if err == nil {
			sent <- buf[:n]
		}
	}()
	l := New(a, Options{CmdTimeout: 20 * time.Millisecond, CmdRetries: 1}, func(Frame) {})
	defer l.Close()
	for _, cmd := range []byte{0xE0, 0xE1, 0xE2, 21, 26, 28, 38, 39} {
		if _, err := l.Request(context.Background(), High, cmd, []byte{1}); !errors.Is(err, ErrForbidden) {
			t.Errorf("command %d: %v", cmd, err)
		}
		if _, err := l.Acked(context.Background(), High, cmd, nil); !errors.Is(err, ErrForbidden) {
			t.Errorf("command %d acked: %v", cmd, err)
		}
	}
	// Set PC Outputs only without its X-10 half, and only with all four bytes.
	for _, body := range [][]byte{{1, 1, 0, 1}, {1, 1, 1, 0}, {1, 1}, nil, {1, 1, 0, 0, 0}} {
		if _, err := l.Request(context.Background(), High, 19, body); !errors.Is(err, ErrForbidden) {
			t.Errorf("command 19 % x: %v", body, err)
		}
	}
	select {
	case f := <-sent:
		t.Errorf("a frame reached the panel: % x", f)
	case <-time.After(50 * time.Millisecond):
	}
}

// silentPanel counts what reaches it, Connect commands and UDL requests by their first byte, and
// answers a keypress only if late is set, that long after it arrives.
type silentPanel struct {
	conn net.Conn
	late time.Duration
	mu   sync.Mutex
	got  map[byte]int
}

func (p *silentPanel) run() {
	parser := Parser{UDLPending: true}
	buf := make([]byte, 1024)
	for {
		n, err := p.conn.Read(buf)
		if err != nil {
			return
		}
		for _, it := range parser.Feed(buf[:n]) {
			var first byte
			switch it := it.(type) {
			case Frame:
				first = it.Payload[0]
				if first == connect.CmdKeyPress && p.late > 0 {
					seq := it.Seq
					time.AfterFunc(p.late, func() { p.conn.Write(connect.ResponseFrame(seq, []byte{first, connect.ACK})) })
				}
			case UDLReply:
				first = it.Body[0]
			}
			p.mu.Lock()
			p.got[first]++
			p.mu.Unlock()
		}
	}
}

func (p *silentPanel) count(b byte) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.got[b]
}

// A keypress whose reply is lost is never sent again: the panel would act on it twice (a second
// No flips a System Config option back). Reads still are.
func TestKeypressesAreSentOnce(t *testing.T) {
	a, b := net.Pipe()
	panel := &silentPanel{conn: b, got: map[byte]int{}}
	go panel.run()
	const timeout = 20 * time.Millisecond
	l := New(a, Options{CmdTimeout: timeout, CmdRetries: 3, UDLTimeout: timeout, UDLRetries: 2}, func(Frame) {})
	defer l.Close()
	ctx := context.Background()

	began := time.Now()
	if _, err := l.Request(ctx, High, connect.CmdKeyPress, []byte{0x0F}); !errors.Is(err, ErrTimeout) {
		t.Errorf("Connect keypress: %v", err)
	}
	if took := time.Since(began); took < 3*timeout {
		t.Errorf("Connect keypress gave up after %v: it should wait as long as three sends would", took)
	}
	if _, err := l.UDL(ctx, High, []byte{udl.Key, 1, 0x0F}, 0); !errors.Is(err, ErrTimeout) {
		t.Errorf("UDL keypress: %v", err)
	}
	if _, err := l.Request(ctx, Normal, connect.CmdGetLCDDisplay, nil); !errors.Is(err, ErrTimeout) {
		t.Errorf("Connect read: %v", err)
	}
	if _, err := l.UDL(ctx, Normal, udl.ReadRequest(udl.Config, 0x1180, 16), 0); !errors.Is(err, ErrTimeout) {
		t.Errorf("UDL read: %v", err)
	}
	time.Sleep(10 * time.Millisecond) // the last frame through the pipe
	for _, c := range []struct {
		what  string
		first byte
		want  int
	}{
		{"Connect keypress", connect.CmdKeyPress, 1},
		{"UDL keypress", udl.Key, 1},
		{"Connect read", connect.CmdGetLCDDisplay, 3},
		{"UDL read", 'O', 2},
	} {
		if n := panel.count(c.first); n != c.want {
			t.Errorf("%s sent %d times, want %d", c.what, n, c.want)
		}
	}
}

// A keypress reply that comes late, after the first send's timeout, still counts.
func TestLateKeypressReply(t *testing.T) {
	a, b := net.Pipe()
	const timeout = 20 * time.Millisecond
	panel := &silentPanel{conn: b, got: map[byte]int{}, late: 2 * timeout}
	go panel.run()
	l := New(a, Options{CmdTimeout: timeout, CmdRetries: 3}, func(Frame) {})
	defer l.Close()
	if ok, err := l.Acked(context.Background(), High, connect.CmdKeyPress, []byte{0x0F}); err != nil || !ok {
		t.Errorf("late reply: %v %v", ok, err)
	}
	if n := panel.count(connect.CmdKeyPress); n != 1 {
		t.Errorf("sent %d times", n)
	}
}
