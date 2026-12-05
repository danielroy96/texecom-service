// Package fakepanel is a simulated Texecom Premier Elite 64 on a TCP port, speaking Connect and
// UDL on one connection the way the real panel does through the ESP32 bridge. The tests run the
// service against it, and cmd/fake-panel serves it for developing texecom-dashboard without
// touching the real alarm.
//
// Connect answers come from the simulated memory (zone types, names and areas; user names), so
// what Connect reports and what UDL reads always agree, as on the real panel.
package fakepanel

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/udl"
)

const (
	Ident  = "Elite 64     ENG->SW V6.06.02LS1"
	Banner = "Elite 64    V6.06.02"
	Zones  = 64
)

// Memory addresses the simulator uses (see memmap.Elite64).
const (
	zoneTypes   = 0x000
	zoneAreas   = 0x0A0
	zoneText    = 0x6090
	userNames   = 0x4000
	userCodes   = 0x4190
	udlPassword = 0x1668

	systemLog        = 0x2000
	systemLogPointer = 0x1FFE
	systemLogEntries = 500
	alarmLog         = 0x3F40
)

type Write struct {
	Addr int
	Data []byte
}

type Panel struct {
	mu         sync.Mutex
	password   []byte
	Mem        []byte // config memory (udl.ConfigSize)
	Live       []byte // live state (udl.LiveSize)
	Armed      bool
	Part       bool // armed with a part arm (with Armed)
	Exiting    bool // in the exit delay
	Alarm      bool
	Open       map[int]bool // zones reported active by GET_ZONE_STATE; also "not ready"
	Power      []byte
	Interleave bool // push a Connect zone event before every UDL read reply, like the real panel can
	NoLCD      bool // don't answer Connect's Get LCD Display, so the screen comes from live memory
	// WiredScreen is what the wired keypad shows (at WiredScreenAddr in live memory); nil
	// shows the same as the virtual keypad.
	WiredScreen []byte
	// IgnoreLogins is how many UDL login challenges to leave unanswered, as the real panel did
	// just after the service reconnected.
	IgnoreLogins int
	// KeyLockout is how long after a keypress the panel ignores new UDL logins (about a minute on
	// the real one, while a code might be part-typed). A login that's already up isn't affected.
	KeyLockout time.Duration
	Now        func() time.Time
	// ResetRequired keeps "reset required" set after an alarm (Alarm sets it too) until a reset.
	ResetRequired bool
	// EngineerReset makes Connect resets fail, as when an area needs an engineer or anti-code reset.
	EngineerReset bool
	// Zone is the time zone the panel's clock runs in; ClockOffset is how far it's drifted.
	Zone        *time.Location
	ClockOffset time.Duration
	// RefuseClock NAKs Set Date/Time.
	RefuseClock bool
	// ExitDelay is how long arming takes; 0 arms at once.
	ExitDelay time.Duration
	// ArmTypes are the arm types (Connect ARM_AREAS' first byte) received, in order.
	ArmTypes []byte

	Received    []int // Connect commands, in order
	UDLLogins   int
	Keys        []byte // UDL keypresses, in order
	KeyPads     []byte // the keypad number sent with each
	ConnectKeys []byte // Connect keypresses, in order
	UDLWrites   []Write
	udlIn       bool
	keyAt       time.Time
	conn        net.Conn
	msgSeq      byte
	log         *slog.Logger
}

// New makes a panel with the given UDL password and the standard fixture memory.
func New(password string) *Panel {
	p := &Panel{password: []byte(password), Mem: Fixture(password), Live: make([]byte, udl.LiveSize),
		Open: map[int]bool{}, Power: []byte{0xb0, 0xae, 0xad, 0x1c, 0x01}, // 13.56 V, 252 mA: mains on
		Now: time.Now, Zone: time.UTC, log: slog.With("component", "fake-panel")}
	return p
}

// SetPassword changes the UDL password (the tests use it to simulate a mismatch).
func (p *Panel) SetPassword(pw string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.password = []byte(pw)
}

// Lock runs f with the panel's state locked, for tests that change it.
func (p *Panel) Lock(f func(p *Panel)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

func (p *Panel) Count(cmd int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.Received {
		if c == cmd {
			n++
		}
	}
	return n
}

// Serve accepts connections until the listener closes. Like the bridge, only the newest client
// gets pushed messages.
func (p *Panel) Serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handle(conn)
	}
}

// Push sends an unsolicited Connect message.
func (p *Panel) Push(payload []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.push(payload)
}

