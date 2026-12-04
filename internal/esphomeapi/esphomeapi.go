// Package esphomeapi carries a serial port over an ESPHome device's encrypted native API, using
// the device's serial_proxy component. Dial returns a net.Conn whose bytes are the serial line's,
// so the rest of the service can't tell it from the old raw TCP bridge.
//
// Only what that needs is implemented: the Noise handshake (Noise_NNpsk0_25519_ChaChaPoly_SHA256,
// keyed with the device's api.encryption.key), hello, device info, the serial proxy messages,
// ping and disconnect. Message numbers and fields are from esphome/components/api/api.proto
// (ESPHome 2026.11.2). serial_proxy is experimental upstream, so check this against api.proto
// before flashing a newer ESPHome onto the bridge.
package esphomeapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/flynn/noise"
	"google.golang.org/protobuf/encoding/protowire"
)

// Message types (api.proto option (id)).
const (
	msgHelloRequest               = 1
	msgHelloResponse              = 2
	msgDisconnectRequest          = 5
	msgDisconnectResponse         = 6
	msgPingRequest                = 7
	msgPingResponse               = 8
	msgDeviceInfoRequest          = 9
	msgDeviceInfoResponse         = 10
	msgSerialProxyDataReceived    = 139
	msgSerialProxyWriteRequest    = 140
	msgSerialProxyRequest         = 144
	msgSerialProxyRequestResponse = 147
)

// SerialProxyRequestType and SerialProxyStatus values.
const (
	reqSubscribe = 0

	statusOK             = 0
	statusAssumedSuccess = 1
	statusPortInUse      = 5
)

// API version we speak. The device answers subscribe requests with a status from 1.16 on.
const (
	apiMajor = 1
	apiMinor = 19
)

const (
	clientInfo   = "texecom-service"
	maxChunk     = 1024             // serial bytes per write message; Connect and UDL frames are far smaller
	pingEvery    = 20 * time.Second // keeps NAT-less idle links honest and detects a dead device
	readTimeout  = 3 * pingEvery    // no frame (not even a ping reply) for this long: the link is dead
	writeTimeout = 5 * time.Second
)

var (
	// ErrPortInUse: another API client (Home Assistant, a second service) holds the serial proxy.
	ErrPortInUse = errors.New("serial proxy is in use by another API client")
	// ErrNoSerialProxy: the device has no serial proxy by that name (old firmware, or a typo).
	ErrNoSerialProxy = errors.New("device has no such serial proxy")
	// ErrHandshake: the device refused the Noise handshake, usually a wrong key.
	ErrHandshake = errors.New("encryption handshake failed (wrong API key?)")
	// ErrDeviceDisconnected: the device asked to end the session (it's rebooting, say).
	ErrDeviceDisconnected = errors.New("device ended the API session")
)

// Conn is one subscription to a serial proxy. It implements net.Conn.
type Conn struct {
	tcp      net.Conn
	send     *noise.CipherState
	recv     *noise.CipherState
	instance uint32
	// Name is the device's name, from its hello.
	Name string

	wmu sync.Mutex // one encrypted frame at a time: the cipher's nonce counts them

	data    chan []byte // serial bytes from the reader
	pending []byte      // the rest of a chunk Read didn't have room for
	early   [][]byte    // serial bytes that arrived during setup

	rmu          sync.Mutex
	readDeadline time.Time

	done chan struct{}
	once sync.Once
	err  error
	log  *slog.Logger
}

var _ net.Conn = (*Conn)(nil)

// Dial connects to addr (host:6053), authenticates with key (the 32 raw bytes of the device's
// base64 api.encryption.key) and subscribes to the serial proxy called proxy ("" takes the first).
func Dial(ctx context.Context, addr string, key []byte, proxy string) (*Conn, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("esphome api: key must be 32 bytes, got %d", len(key))
	}
	tcp, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &Conn{tcp: tcp, data: make(chan []byte, 256), done: make(chan struct{}),
		log: slog.With("component", "esphomeapi")}
	if dl, ok := ctx.Deadline(); ok {
		tcp.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { tcp.SetDeadline(time.Unix(1, 0)) })
	err = c.setup(key, proxy)
	stopped := stop()
	if err == nil && !stopped {
		err = ctx.Err() // ctx ended as setup finished: the deadline may have hit mid-frame
	}
	if err != nil {
		tcp.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("esphome api: %w (%v)", ctx.Err(), err)
		}
		return nil, fmt.Errorf("esphome api: %w", err)
	}
	tcp.SetDeadline(time.Time{})
	go c.reader()
	go c.pinger()
	return c, nil
}

