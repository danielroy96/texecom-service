package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Priority orders requests waiting for the line. A request in flight always finishes first.
type Priority int

const (
	High   Priority = iota // arm, disarm, reset: what a person is waiting on
	Normal                 // Connect state and keep-alives, small gateway reads
	Low                    // bulk UDL reads (backups, the event log)
)

var (
	ErrHangup  = errors.New("panel ended the session (+++)")
	ErrClosed  = errors.New("link closed")
	ErrTimeout = errors.New("no reply from the panel")
	// ErrForbidden: a command in connect.Forbidden, refused before it reaches the panel.
	ErrForbidden = errors.New("forbidden command")
)

// Options are the protocol timings. The zero value is filled with the defaults.
type Options struct {
	CmdTimeout time.Duration // per Connect attempt; the spec suggests 2-3 s
	CmdRetries int           // a reply can be lost when an event collides with it
	UDLTimeout time.Duration // per UDL attempt; a 240-byte read takes ~0.25 s on the wire
	UDLRetries int           // every UDL request we send is safe to repeat
}

func (o *Options) fill() {
	if o.CmdTimeout == 0 {
		o.CmdTimeout = 2 * time.Second
	}
	if o.CmdRetries == 0 {
		o.CmdRetries = 3
	}
	if o.UDLTimeout == 0 {
		o.UDLTimeout = 2 * time.Second
	}
	if o.UDLRetries == 0 {
		o.UDLRetries = 2
	}
}

type result struct {
	data []byte
	err  error
}

type request struct {
	ctx     context.Context
	udl     bool
	cmd     byte   // Connect
	body    []byte // Connect body, or the UDL frame body
	timeout time.Duration
	reply   chan result
}

// Link is one connection to the bridge, from connecting until it fails or is closed.
type Link struct {
	conn       net.Conn
	opts       Options
	onMessage  func(Frame)
	queues     [3]chan *request
	replies    chan any // Frame (R) and UDLReply, from the reader
	udlPending atomic.Bool
	done       chan struct{}
	once       sync.Once
	err        error
	seq        byte
	log        *slog.Logger
}

// New starts the link's reader and sender. onMessage gets the panel's 'M' frames (repeats
// dropped) on the reader goroutine: it must not wait on the link itself.
func New(conn net.Conn, opts Options, onMessage func(Frame)) *Link {
	opts.fill()
	l := &Link{conn: conn, opts: opts, onMessage: onMessage, replies: make(chan any, 16),
		done: make(chan struct{}), log: slog.With("component", "link")}
	for i := range l.queues {
		l.queues[i] = make(chan *request)
	}
	go l.read()
	go l.send()
	return l
}

func (l *Link) Done() <-chan struct{} { return l.done }

// Err is why the link ended (after Done).
func (l *Link) Err() error { return l.err }

func (l *Link) Close() { l.fail(ErrClosed) }

func (l *Link) fail(err error) {
	l.once.Do(func() {
		l.err = err
		close(l.done)
		l.conn.Close()
	})
}

// Request sends a Connect command and returns the response's data (after the command byte).
// Commands in connect.Forbidden, and connect.Guarded ones with a body their check refuses, are
// refused without sending anything.
func (l *Link) Request(ctx context.Context, p Priority, cmd byte, body []byte) ([]byte, error) {
	if what, bad := connect.Forbidden[cmd]; bad {
		return nil, fmt.Errorf("%w: Connect command %d (%s) is never sent", ErrForbidden, cmd, what)
	}
	if ok, guarded := connect.Guarded[cmd]; guarded && !ok(body) {
		return nil, fmt.Errorf("%w: Connect command %d with body % x", ErrForbidden, cmd, body)
	}
	return l.submit(ctx, p, &request{cmd: cmd, body: body, timeout: l.opts.CmdTimeout})
}

// Acked sends a Connect command and reports whether the panel ACKed it.
func (l *Link) Acked(ctx context.Context, p Priority, cmd byte, body []byte) (bool, error) {
	r, err := l.Request(ctx, p, cmd, body)
	if err != nil {
		return false, err
	}
	if len(r) == 0 || (r[0] != connect.ACK && r[0] != connect.NAK) {
		l.log.Warn("unexpected reply", "cmd", cmd, "reply", fmt.Sprintf("% x", r))
	}
	return len(r) > 0 && r[0] == connect.ACK, nil
}