func (p *Panel) push(payload []byte) {
	if p.conn == nil {
		return
	}
	p.conn.Write(connect.MessageFrame(p.msgSeq, payload))
	p.msgSeq++
}

func (p *Panel) handle(conn net.Conn) {
	defer conn.Close()
	p.mu.Lock()
	p.conn = conn
	p.mu.Unlock()
	parser := link.Parser{UDLPending: true} // the panel takes UDL frames at any time
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		for _, item := range parser.Feed(buf[:n]) {
			p.mu.Lock()
			switch it := item.(type) {
			case link.UDLReply:
				p.onUDL(conn, it.Body)
			case link.Frame:
				if it.Kind == 'C' && len(it.Payload) > 0 {
					p.onConnect(conn, it.Seq, it.Payload[0], it.Payload[1:])
				}
			}
			p.mu.Unlock()
		}
	}
}

// ------------------------------------------------------------------------------- Connect

func (p *Panel) onConnect(conn net.Conn, seq byte, cmd byte, body []byte) {
	p.Received = append(p.Received, int(cmd))
	reply := func(data ...byte) { conn.Write(connect.ResponseFrame(seq, append([]byte{cmd}, data...))) }
	ack := func(ok bool) {
		if ok {
			reply(connect.ACK)
		} else {
			reply(connect.NAK)
		}
	}
	switch cmd {
	case connect.CmdLogin:
		ack(bytes.Equal(body, p.password))
	case connect.CmdGetPanelIdentification:
		reply([]byte(Ident)...)
	case connect.CmdSetEventMessages:
		ack(true)
	case connect.CmdResetAreas:
		if p.EngineerReset {
			ack(false)
			return
		}
		if !p.Armed && (p.ResetRequired || p.Alarm) {
			p.ResetRequired, p.Alarm = false, false
			p.addLog(45, 5, 0, 1) // Reset After Alarm
		}
		ack(true)
	case connect.CmdGetSystemFlags:
		reply(make([]byte, 8)...)
	case connect.CmdGetDateTime:
		reply(connect.DateTimeBody(p.Clock())...)
	case connect.CmdSetDateTime:
		t, err := connect.ParseDateTime(body, p.Zone)
		if p.RefuseClock || err != nil || len(body) != 6 {
			ack(false)
			return
		}
		old := p.Clock()
		p.ClockOffset = t.Sub(p.Now())
		if old.YearDay() != t.YearDay() || old.Year() != t.Year() {
			p.addLog(56, 0, 0, 0) // Date Changed
		}
		p.addLog(57, 0, 0, 0) // Time Changed
		ack(true)
	case connect.CmdGetZoneDetails:
		z := int(body[0]) - 1
		if z < 0 || z >= Zones {
			ack(false)
			return
		}
		name := p.Mem[zoneText+32*z : zoneText+32*z+32]
		reply(append([]byte{p.Mem[zoneTypes+z], p.Mem[zoneAreas+z]}, name...)...)
	case connect.CmdGetZoneState:
		states := make([]byte, body[1])
		for i := range states {
			if p.Open[int(body[0])+i] {
				states[i] = 0x01
			}
		}
		reply(states...)
	case connect.CmdGetAreaFlags:
		flags := make([]byte, connect.AreaFlagCount)
		switch {
		case p.Exiting && p.Part:
			flags[connect.FlagPartArming] = 1
		case p.Exiting:
			flags[connect.FlagExit] = 1
		case p.Armed && p.Part:
			flags[connect.FlagArmed], flags[connect.FlagPartArmed] = 1, 1
		case p.Armed:
			flags[connect.FlagArmed], flags[connect.FlagFullArmed] = 1, 1
		}
		if !p.Armed && !p.Exiting && len(p.Open) == 0 {
			flags[connect.FlagReady] = 1
		}
		if p.Alarm {
			flags[connect.FlagAlarm] = 1
		}
		if p.Alarm || p.ResetRequired {
			flags[connect.FlagResetRequired] = 1
		}
		reply(flags[body[0]:min(int(body[0])+int(body[1]), len(flags))]...)
	case connect.CmdGetSystemPower:
		reply(p.Power...)
	case connect.CmdKeyPress:
		if len(body) != 1 { // the Elite 64 NAKs anything else
			ack(false)
			return
		}
		p.ConnectKeys = append(p.ConnectKeys, body[0])
		p.keyAt = time.Now()
		ack(true)
	case connect.CmdGetLCDDisplay:
		if p.NoLCD {
			ack(false)
			return
		}
		reply(p.Screen()...)
	case connect.CmdGetUser:
		u := int(body[0])
		if u >= 50 {
			ack(false)
			return
		}
		data := append(slices.Clone(p.Mem[userNames+8*u:userNames+8*u+8]), p.Mem[userCodes+3*u:userCodes+3*u+3]...)
		reply(append(data, make([]byte, 12)...)...) // the name, then the code, as on the real panel
	case connect.CmdArmAreas:
		if len(body) < 2 || body[0] > 3 || p.Armed || p.Exiting {
			ack(false)
			return
		}
		p.ArmTypes = append(p.ArmTypes, body[0])
		reply(connect.ACK)
		p.Part = body[0] != connect.ArmFull
		p.Exiting = true
		p.push([]byte{connect.MsgArea, 1, 1}) // exit delay...
		p.addLog(32, 16, 0, 1)                // Exit Started
		if p.ExitDelay == 0 {
			p.armed()
		} else {
			time.AfterFunc(p.ExitDelay, func() {
				p.mu.Lock()
				defer p.mu.Unlock()
				if p.Exiting {
					p.armed()
				}
			})
		}
	case connect.CmdDisarmAreas:
		if p.Alarm && !slices.Contains(p.Received, connect.CmdResetAreas) {
			ack(false) // wants a reset first
			return
		}
		reply(connect.ACK)
		p.Armed, p.Alarm, p.Exiting, p.Part = false, false, false, false
		p.push([]byte{connect.MsgArea, 1, 0})
	default:
		ack(false)
	}
}

