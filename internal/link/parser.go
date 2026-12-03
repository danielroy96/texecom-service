// Package link owns the one TCP connection to the panel's serial bridge. Connect commands and
// UDL requests share it: one goroutine sends them one at a time, highest priority first, and
// a reader goroutine separates the panel's replies and messages.
package link

import (
	"bytes"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/udl"
)

const maxConnectFrame = 200

// Frame is a Connect frame: 'R' response, 'M' message, or 'C' command (the fake panel's view).
type Frame struct {
	Kind    byte
	Seq     byte
	Payload []byte
}

// Hangup is "+++": the panel ending the session (idle for 60 s, or a modem-style hang-up).
type Hangup struct{}

// UDLReply is a UDL frame's body, without its length byte and checksum.
type UDLReply struct{ Body []byte }

// Parser turns the byte stream into Frames, Hangups and UDLReplies, skipping noise and frames
// with bad checksums.
//
// UDL frames are only looked for while one is due (UDLPending). That's unambiguous: a UDL
// reply's second byte is never R, M or C, and never '+', so it can't pass for a Connect frame
// or a hang-up, even when its length byte is 't' (a 109-byte read) or '+'.
type Parser struct {
	buf        []byte
	Dropped    int // bytes skipped while resyncing, for logging
	UDLPending bool
}

func (p *Parser) Feed(data []byte) []any {
	p.buf = append(p.buf, data...)
	var out []any
	for len(p.buf) > 0 {
		head := p.buf[0]
		if head == 't' || head == '+' {
			if len(p.buf) < 3 {
				break
			}
			if bytes.HasPrefix(p.buf, []byte("+++")) {
				out = append(out, Hangup{})
				p.buf = p.buf[3:]
				continue
			}
			kind, n := p.buf[1], int(p.buf[2])
			if head == 't' && (kind == 'R' || kind == 'M' || kind == 'C') && n >= 5 && n <= maxConnectFrame {
				if len(p.buf) < n {
					break
				}
				if connect.CRC8(p.buf[:n-1]) == p.buf[n-1] {
					out = append(out, Frame{kind, p.buf[3], bytes.Clone(p.buf[4 : n-1])})
					p.buf = p.buf[n:]
					continue
				}
			}
		}
		if p.UDLPending {
			body, used, r := udl.TakeFrame(p.buf)
			if r == udl.NeedMore {
				break
			}
			if r == udl.Found {
				out = append(out, UDLReply{body})
				p.buf = p.buf[used:]
				continue
			}
			p.drop(1)
			continue
		}
		if head == 't' || head == '+' {
			p.drop(1)
			continue
		}
		// Skip to the next possible start: 't' (a frame) or '+' (maybe "+++").
		i := bytes.IndexAny(p.buf, "t+")
		if i < 0 {
			i = len(p.buf)
		}
		p.drop(i)
	}
	return out
}

func (p *Parser) drop(n int) {
	p.Dropped += n
	p.buf = p.buf[n:]
}