// --------------------------------------------------------------------------------- setup

func (c *Conn) setup(key []byte, proxy string) error {
	if err := c.handshake(key); err != nil {
		return err
	}

	var hello []byte
	hello = protowire.AppendTag(hello, 1, protowire.BytesType)
	hello = protowire.AppendString(hello, clientInfo)
	hello = protowire.AppendTag(hello, 2, protowire.VarintType)
	hello = protowire.AppendVarint(hello, apiMajor)
	hello = protowire.AppendTag(hello, 3, protowire.VarintType)
	hello = protowire.AppendVarint(hello, apiMinor)
	if err := c.writeMessage(msgHelloRequest, hello); err != nil {
		return err
	}
	resp, err := c.await(msgHelloResponse)
	if err != nil {
		return err
	}
	var major uint64
	walk(resp, func(num protowire.Number, v []byte, n uint64) {
		switch num {
		case 1:
			major = n
		case 4:
			c.Name = string(v)
		}
	})
	if major != apiMajor {
		return fmt.Errorf("device speaks API %d.x, we speak %d.x", major, apiMajor)
	}

	if err := c.writeMessage(msgDeviceInfoRequest, nil); err != nil {
		return err
	}
	if resp, err = c.await(msgDeviceInfoResponse); err != nil {
		return err
	}
	var names []string
	walk(resp, func(num protowire.Number, v []byte, _ uint64) {
		if num == 25 { // repeated SerialProxyInfo serial_proxies; the API addresses them by index
			name := ""
			walk(v, func(num protowire.Number, v []byte, _ uint64) {
				if num == 1 {
					name = string(v)
				}
			})
			names = append(names, name)
		}
	})
	found := false
	for i, n := range names {
		if proxy == "" || n == proxy {
			c.instance, found = uint32(i), true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w %q on %s (it has %q)", ErrNoSerialProxy, proxy, c.Name, names)
	}

	var sub []byte
	sub = protowire.AppendTag(sub, 1, protowire.VarintType)
	sub = protowire.AppendVarint(sub, uint64(c.instance))
	sub = protowire.AppendTag(sub, 2, protowire.VarintType)
	sub = protowire.AppendVarint(sub, reqSubscribe)
	if err := c.writeMessage(msgSerialProxyRequest, sub); err != nil {
		return err
	}
	for {
		if resp, err = c.await(msgSerialProxyRequestResponse); err != nil {
			return err
		}
		var typ, status uint64
		var msg string
		walk(resp, func(num protowire.Number, v []byte, n uint64) {
			switch num {
			case 2:
				typ = n
			case 3:
				status = n
			case 4:
				msg = string(v)
			}
		})
		if typ != reqSubscribe {
			continue
		}
		switch status {
		case statusOK, statusAssumedSuccess:
			return nil
		case statusPortInUse:
			return ErrPortInUse
		default:
			return fmt.Errorf("subscribe refused: status %d %s", status, msg)
		}
	}
}

// handshake runs the Noise NNpsk0 exchange. Frames are 0x01, a big-endian length, then the
// payload. The client sends an empty hello and its handshake message; the device answers with
// its own hello (0x01, name, MAC) and the handshake reply (0x00 + message, or an error text).
func (c *Conn) handshake(key []byte) error {
	clientHello := []byte{} // no flags defined yet
	prologue := append([]byte("NoiseAPIInit"), byte(len(clientHello)>>8), byte(len(clientHello)))
	prologue = append(prologue, clientHello...)
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:           noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256),
		Pattern:               noise.HandshakeNN,
		Initiator:             true,
		Prologue:              prologue,
		PresharedKey:          key,
		PresharedKeyPlacement: 0,
	})
	if err != nil {
		return err
	}
	msg1, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return err
	}
	out := frame(nil, clientHello)
	out = frame(out, append([]byte{0}, msg1...))
	if _, err := c.tcp.Write(out); err != nil {
		return err
	}

	serverHello, err := c.readFrame()
	if err != nil {
		return err
	}
	if len(serverHello) == 0 || serverHello[0] != 0x01 {
		return fmt.Errorf("device chose an unknown protocol (% x)", serverHello[:min(len(serverHello), 1)])
	}
	reply, err := c.readFrame()
	if err != nil {
		return err
	}
	if len(reply) == 0 || reply[0] != 0 {
		reason := ""
		if len(reply) > 1 {
			reason = string(reply[1:])
		}
		return fmt.Errorf("%w: %s", ErrHandshake, reason)
	}
	_, cs1, cs2, err := hs.ReadMessage(nil, reply[1:])
	if err != nil {
		return fmt.Errorf("%w: %v", ErrHandshake, err)
	}
	c.send, c.recv = cs1, cs2 // the initiator sends with the first
	return nil
}