// armed ends the exit delay: armed, or part armed.
func (p *Panel) armed() {
	p.Exiting, p.Armed = false, true
	if p.Part {
		p.push([]byte{connect.MsgArea, 1, 4})
		p.addLog(38, 6, 0, 1) // Part Armed
	} else {
		p.push([]byte{connect.MsgArea, 1, 3})
		p.addLog(37, 6, 0, 1) // Open/Close (Away Armed)
	}
}

// Clock is the panel's own time.
func (p *Panel) Clock() time.Time { return p.Now().Add(p.ClockOffset).In(p.Zone) }

// Stamp packs a time the way the panel's log does.
func Stamp(t time.Time) []byte {
	v := uint32(t.Year()-2000)<<26 | uint32(t.Day())<<21 | uint32(t.Hour())<<16 | uint32(t.Month())<<12 |
		uint32(t.Minute())<<6 | uint32(t.Second())
	return binary.LittleEndian.AppendUint32(nil, v)
}

// Log adds an entry to the system log, at the panel's clock, and pushes it over Connect as the
// real panel does.
func (p *Panel) Log(code, group, parameter, areas byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addLog(code, group, parameter, areas)
}

func (p *Panel) addLog(code, group, parameter, areas byte) {
	rec := append([]byte{code, group, parameter, areas}, Stamp(p.Clock())...)
	ptr := int(binary.LittleEndian.Uint16(p.Mem[systemLogPointer:]))
	copy(p.Mem[systemLog+8*ptr:], rec)
	binary.LittleEndian.PutUint16(p.Mem[systemLogPointer:], uint16((ptr+1)%systemLogEntries))
	p.push(append([]byte{connect.MsgLog}, rec...))
}

// AlarmLog writes an entry into the alarm log's slot (it has no pointer).
func (p *Panel) AlarmLog(slot int, code, group, parameter, areas byte, t time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	copy(p.Mem[alarmLog+8*slot:], append([]byte{code, group, parameter, areas}, Stamp(t)...))
}

// ScreenAddr is where live memory holds the virtual keypad's screen, and WiredScreenAddr the
// wired keypad's, as on the Elite 64.
const (
	ScreenAddr      = 0x0C0A
	WiredScreenAddr = 0x0EAF
)

// Screen is what the keypad shows when idle: the banner, then the time and date as the real
// panel writes them ("19:58.06 Thu 03 ").
func (p *Panel) Screen() []byte {
	banner := string(bytes.TrimRight(p.Mem[0x1180:0x1190], " "))
	t := p.Clock()
	line2 := fmt.Sprintf("%02d:%02d.%02d %s %02d ", t.Hour(), t.Minute(), t.Second(), t.Format("Mon"), t.Day())
	return []byte(fmt.Sprintf("%-16s%-16s", banner, line2))[:32]
}

// ----------------------------------------------------------------------------------- UDL

