package esphomeapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/flynn/noise"
	"google.golang.org/protobuf/encoding/protowire"
)

// fakeDevice is the device side of the protocol, written from ESPHome's api_frame_helper_noise.cpp
// and api.proto, independently of the client's helpers where it matters (framing, prologue).
type fakeDevice struct {
	t        *testing.T
	key      []byte
	proxies  []string
	inUse    bool
	conn     net.Conn
	send     *noise.CipherState
	recv     *noise.CipherState
	written  chan []byte // serial bytes the client wrote
	pings    chan struct{}
	gotHello chan string
}

func newFakeDevice(t *testing.T, key []byte, proxies ...string) *fakeDevice {
	return &fakeDevice{t: t, key: key, proxies: proxies, written: make(chan []byte, 16),
		pings: make(chan struct{}, 16), gotHello: make(chan string, 1)}
}

func (d *fakeDevice) listen() string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		d.conn = conn
		d.serve()
	}()
	return ln.Addr().String()
}

func (d *fakeDevice) readFrame() ([]byte, error) {
	var h [3]byte
	if _, err := io.ReadFull(d.conn, h[:]); err != nil {
		return nil, err
	}
	if h[0] != 1 {
		d.t.Errorf("indicator %#x", h[0])
	}
	b := make([]byte, int(h[1])<<8|int(h[2]))
	_, err := io.ReadFull(d.conn, b)
	return b, err
}

func (d *fakeDevice) writeFrame(p []byte) {
	d.conn.Write(append([]byte{1, byte(len(p) >> 8), byte(len(p))}, p...))
}

func (d *fakeDevice) writeMessage(typ uint16, data []byte) {
	p := append([]byte{byte(typ >> 8), byte(typ), byte(len(data) >> 8), byte(len(data))}, data...)
	ct, err := d.send.Encrypt(nil, nil, p)
	if err != nil {
		d.t.Error(err)
	}
	d.writeFrame(ct)
}

func (d *fakeDevice) serve() {
	defer d.conn.Close()
	hello, err := d.readFrame()
	if err != nil {
		return
	}
	prologue := append([]byte("NoiseAPIInit"), byte(len(hello)>>8), byte(len(hello)))
	prologue = append(prologue, hello...)
	hs, _ := noise.NewHandshakeState(noise.Config{
		CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256),
		Pattern:     noise.HandshakeNN, Prologue: prologue, PresharedKey: d.key, PresharedKeyPlacement: 0,
	})
	msg1, err := d.readFrame()
	if err != nil {
		return
	}
	d.writeFrame([]byte("\x01texecom-bridge\x0048aff371bbf8\x00"))
	if msg1[0] != 0 {
		d.t.Errorf("handshake byte %#x", msg1[0])
	}
	if _, _, _, err := hs.ReadMessage(nil, msg1[1:]); err != nil {
		d.writeFrame([]byte("\x01Handshake MAC failure")) // what ESPHome sends for a wrong key
		return
	}
	msg2, cs1, cs2, _ := hs.WriteMessage(nil, nil)
	d.writeFrame(append([]byte{0}, msg2...))
	d.recv, d.send = cs1, cs2

	subscribed := false
	for {
		f, err := d.readFrame()
		if err != nil {
			return
		}
		p, err := d.recv.Decrypt(nil, nil, f)
		if err != nil {
			d.t.Errorf("decrypt: %v", err)
			return
		}
		typ := uint16(p[0])<<8 | uint16(p[1])
		data := p[4:]
		switch typ {
		case msgHelloRequest:
			walk(data, func(num protowire.Number, v []byte, _ uint64) {
				if num == 1 {
					d.gotHello <- string(v)
				}
			})
			var r []byte
			r = protowire.AppendTag(r, 1, protowire.VarintType)
			r = protowire.AppendVarint(r, 1)
			r = protowire.AppendTag(r, 2, protowire.VarintType)
			r = protowire.AppendVarint(r, 19)
			r = protowire.AppendTag(r, 4, protowire.BytesType)
			r = protowire.AppendString(r, "texecom-bridge")
			d.writeMessage(msgHelloResponse, r)
			d.writeMessage(msgPingRequest, nil) // a ping mid-setup must be answered, not choke it
		case msgDeviceInfoRequest:
			var r []byte
			r = protowire.AppendTag(r, 2, protowire.BytesType)
			r = protowire.AppendString(r, "texecom-bridge")
			for _, name := range d.proxies {
				var info []byte
				info = protowire.AppendTag(info, 1, protowire.BytesType)
				info = protowire.AppendString(info, name)
				info = protowire.AppendTag(info, 2, protowire.VarintType)
				info = protowire.AppendVarint(info, 0)
				r = protowire.AppendTag(r, 25, protowire.BytesType)
				r = protowire.AppendBytes(r, info)
			}
			d.writeMessage(msgDeviceInfoResponse, r)
		case msgSerialProxyRequest:
			var instance, reqType uint64
			walk(data, func(num protowire.Number, _ []byte, n uint64) {
				switch num {
				case 1:
					instance = n
				case 2:
					reqType = n
				}
			})
			status := uint64(statusOK)
			if d.inUse {
				status = statusPortInUse
			}
			var r []byte
			r = protowire.AppendTag(r, 1, protowire.VarintType)
			r = protowire.AppendVarint(r, instance)
			r = protowire.AppendTag(r, 2, protowire.VarintType)
			r = protowire.AppendVarint(r, reqType)
			r = protowire.AppendTag(r, 3, protowire.VarintType)
			r = protowire.AppendVarint(r, status)
			d.writeMessage(msgSerialProxyRequestResponse, r)
			subscribed = status == statusOK
		case msgSerialProxyWriteRequest:
			if !subscribed {
				d.t.Error("write before subscribe")
			}
			var instance uint64
			var b []byte
			walk(data, func(num protowire.Number, v []byte, n uint64) {
				switch num {
				case 1:
					instance = n
				case 2:
					b = v
				}
			})
			if instance != 1 {
				d.t.Errorf("write to instance %d", instance)
			}
			d.written <- append([]byte(nil), b...)
			// echo it back as the panel's reply, on our instance and on another one
			for _, inst := range []uint64{0, 1} {
				var r []byte
				r = protowire.AppendTag(r, 1, protowire.VarintType)
				r = protowire.AppendVarint(r, inst)
				r = protowire.AppendTag(r, 2, protowire.BytesType)
				r = protowire.AppendBytes(r, append([]byte(">"), b...))
				d.writeMessage(msgSerialProxyDataReceived, r)
			}
		case msgPingResponse:
			d.pings <- struct{}{}
		case msgDisconnectRequest:
			d.writeMessage(msgDisconnectResponse, nil)
			return
		}
	}
}

