package udl

import (
	"bytes"
	"testing"
)

// Captured frames are real panel traffic (Elite 64, 2026-12-03) or pialarm's Wintex traces.
func TestFramesMatchCaptured(t *testing.T) {
	for _, tc := range []struct{ body, want []byte }{
		{[]byte("Z"), []byte{0x03, 0x5a, 0xa2}}, // login step 1
		{[]byte("P"), []byte{0x03, 0x50, 0xac}}, // heartbeat
		{[]byte("H"), []byte{0x03, 0x48, 0xb4}}, // hang up
		{[]byte{ACK}, []byte{0x03, 0x06, 0xf6}}, // ACK
		{ReadRequest(Config, 0x5D04, 16), []byte{0x07, 0x4f, 0x00, 0x5d, 0x04, 0x10, 0x38}},
	} {
		if got := Frame(tc.body); !bytes.Equal(got, tc.want) {
			t.Errorf("Frame(% x) = % x, want % x", tc.body, got, tc.want)
		}
	}
}

func TestTakeFrame(t *testing.T) {
	hb := []byte{0x05, 0x50, 0xff, 0xff, 0xac} // captured heartbeat reply
	body, used, r := TakeFrame(append(hb, "rest"...))
	if r != Found || used != 5 || !bytes.Equal(body, HeartbeatReply) {
		t.Errorf("got % x %d %v", body, used, r)
	}
	if _, _, r := TakeFrame(hb[:3]); r != NeedMore {
		t.Error("partial frame")
	}
	if _, _, r := TakeFrame([]byte{0x05, 0x50, 0xff, 0xff, 0xad}); r != NoFrame {
		t.Error("bad checksum accepted")
	}
	if _, _, r := TakeFrame([]byte{0x01, 0x02}); r != NoFrame {
		t.Error("too short to be a frame")
	}
}

func TestReadRequestAndReply(t *testing.T) {
	req := ReadRequest(Config, 0x5D04, 4)
	if !bytes.Equal(req, []byte{'O', 0, 0x5d, 0x04, 4}) {
		t.Fatalf("got % x", req)
	}
	if data, err := ReadData(req, append([]byte{'I', 0, 0x5d, 0x04, 4}, "abcd"...)); err != nil || string(data) != "abcd" {
		t.Errorf("got %q %v", data, err)
	}
	if _, err := ReadData(req, []byte{0x15}); err == nil {
		t.Error("NAK accepted")
	}
	if _, err := ReadData(req, append([]byte{'I', 0, 0x5d, 0x05, 4}, "abcd"...)); err == nil {
		t.Error("another address accepted")
	}
	live := ReadRequest(Live, 0x1196, 34)
	if data, err := ReadData(live, append(append([]byte{'W'}, live[1:]...), make([]byte, 34)...)); live[0] != 'R' || err != nil || len(data) != 34 {
		t.Errorf("live read: % x %v", live, err)
	}
}

func TestWriteRequest(t *testing.T) {
	if got := WriteRequest(Config, 0x1800, []byte("Ev")); !bytes.Equal(got, []byte{'I', 0, 0x18, 0, 2, 'E', 'v'}) {
		t.Errorf("got % x", got)
	}
}

func TestChunks(t *testing.T) {
	got := Chunks(0, 500, MaxRead)
	if len(got) != 3 || got[2] != (Chunk{496, 4}) {
		t.Errorf("got %v", got)
	}
}

// The largest read fits a frame both ways: the request, and the reply that carries its bytes.
func TestLargestReadFitsAFrame(t *testing.T) {
	if f := Frame(ReadRequest(Config, 0x7F00, MaxRead)); len(f) != 7 {
		t.Errorf("request frame %d bytes", len(f))
	}
	body := append([]byte{'I', 0, 0x7F, 0, MaxRead}, make([]byte, MaxRead)...)
	f := Frame(body)
	if len(f) != 255 || int(f[0]) != 255 {
		t.Fatalf("reply frame %d bytes, length byte %d", len(f), f[0])
	}
	if got, n, res := TakeFrame(f); res != Found || n != 255 || !bytes.Equal(got, body) {
		t.Errorf("took %v, %d bytes, %d of body", res, n, len(got))
	}
	defer func() {
		if recover() == nil {
			t.Error("a read past MaxRead was built")
		}
	}()
	ReadRequest(Config, 0, MaxRead+1)
}

func TestLoginBanner(t *testing.T) {
	if LoginBanner([]byte("ZElite 64    V6.06.02")) != "Elite 64    V6.06.02" || LoginBanner([]byte{0x15}) != "" {
		t.Error("banner")
	}
}

// Only stop, bell, strobe and speaker go out; the factory tests (6, 7) and the rest never do.
func TestTestRequest(t *testing.T) {
	for _, ok := range [][2]byte{{0, 0}, {1, 0}, {1, 1}, {2, 0}, {2, 7}, {3, 1}, {3, 3}, {4, 0xFF}} {
		if req, err := TestRequest(ok[0], ok[1]); err != nil || !bytes.Equal(req, []byte{'T', ok[0], ok[1]}) {
			t.Errorf("%v: % x %v", ok, req, err)
		}
	}
	for _, bad := range [][2]byte{{0, 1}, {1, 2}, {2, 8}, {3, 4}, {3, 0x1F}, {5, 0}, {5, 1}, {6, 0}, {7, 0}, {8, 0}, {0x54, 0}} {
		if req, err := TestRequest(bad[0], bad[1]); err == nil {
			t.Errorf("%v sent: % x", bad, req)
		}
	}
}