func (p *Panel) onUDL(conn net.Conn, body []byte) {
	reply := func(b ...byte) { conn.Write(udl.Frame(b)) }
	cmd, rest := body[0], body[1:]
	switch {
	case cmd == 'Z' && len(rest) == 0:
		if p.IgnoreLogins > 0 {
			p.IgnoreLogins--
			return
		}
		if time.Since(p.keyAt) < p.KeyLockout {
			return
		}
		reply('Z', 0x05, 1, 0, 7, 9, 4, 7, 1)
	case cmd == 'Z':
		p.udlIn = bytes.Equal(rest, p.password)
		p.UDLLogins++
		if p.udlIn {
			reply(append([]byte{'Z'}, Banner...)...)
		} else {
			reply(connect.NAK)
		}
	case !p.udlIn:
		reply(connect.NAK)
	case cmd == 'P':
		reply(udl.HeartbeatReply...)
	case cmd == udl.Key && len(rest) == 2:
		p.Keys = append(p.Keys, rest[1])
		p.KeyPads = append(p.KeyPads, rest[0])
		p.keyAt = time.Now()
		reply(connect.ACK)
	case (cmd == 'O' || cmd == 'R') && len(rest) == 4:
		addr, n := int(rest[0])<<16|int(rest[1])<<8|int(rest[2]), int(rest[3])
		mem, letter := p.Mem, byte('I')
		if cmd == 'R' {
			mem, letter = p.Live, 'W'
			copy(p.Live[ScreenAddr:], p.Screen())
			wired := p.WiredScreen
			if wired == nil {
				wired = p.Screen()
			}
			copy(p.Live[WiredScreenAddr:WiredScreenAddr+32], wired)
		}
		addr %= len(mem) // the real panel's memory repeats
		if p.Interleave {
			p.push([]byte{connect.MsgZone, 10, 0x01})
		}
		data := make([]byte, n)
		for i := range data {
			data[i] = mem[(addr+i)%len(mem)]
		}
		reply(append(append([]byte{letter}, rest...), data...)...)
	case cmd == 'I' && len(rest) >= 4:
		addr, n := int(rest[0])<<16|int(rest[1])<<8|int(rest[2]), int(rest[3])
		data := rest[4:]
		if len(data) != n || addr+n > len(p.Mem) {
			reply(connect.NAK)
			return
		}
		copy(p.Mem[addr:], data)
		p.UDLWrites = append(p.UDLWrites, Write{addr, slices.Clone(data)})
		reply(udl.ACK)
	default:
		reply(connect.NAK)
	}
}

// ------------------------------------------------------------------------------- fixture

func put(mem []byte, addr int, s string, size int) {
	copy(mem[addr:addr+size], append([]byte(s), bytes.Repeat([]byte{' '}, size)...))
}