// UDL sends one UDL frame and returns the reply's body. UDL has no sequence numbers: the reply
// is the next UDL frame. timeout 0 means the default.
func (l *Link) UDL(ctx context.Context, p Priority, body []byte, timeout time.Duration) ([]byte, error) {
	if timeout == 0 {
		timeout = l.opts.UDLTimeout
	}
	return l.submit(ctx, p, &request{udl: true, body: body, timeout: timeout})
}

func (l *Link) submit(ctx context.Context, p Priority, r *request) ([]byte, error) {
	r.ctx, r.reply = ctx, make(chan result, 1)
	select {
	case l.queues[p] <- r:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.done:
		return nil, l.err
	}
	select {
	case res := <-r.reply:
		return res.data, res.err
	case <-l.done:
		return nil, l.err
	}
}

// ------------------------------------------------------------------------ the two goroutines

func (l *Link) read() {
	var p Parser
	var lastMsg = -1
	buf := make([]byte, 4096)
	for {
		n, err := l.conn.Read(buf)
		if err != nil {
			l.fail(fmt.Errorf("bridge connection: %w", err))
			return
		}
		p.UDLPending = l.udlPending.Load()
		for _, item := range p.Feed(buf[:n]) {
			switch it := item.(type) {
			case Hangup:
				l.fail(ErrHangup)
				return
			case Frame:
				switch it.Kind {
				case 'R':
					l.deliver(it)
				case 'M':
					if int(it.Seq) == lastMsg {
						continue // the panel resent it
					}
					lastMsg = int(it.Seq)
					l.onMessage(it)
				}
			case UDLReply:
				l.deliver(it)
			}
		}
	}
}

func (l *Link) deliver(item any) {
	select {
	case l.replies <- item:
	default:
		l.log.Debug("dropped a stray reply")
	}
}

// next picks the waiting request with the highest priority.
func (l *Link) next() *request {
	q := l.queues
	select {
	case r := <-q[High]:
		return r
	default:
	}
	select {
	case r := <-q[High]:
		return r
	case r := <-q[Normal]:
		return r
	default:
	}
	select {
	case r := <-q[High]:
		return r
	case r := <-q[Normal]:
		return r
	case r := <-q[Low]:
		return r
	case <-l.done:
		return nil
	}
}

func (l *Link) send() {
	for {
		r := l.next()
		if r == nil {
			return
		}
		var res result
		if r.ctx.Err() != nil {
			res.err = r.ctx.Err()
		} else if r.udl {
			res.data, res.err = l.doUDL(r)
		} else {
			res.data, res.err = l.doConnect(r)
		}
		r.reply <- res
	}
}

func (l *Link) drain() {
	for {
		select {
		case <-l.replies:
		default:
			return
		}
	}
}

func (l *Link) write(b []byte) error {
	l.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := l.conn.Write(b); err != nil {
		l.fail(fmt.Errorf("bridge connection: %w", err))
		return l.err
	}
	return nil
}

func (l *Link) doConnect(r *request) ([]byte, error) {
	seq := l.seq
	l.seq++
	frame := connect.Command(seq, r.cmd, r.body)
	l.drain()
	for range l.opts.CmdRetries {
		if err := l.write(frame); err != nil {
			return nil, err
		}
		timer := time.NewTimer(r.timeout)
	wait:
		for {
			select {
			case item := <-l.replies:
				f, ok := item.(Frame)
				if ok && f.Seq == seq && len(f.Payload) > 0 && f.Payload[0] == r.cmd {
					timer.Stop()
					return f.Payload[1:], nil
				}
				l.log.Debug("stray reply", "want_seq", seq)
			case <-timer.C:
				l.log.Debug("no reply: resending", "cmd", r.cmd, "seq", seq)
				break wait
			case <-l.done:
				timer.Stop()
				return nil, l.err
			}
		}
	}
	return nil, fmt.Errorf("%w to Connect command %d", ErrTimeout, r.cmd)
}

func (l *Link) doUDL(r *request) ([]byte, error) {
	l.udlPending.Store(true)
	defer l.udlPending.Store(false)
	l.drain()
	frame := udl.Frame(r.body)
	for range l.opts.UDLRetries {
		if err := l.write(frame); err != nil {
			return nil, err
		}
		timer := time.NewTimer(r.timeout)
	wait:
		for {
			select {
			case item := <-l.replies:
				if u, ok := item.(UDLReply); ok {
					timer.Stop()
					return u.Body, nil
				}
			case <-timer.C:
				l.log.Debug("no UDL reply: resending", "cmd", string(r.body[:1]))
				break wait
			case <-l.done:
				timer.Stop()
				return nil, l.err
			}
		}
	}
	return nil, fmt.Errorf("%w to UDL %q", ErrTimeout, r.body[:1])
}