// await reads messages until one of type want, answering pings and keeping serial data that
// arrives on the way.
func (c *Conn) await(want uint16) ([]byte, error) {
	for {
		typ, data, err := c.readMessage()
		if err != nil {
			return nil, err
		}
		if typ == want {
			return data, nil
		}
		if err := c.handle(typ, data, func(b []byte) { c.early = append(c.early, b) }); err != nil {
			return nil, err
		}
	}
}

// handle deals with the messages that can arrive at any time.
func (c *Conn) handle(typ uint16, data []byte, serial func([]byte)) error {
	switch typ {
	case msgPingRequest:
		return c.writeMessage(msgPingResponse, nil)
	case msgDisconnectRequest:
		c.writeMessage(msgDisconnectResponse, nil)
		return ErrDeviceDisconnected
	case msgSerialProxyDataReceived:
		var instance uint64
		var payload []byte
		walk(data, func(num protowire.Number, v []byte, n uint64) {
			switch num {
			case 1:
				instance = n
			case 2:
				payload = v
			}
		})
		if uint32(instance) == c.instance && len(payload) > 0 {
			serial(append([]byte(nil), payload...))
		}
	case msgSerialProxyRequestResponse:
		var status uint64
		walk(data, func(num protowire.Number, _ []byte, n uint64) {
			if num == 3 {
				status = n
			}
		})
		if status != statusOK && status != statusAssumedSuccess {
			c.log.Warn("serial proxy request refused", "status", status)
		}
	}
	return nil // anything else (a ping reply, state the device pushes) is ignored
}

// ------------------------------------------------------------------------- goroutines

func (c *Conn) reader() {
	for {
		c.tcp.SetReadDeadline(time.Now().Add(readTimeout))
		typ, data, err := c.readMessage()
		if err != nil {
			c.fail(err)
			return
		}
		err = c.handle(typ, data, func(b []byte) {
			select {
			case c.data <- b:
			case <-c.done:
			}
		})
		if err != nil {
			c.fail(err)
			return
		}
	}
}

func (c *Conn) pinger() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if err := c.writeMessage(msgPingRequest, nil); err != nil {
				c.fail(err)
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *Conn) fail(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.done)
		c.tcp.Close()
	})
}

// ---------------------------------------------------------------------------- net.Conn

// Read returns serial bytes from the panel.
func (c *Conn) Read(b []byte) (int, error) {
	if len(c.pending) == 0 && len(c.early) > 0 {
		c.pending, c.early = c.early[0], c.early[1:]
	}
	if len(c.pending) == 0 {
		c.rmu.Lock()
		dl := c.readDeadline
		c.rmu.Unlock()
		var timeout <-chan time.Time
		if !dl.IsZero() {
			t := time.NewTimer(time.Until(dl))
			defer t.Stop()
			timeout = t.C
		}
		select {
		case c.pending = <-c.data:
		case <-c.done:
			select {
			case c.pending = <-c.data: // bytes that arrived before the end
			default:
				if errors.Is(c.err, net.ErrClosed) {
					return 0, io.EOF
				}
				return 0, c.err
			}
		case <-timeout:
			return 0, os.ErrDeadlineExceeded
		}
	}
	n := copy(b, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// Write sends serial bytes to the panel.
func (c *Conn) Write(b []byte) (int, error) {
	sent := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), maxChunk)]
		var m []byte
		m = protowire.AppendTag(m, 1, protowire.VarintType)
		m = protowire.AppendVarint(m, uint64(c.instance))
		m = protowire.AppendTag(m, 2, protowire.BytesType)
		m = protowire.AppendBytes(m, chunk)
		if err := c.writeMessage(msgSerialProxyWriteRequest, m); err != nil {
			c.fail(err)
			return sent, err
		}
		sent += len(chunk)
		b = b[len(chunk):]
	}
	return sent, nil
}

