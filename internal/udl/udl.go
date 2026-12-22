// Package udl implements Texecom's UDL protocol (the one Wintex speaks), as answered by a COM
// port set to "No Module Fitted". Tested on a Premier Elite 64, V6.06.02, through the ESP32
// bridge at 19200 8N2 (2026-12-03).
//
// Frames, both ways:  length body... checksum
//
//	length    the whole frame, itself and the checksum included
//	checksum  0xFF minus the sum of every byte before it (mod 256): a frame sums to 0xFF
//
//	Z                  login, step 1: reply 'Z' 05 + the panel serial, one BCD digit per byte
//	Z + UDL password   login, step 2: reply 'Z' + banner, e.g. "Elite 64    V6.06.02"
//	P                  heartbeat: reply 'P' FF FF. Wintex sends one every 10 s
//	O addr(3) n        read n config bytes: reply 'I' addr(3) n + data. n up to 248 (MaxRead)
//	I addr(3) n data   write config bytes: reply ACK 06
//	R addr(3) n        read live state: reply 'W' addr(3) n + data
//	W addr(3) n data   write live state: reply ACK 06
//	K keypad key       press a key on a virtual keypad
//	T sub arg          the panel's own tests (bell, strobe, speaker, outputs): reply ACK 06. See TestRequest
//	H                  hang up: reply ACK 06
//
// Addresses are big-endian, three bytes. Config memory is 32 KB on the Elite 64 (repeating above
// 0x8000) and up to 256 KB on the Elite 640: memmap.Map.ConfigBytes gives a model's.
// UDL and Connect share the line: see package link.
//
// The frame format and command letters follow pialarm (github.com/RoganDawes/pialarm) and
// pytexalarm (github.com/shuckc/pytexalarm). The code here is our own.
package udl

import (
	"bytes"
	"fmt"
	"strings"
)

const (
	ACK       = 0x06
	Login     = 'Z'
	Key       = 'K' // a keypress on Wintex's virtual keypad: K 01 <key>, answered with an ACK
	Heartbeat = 'P'
	Hangup    = 'H'
	Test      = 'T' // the panel's test command: see TestRequest

	// MaxRead is the most a read asks for: the reply frame is 7 bytes and the data, and its length
	// byte stops at 255. The panel answers it through the bridge (2026-12-03, 2026-12-20). Wintex
	// asks for 64.
	MaxRead = 248
	// MaxWrite is the most a write sends. Writes are a few bytes each, so the frame's last bytes
	// would gain nothing: they keep a margin.
	MaxWrite      = 240
	ConfigSize    = 0x8000  // the Elite 64's config memory, when the model isn't known
	MaxConfigSize = 0x40000 // the largest model's (Elite 640): the most any read may cover
	LiveSize      = 0x10000
)

var HeartbeatReply = []byte{'P', 0xFF, 0xFF}

// Region is a memory region: config (O/I) or live state (R/W).
type Region string

const (
	Config Region = "config"
	Live   Region = "live"
)

// Commands: read, and the reply letter, which is also the write command.
func (r Region) commands() (read, data byte, ok bool) {
	switch r {
	case Config:
		return 'O', 'I', true
	case Live:
		return 'R', 'W', true
	}
	return 0, 0, false
}

func (r Region) Size() int {
	if r == Live {
		return LiveSize
	}
	return ConfigSize
}

func (r Region) Valid() bool { _, _, ok := r.commands(); return ok }

func Checksum(data []byte) byte {
	var s byte
	for _, b := range data {
		s += b
	}
	return 0xFF - s
}

// Frame wraps a body (1-253 bytes) in a UDL frame.
func Frame(body []byte) []byte {
	if len(body) < 1 || len(body) > 253 {
		panic("udl: frame body must be 1-253 bytes")
	}
	f := append([]byte{byte(len(body) + 2)}, body...)
	return append(f, Checksum(f))
}

// TakeResult is what TakeFrame found at the start of a buffer.
type TakeResult int

const (
	NoFrame TakeResult = iota
	NeedMore
	Found
)

// TakeFrame looks for a UDL frame at the start of buf: its body and length when Found.
func TakeFrame(buf []byte) (body []byte, used int, r TakeResult) {
	n := int(buf[0])
	if n < 3 {
		return nil, 0, NoFrame
	}
	if len(buf) < n {
		return nil, 0, NeedMore
	}
	var s byte
	for _, b := range buf[:n] {
		s += b
	}
	if s != 0xFF {
		return nil, 0, NoFrame
	}
	return bytes.Clone(buf[1 : n-1]), n, Found
}

func address(addr int) []byte { return []byte{byte(addr >> 16), byte(addr >> 8), byte(addr)} }

func ReadRequest(r Region, addr, n int) []byte {
	read, _, ok := r.commands()
	if !ok || n < 1 || n > MaxRead {
		panic(fmt.Sprintf("udl: bad read %s %d", r, n))
	}
	return append(append([]byte{read}, address(addr)...), byte(n))
}