func key() []byte { return bytes.Repeat([]byte{0x42}, 32) }

func TestDialSubscribesAndCarriesSerialBytes(t *testing.T) {
	d := newFakeDevice(t, key(), "other", "Texecom panel")
	addr := d.listen()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, addr, key(), "Texecom panel")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Name != "texecom-bridge" || c.instance != 1 {
		t.Errorf("name %q instance %d", c.Name, c.instance)
	}
	if got := <-d.gotHello; got != clientInfo {
		t.Errorf("client info %q", got)
	}
	select {
	case <-d.pings:
	case <-time.After(2 * time.Second):
		t.Fatal("ping during setup not answered")
	}

	frame := []byte("tC\x06\x00\x01\x8f") // any bytes; a Connect frame's shape
	if _, err := c.Write(frame); err != nil {
		t.Fatal(err)
	}
	if got := <-d.written; !bytes.Equal(got, frame) {
		t.Errorf("device got % x", got)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	want := append([]byte(">"), frame...)
	got := make([]byte, 0, len(want))
	buf := make([]byte, 3) // smaller than a chunk: Read must hand out the rest later
	for len(got) < len(want) {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, buf[:n]...)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("read % x, want % x (the other instance's data must be dropped)", got, want)
	}
}

func TestLargeWriteIsChunked(t *testing.T) {
	d := newFakeDevice(t, key(), "a", "b")
	addr := d.listen()
	c, err := Dial(context.Background(), addr, key(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	big := bytes.Repeat([]byte{0x55}, maxChunk+10)
	if n, err := c.Write(big); err != nil || n != len(big) {
		t.Fatalf("wrote %d, %v", n, err)
	}
	if a, b := <-d.written, <-d.written; len(a) != maxChunk || len(b) != 10 {
		t.Errorf("chunks %d + %d", len(a), len(b))
	}
}

func TestWrongKeyIsAHandshakeError(t *testing.T) {
	d := newFakeDevice(t, key(), "p")
	addr := d.listen()
	_, err := Dial(context.Background(), addr, bytes.Repeat([]byte{1}, 32), "")
	if !errors.Is(err, ErrHandshake) {
		t.Fatalf("got %v", err)
	}
}

func TestPortInUse(t *testing.T) {
	d := newFakeDevice(t, key(), "p")
	d.inUse = true
	addr := d.listen()
	_, err := Dial(context.Background(), addr, key(), "")
	if !errors.Is(err, ErrPortInUse) {
		t.Fatalf("got %v", err)
	}
}

func TestNoSuchProxy(t *testing.T) {
	d := newFakeDevice(t, key()) // firmware without serial_proxy
	addr := d.listen()
	_, err := Dial(context.Background(), addr, key(), "Texecom panel")
	if !errors.Is(err, ErrNoSerialProxy) {
		t.Fatalf("got %v", err)
	}
}

func TestCloseEndsReadsWithEOF(t *testing.T) {
	d := newFakeDevice(t, key(), "p")
	addr := d.listen()
	c, err := Dial(context.Background(), addr, key(), "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 8))
		done <- err
	}()
	c.Close()
	select {
	case err := <-done:
		if err != io.EOF {
			t.Errorf("read after close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read didn't return after close")
	}
}