// Close ends the session, telling the device first so it frees the serial proxy at once.
func (c *Conn) Close() error {
	select {
	case <-c.done:
	default:
		c.writeMessage(msgDisconnectRequest, nil) // best effort
	}
	c.fail(net.ErrClosed)
	return nil
}

func (c *Conn) LocalAddr() net.Addr  { return c.tcp.LocalAddr() }
func (c *Conn) RemoteAddr() net.Addr { return c.tcp.RemoteAddr() }

func (c *Conn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

func (c *Conn) SetReadDeadline(t time.Time) error {
	c.rmu.Lock()
	c.readDeadline = t
	c.rmu.Unlock()
	return nil
}

// SetWriteDeadline is accepted and ignored: every write times out after 5 s on its own, since
// pings share the socket.
func (c *Conn) SetWriteDeadline(time.Time) error { return nil }

// ------------------------------------------------------------------------------ framing

func frame(dst, payload []byte) []byte {
	return append(append(dst, 0x01, byte(len(payload)>>8), byte(len(payload))), payload...)
}

func (c *Conn) readFrame() ([]byte, error) {
	var h [3]byte
	if _, err := io.ReadFull(c.tcp, h[:]); err != nil {
		return nil, err
	}
	if h[0] != 0x01 {
		if h[0] == 0x00 {
			return nil, errors.New("device's API is not encrypted (no api.encryption.key in its config?)")
		}
		return nil, fmt.Errorf("bad frame indicator %#x", h[0])
	}
	b := make([]byte, int(h[1])<<8|int(h[2]))
	if _, err := io.ReadFull(c.tcp, b); err != nil {
		return nil, err
	}
	return b, nil
}

func (c *Conn) readMessage() (uint16, []byte, error) {
	f, err := c.readFrame()
	if err != nil {
		return 0, nil, err
	}
	p, err := c.recv.Decrypt(nil, nil, f)
	if err != nil {
		return 0, nil, fmt.Errorf("decrypt: %w", err)
	}
	if len(p) < 4 {
		return 0, nil, fmt.Errorf("short message (%d bytes)", len(p))
	}
	typ := uint16(p[0])<<8 | uint16(p[1])
	n := int(p[2])<<8 | int(p[3])
	if n > len(p)-4 {
		return 0, nil, fmt.Errorf("message %d claims %d bytes, has %d", typ, n, len(p)-4)
	}
	return typ, p[4 : 4+n], nil
}

func (c *Conn) writeMessage(typ uint16, data []byte) error {
	if len(data) > 0xFFFF-4-16 {
		return fmt.Errorf("message %d too long", typ)
	}
	p := append([]byte{byte(typ >> 8), byte(typ), byte(len(data) >> 8), byte(len(data))}, data...)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	ct, err := c.send.Encrypt(nil, nil, p)
	if err != nil {
		return err
	}
	c.tcp.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = c.tcp.Write(frame(nil, ct))
	return err
}

// walk calls f for each field of a protobuf message: v for length-delimited fields, n for
// varints. Malformed input stops the walk.
func walk(b []byte, f func(num protowire.Number, v []byte, n uint64)) {
	for len(b) > 0 {
		num, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			return
		}
		b = b[l:]
		switch typ {
		case protowire.VarintType:
			n, l := protowire.ConsumeVarint(b)
			if l < 0 {
				return
			}
			f(num, nil, n)
			b = b[l:]
		case protowire.BytesType:
			v, l := protowire.ConsumeBytes(b)
			if l < 0 {
				return
			}
			f(num, v, 0)
			b = b[l:]
		default:
			l := protowire.ConsumeFieldValue(num, typ, b)
			if l < 0 {
				return
			}
			b = b[l:]
		}
	}
}