func WriteRequest(r Region, addr int, data []byte) []byte {
	_, write, ok := r.commands()
	if !ok || len(data) < 1 || len(data) > MaxWrite {
		panic(fmt.Sprintf("udl: bad write %s %d", r, len(data)))
	}
	return append(append(append([]byte{write}, address(addr)...), byte(len(data))), data...)
}

// The panel's test command, T <sub> <arg>, read from the firmware (V6.06.03, handler 0xEBE28 in
// the UDL dispatcher 0xEB4F6; 2026-12-15). Wintex doesn't send it. It works only once logged in,
// and checks nothing else: not whether an area is set, nor engineer mode. It sets the same area
// flags as System Tests in the keypad's user menu (0xD2120), but always area 1's bit, and nothing
// stops a test it starts but another T with sub 0. Nothing is logged.
//
//	sub 0          stop: clears Bell SAB (area flag 28), Strobe (30) and Internal Alarm (44)
//	               in every area (as leaving the menu does for its areas), and the output tests
//	sub 1, arg 1   strobe: Strobe for area 1 (RAM 0x15AC)
//	sub 1, arg 0   bell: Bell SAB for area 1 (RAM 0x15A8); any arg but 1 is the bell
//	sub 2, arg n   speaker: Internal Alarm for area 1 (RAM 0x15C8), at volume n (0-7: 1 to 8),
//	               written to RAM 0x3907, the advisory volume's live copy (config 0x1078), which
//	               indexes the speaker's volume table (0xA0250). Stopping doesn't put it back
//	sub 3, arg m   panel outputs test: the outputs in mask m (bit 0 output 1, the bell; bit 1
//	               output 2) are switched on directly (RAM 0x394F, 0x38F7 bit 1), whatever drives them
//	sub 4, arg m   digi outputs test: digi outputs 1-8 (mask, RAM 0x3950, 0x38F7 bit 0)
//	sub 5, arg m   Redcare outputs test (RAM 0x3951, 0x38F7 bit 3): signals the alarm receiving
//	               centre's line: never sent
//	sub 6, 7       factory tests that drive the processor's ports and reset panel state: never sent
//	sub 8          not understood: never sent
//
// The panel's output refresh (0xBD93D on) copies a test's pattern to the outputs in place of
// what their programming says while its 0x38F7 bit is set. The keypad's System Tests also tests
// digi channels 1-16 (RAM 0x168C-D, 0x38F7 bit 4), which report to the alarm receiving centre
// through a digi; T has no sub-code for them.
//
// These RAM addresses are V6.06.03's: V6.06.02 has those from 0x38F7 on 2 bytes higher
// (memmap.LiveControlFor).
const (
	TestStop         = 0
	TestBell         = 1 // arg 0 the bell, arg 1 the strobe
	TestSpeaker      = 2 // arg the volume, 0-7
	TestPanelOutputs = 3 // arg a mask of panel outputs 1-2
	TestDigiOutputs  = 4 // arg a mask of digi outputs 1-8
)

// TestRequest is a T request for the tests the service runs: stop, bell, strobe, speaker, panel
// outputs or digi outputs. It refuses anything else (nothing is sent).
func TestRequest(sub, arg byte) ([]byte, error) {
	ok := false
	switch sub {
	case TestStop:
		ok = arg == 0
	case TestBell:
		ok = arg <= 1
	case TestSpeaker:
		ok = arg <= 7
	case TestPanelOutputs:
		ok = arg <= 3
	case TestDigiOutputs:
		ok = true
	}
	if !ok {
		return nil, fmt.Errorf("udl: test %d %d is never sent", sub, arg)
	}
	return []byte{Test, sub, arg}, nil
}

// ReadData checks a read reply against its request and returns the data.
func ReadData(request, reply []byte) ([]byte, error) {
	letter := map[byte]byte{'O': 'I', 'R': 'W'}[request[0]]
	n := int(request[4])
	if len(reply) != 5+n || reply[0] != letter || !bytes.Equal(reply[1:5], request[1:5]) {
		addr := int(request[1])<<16 | int(request[2])<<8 | int(request[3])
		return nil, fmt.Errorf("unexpected reply to a read at %#06x: % x (%d bytes)", addr, reply[:min(8, len(reply))], len(reply))
	}
	return reply[5:], nil
}

// Chunk is one request's worth of a range.
type Chunk struct{ Addr, Len int }

func Chunks(addr, length, size int) []Chunk {
	var out []Chunk
	for a := addr; a < addr+length; a += size {
		out = append(out, Chunk{a, min(size, addr+length-a)})
	}
	return out
}

// LoginBanner returns the banner from the second login reply, or "" if the login was refused.
func LoginBanner(reply []byte) string {
	if len(reply) < 2 || reply[0] != Login {
		return ""
	}
	return strings.TrimSpace(string(reply[1:]))
}
