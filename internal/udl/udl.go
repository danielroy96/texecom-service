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
//	O addr(3) n        read n config bytes: reply 'I' addr(3) n + data. n up to 248 works
//	I addr(3) n data   write config bytes: reply ACK 06
//	R addr(3) n        read live state: reply 'W' addr(3) n + data
//	W addr(3) n data   write live state: reply ACK 06
//	K keypad key       press a key on a virtual keypad (not used yet)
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

	MaxChunk      = 240     // bytes per read or write. The panel took 248; Wintex uses 64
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
	if !ok || n < 1 || n > MaxChunk {
		panic(fmt.Sprintf("udl: bad read %s %d", r, n))
	}
	return append(append([]byte{read}, address(addr)...), byte(n))
}

func WriteRequest(r Region, addr int, data []byte) []byte {
	_, write, ok := r.commands()
	if !ok || len(data) < 1 || len(data) > MaxChunk {
		panic(fmt.Sprintf("udl: bad write %s %d", r, len(data)))
	}
	return append(append(append([]byte{write}, address(addr)...), byte(len(data))), data...)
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