// Fixture is config memory shaped like the lab panel's (Elite 64, V6.06.02), with made-up
// codes and the given UDL password in its real place.
func Fixture(password string) []byte {
	m := make([]byte, udl.ConfigSize)
	for _, r := range realRegions {
		b, err := hex.DecodeString(r.hex)
		if err != nil {
			panic(err)
		}
		copy(m[r.addr:], b)
	}
	// Text that's blank on the real panel: spaces, not zeros.
	for _, t := range [][2]int{{0x05E8, 64}, {0x0D58, 30}, {0x0E50, 256}, {0x11A0, 16}, {0x1A30, 32}, {0x1F80, 64}} {
		put(m, t[0], "", t[1])
	}
	put(m, 0x1A30, "07700900123", 16) // an SMS number (Ofcom's drama range)
	// Keyfobs for users 2-4, none for the rest; four learned Ricochet devices.
	for u := range 50 {
		copy(m[0x4226+4*u:], []byte{0xFF, 0xFF, 0xFF, 0xFF})
	}
	for u, id := range map[int][]byte{2: {0xA1, 0xB2, 0xC3, 0xD4}, 3: {0xA1, 0xB2, 0xC3, 0xD5}, 4: {0xA1, 0xB2, 0xC3, 0xD6}} {
		copy(m[0x4226+4*u:], id)
	}
	for i := range 32 {
		copy(m[0x51EA+3*i:], []byte{0xFF, 0xFF, 0xFF})
	}
	copy(m[0x51EA:], []byte{0x20, 0x00, 0x01, 0x02, 0x3C, 0x01, 0x02, 0x3C, 0x02, 0x02, 0x3C, 0x03})
	// Secrets outside any resource: the Unique ID, the second code table and module PINs.
	copy(m[0x5CF4:], []byte("UNIQUE-ID-AND-RADIO-KEY-32-BYTES"))
	for i := range 8 {
		copy(m[0x5E4A+3*i:], []byte{0x12, 0x34, 0xDD})
	}
	copy(m[0x72C4:], []byte("999999\x00\x004321"))
	for z := range 80 {
		m[zoneAreas+z] = 0x01 // area A
		m[0xF0+z] = 0x02      // double pole / EOL
	}
	for z, t := range map[int]byte{9: 1, 10: 3, 11: 3, 12: 3} {
		m[zoneTypes+z-1] = t
		m[0xF0+z-1] = 0x80 | map[bool]byte{true: 0, false: 2}[t == 1] // wireless
		m[0x140+2*(z-1)] = map[bool]byte{true: 0, false: 1}[t == 1]   // PIRs omittable
		m[0x141+2*(z-1)] = 0x20
	}
	for z := range Zones {
		put(m, zoneText+32*z, "", 32)
	}
	for z, name := range map[int]string{9: "Front Door", 10: "Living Room", 11: "Bedroom", 12: "Bathroom"} {
		put(m, zoneText+32*(z-1), name, 16)
	}
	for u := range 50 {
		put(m, userNames+8*u, "", 8)
		copy(m[userCodes+3*u:], []byte{0xFF, 0xEE, 0xDD})
	}
	for u, name := range []string{"Engineer", "Master", "Dan", "James", "Spare"} {
		put(m, userNames+8*u, name, 8)
	}
	copy(m[userCodes:], []byte{0x12, 0x34, 0xDD, 0x56, 0x78, 0xDD, 0x24, 0x68, 0xDD}) // users 0-2
	for a := range 16 {
		binary.LittleEndian.PutUint16(m[0x0C48+2*a:], 30)
		binary.LittleEndian.PutUint16(m[0x0C68+2*a:], 45)
		put(m, 0x16A0+16*a, "", 16)
		m[0x0FA0+2*a] = 0x01
		m[0x1000+a] = 3
	}
	put(m, 0x1100, "Call Engineer to  Reset System", 32)
	put(m, 0x1120, "Call ARC Centre  to Reset System", 32)
	put(m, 0x1140, "Call Dan to fix", 32)
	put(m, 0x1160, "No Location Text Has Been Setup", 32)
	put(m, 0x1180, "Fake Panel", 16)
	put(m, 0x1190, " * PART ARMED * ", 16)
	put(m, 0x1800, "Evening Arm", 16)
	put(m, 0x1810, "Bedtime Arm 1", 16)
	put(m, 0x1820, "Bedtime Arm 2", 16)
	put(m, udlPassword, password, 10)
	// The event log: three entries, pointer after them.
	stamp := func(y, mo, d, h, mi, s uint32) []byte {
		t := y<<26 | d<<21 | h<<16 | mo<<12 | mi<<6 | s
		return binary.LittleEndian.AppendUint32(nil, t)
	}
	for i, rec := range [][]byte{
		append([]byte{83, 0, 2, 1}, stamp(26, 12, 3, 19, 35, 42)...),   // prox tag, user 2
		append([]byte{32, 16, 11, 1}, stamp(26, 12, 3, 19, 35, 43)...), // exit started
		append([]byte{37, 6, 2, 1}, stamp(26, 12, 3, 19, 35, 54)...),   // armed
	} {
		copy(m[0x2000+8*i:], rec)
	}
	for i := 3; i < 500; i++ {
		copy(m[0x2000+8*i:], bytes.Repeat([]byte{0xFF}, 8))
	}
	binary.LittleEndian.PutUint16(m[0x1FFE:], 3)
	// The mandatory log (arming and disarming, pointer after two) and the alarm log (one tamper).
	for i := range 520 {
		copy(m[0x2FA0+8*i:], bytes.Repeat([]byte{0xFF}, 8))
	}
	copy(m[0x2FA0:], append([]byte{37, 6, 2, 1}, stamp(26, 12, 2, 8, 24, 15)...))
	copy(m[0x2FA8:], append([]byte{37, 5, 2, 1}, stamp(26, 12, 2, 17, 2, 9)...))
	binary.LittleEndian.PutUint16(m[0x1FC8:], 2)
	copy(m[0x3F40:], append([]byte{68, 11, 10, 0}, stamp(26, 2, 2, 17, 58, 26)...))
	return m
}
