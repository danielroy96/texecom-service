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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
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
	alarmLogPointer  = 0x1FDC
)

type Write struct {
	Addr int
	Data []byte
}

type Panel struct {
	mu       sync.Mutex
	password []byte
	Mem      []byte // config memory: udl.ConfigSize for the Elite 64; a test may give a bigger model's
	Live     []byte // live state (udl.LiveSize)
	// Identity is what Connect's panel identification answers; empty: Ident (the Elite 64).
	Identity   string
	Armed      bool
	Part       bool // armed with a part arm (with Armed)
	Exiting    bool // in the exit delay
	Entry      int  // 1 in the entry delay, 2 in the second entry delay, 0 in neither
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
	// ResetRequired is area 1's Reset Required (area flag 36): an engineer or anti-code reset is
	// due, as the engineer reset area options set after an alarm. Connect's reset clears it, as on
	// the real panel, which doesn't check it.
	ResetRequired bool
	// Chime is chime on or off, a bit per area: Connect area flag 39 (Chime Enabled), as on the
	// real panel. The virtual keypad's Chime key toggles area 1's.
	Chime byte
	// SystemFlags are system flags set on top of System Open or Fully Arm, which follow Armed
	// (connect.SystemFlags: 1 Mains Power Off, 8 Service Required...).
	SystemFlags []int
	// Zone is the time zone the panel's clock runs in; ClockOffset is how far it's drifted.
	Zone        *time.Location
	ClockOffset time.Duration
	// RefuseClock NAKs Set Date/Time.
	RefuseClock bool
	// ExitDelay is how long arming takes; 0 arms at once.
	ExitDelay time.Duration
	// ArmTypes are the arm types (Connect ARM_AREAS' first byte) received, in order.
	ArmTypes []byte
	// PanelTests are the area-1 flags the UDL test command (udl.TestRequest) has set: area flag
	// number to on. Tests are the T requests received, in order. The output tests and the
	// speaker's volume are in Live, where the panel's firmware keeps them (RAM).
	PanelTests map[int]bool
	Tests      [][]byte
	// Omitted are zones omitted at the (virtual) keypad: their state has the omit bit (0x20).
	Omitted map[int]bool
	// Outputs are the output locations' states (Connect OUTPUT messages), by location.
	Outputs map[int]byte
	// PCOutputs are the PC control outputs (firmware RAM 0x394E), bit n-1 for PC output n: Connect's
	// commands 18 and 19.
	PCOutputs byte
	// Message is the panel message Set LCD Display wrote (RAM 0x101A, 32 bytes). As on the real
	// panel, the idle screen shows it in place of the banner and time while its first byte isn't
	// zero, and a code entered at the keypad clears it; it has no timeout.
	Message []byte
	// RefuseMessage NAKs Set LCD Display.
	RefuseMessage bool
	// NoOmitMenu makes the Omit key do nothing, as if the panel's omit sequence were different.
	NoOmitMenu bool
	// RefuseWrites NAKs UDL writes to config memory.
	RefuseWrites bool
	// RefuseWritesAfter lets a test stop a multi-field change partway through.
	// Zero accepts any number of writes.
	RefuseWritesAfter int
	// LiveWrites are the UDL live writes received, as address and data.
	LiveWrites []LiveWrite
	// LoseReplies is how many replies to lose on the way back, by Connect command or UDL request
	// letter (they don't overlap): the panel acts on the request but the reply never arrives, as
	// when an event collides with it on the line.
	LoseReplies map[byte]int
	// IgnoreBypass ACKs Bypass Zone and Unbypass Zone without doing anything, as the real panel
	// does when it won't (the firmware ACKs either way).
	IgnoreBypass bool

	// NoUserMenu makes Menu after a code offer only the arming menu, as if the panel's user menu
	// were reached another way.
	NoUserMenu bool
	// Testing is the system test the virtual keypad has running ("bell", "strobe", "speaker",
	// "walk"), or "".
	Testing string
	// TestsRun are the tests started at the virtual keypad, in order.
	TestsRun []string

	// The virtual keypad's menu: what's been typed, which menu it's in, and the item chosen.
	typed []byte
	menu  string
	item  int

	Received    []int // Connect commands, in order
	UDLLogins   int
	ConfigReads int // UDL config reads (O) answered
	LiveReads   int // UDL live reads (R) answered
	// SlowUDL answers UDL as slowly as the live panel: about 27 ms, then each byte at 19200 baud 8N2
	// (measured 2026-12-22: 1 byte 27 ms, 248 bytes 173 ms).
	SlowUDL bool
	// SlowConnect answers Connect commands as slowly as the live panel: it runs one only once its
	// receive timer has run out, 200-300 ms after the last byte (firmware 0xFA6E6).
	SlowConnect bool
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
		Open: map[int]bool{}, Omitted: map[int]bool{}, Outputs: map[int]byte{}, Power: []byte{0xb0, 0xae, 0xad, 0x1c, 0x01}, // 13.56 V, 252 mA: mains on
		Now: time.Now, Zone: time.UTC, log: slog.With("component", "fake-panel")}
	p.ricochetLive()
	p.networkLive()
	p.startUp()
	return p
}

// Identify makes it another panel: what Connect's panel identification answers, and where that
// firmware keeps its variables. Call it before the service connects.
func (p *Panel) Identify(id string) {
	p.Identity = id
	clear(p.Live[TimersRAM-0x80 : TimersRAM+0x20])
	p.startUp()
}

// Variables that moved between firmware versions, at their V6.06.03 addresses (as Ghidra shows
// them). RAM gives where this panel keeps each.
const (
	OutputTestsRAM  = 0x38F7 // a bit per output test running
	WalkTestModeRAM = 0x3905 // the walk test's chime mode, 0-2
	VolumeRAM       = 0x3907 // the speaker's live volume
	PinCounterRAM   = 0x394B // a counter that drives a processor pin (0xB964E); rests at 11
	TimersRAM       = 0x394D // the control timers' state
	PCOutputsRAM    = 0x394E
	PanelOutputsRAM = 0x394F
	DigiOutputsRAM  = 0x3950
)

// RAM is where this panel keeps the variable V6.06.03 has at addr (one of the constants above):
// V6.06.02, the default, has them 2 bytes higher, as the test panel does.
func (p *Panel) RAM(addr int) int {
	id := p.Identity
	if id == "" {
		id = Ident
	}
	if strings.Contains(id, "V6.06.03") {
		return addr
	}
	return addr + 2
}

// startUp is what the firmware does with those variables when it starts: the speaker's volume is
// the advisory volume, and config 0x1FE6-0x1FED says where the timers and outputs are (0xBD0EE).
// The variables below them hold what the test panel's did (2026-12-22), so a read 2 bytes too low
// gets a believable wrong answer, as it did there.
func (p *Panel) startUp() {
	p.Live[p.RAM(VolumeRAM)] = p.Mem[0x1078] & 7
	p.Live[p.RAM(WalkTestModeRAM)] = 1
	p.Live[p.RAM(PinCounterRAM)] = 0x0B
	for i, a := range []int{TimersRAM, PCOutputsRAM, PanelOutputsRAM, DigiOutputsRAM} {
		binary.LittleEndian.PutUint16(p.Mem[0x1FE6+2*i:], uint16(p.RAM(a)))
	}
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

// loseReply reports whether to lose the reply to this command or request (LoseReplies).
func (p *Panel) loseReply(first byte) bool {
	if p.LoseReplies[first] > 0 {
		p.LoseReplies[first]--
		return true
	}
	return false
}

// ------------------------------------------------------------------------------- Connect

func (p *Panel) onConnect(conn net.Conn, seq byte, cmd byte, body []byte) {
	p.Received = append(p.Received, int(cmd))
	if p.SlowConnect {
		time.Sleep(300 * time.Millisecond)
	}
	reply := func(data ...byte) {
		if !p.loseReply(cmd) {
			conn.Write(connect.ResponseFrame(seq, append([]byte{cmd}, data...)))
		}
	}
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
		if p.Identity != "" {
			reply([]byte(p.Identity)...)
		} else {
			reply([]byte(Ident)...)
		}
	case connect.CmdSetEventMessages:
		ack(true)
	case connect.CmdResetAreas:
		if !p.Armed && (p.ResetRequired || p.Alarm) {
			p.ResetRequired, p.Alarm = false, false
			p.addLog(45, 5, 0, 1) // Reset After Alarm
		}
		ack(true)
	case connect.CmdGetSystemFlags:
		reply(p.systemFlags()...)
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
			states[i] = p.zoneByte(int(body[0]) + i)
		}
		reply(states...)
	case connect.CmdGetAreaFlags:
		flags := p.areaFlags()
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
		p.virtualKey(body[0])
	case connect.CmdSetLCDDisplay:
		if p.RefuseMessage || len(body) != 32 {
			ack(false)
			return
		}
		p.Message = slices.Clone(body)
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
	case connect.CmdBypassZone, connect.CmdUnbypassZone:
		// As the firmware's handler: zone 1-80, else NAK; then ACK whatever happened. Omitting
		// needs the Omittable attribute (bit 0 of attributes 1), and doesn't look at the areas.
		if len(body) != 1 || body[0] == 0 || int(body[0]) > Zones {
			ack(false)
			return
		}
		ack(true)
		z := int(body[0])
		omit := cmd == connect.CmdBypassZone
		if p.IgnoreBypass || p.Omitted[z] == omit || (omit && p.Mem[0x140+2*(z-1)]&0x01 == 0) {
			return
		}
		if omit {
			p.Omitted[z] = true
		} else {
			delete(p.Omitted, z)
		}
		group := byte(7) // the log's omit group; 8 reinstates
		if !omit {
			group = 8
		}
		// No ZONE message: the real panel sends none for a bypass over Connect (2026-12-09).
		p.addLog(p.Mem[zoneTypes+z-1], group, byte(z), p.Mem[zoneAreas+z-1])
	case connect.CmdGetLogPointer:
		lg := p.systemLog()
		reply(p.Mem[lg.Pointer], p.Mem[lg.Pointer+1])
	case connect.CmdGetLogEvents:
		// As the model's firmware serves them: its stored record, with the second area byte after
		// it where the model keeps that apart (the Elite 168, 9 bytes); 16 bytes on the Elite 640.
		lg := p.systemLog()
		if len(body) != 3 || int(body[2]) > connect.MaxLogEvents || int(binary.LittleEndian.Uint16(body)) >= lg.Entries {
			ack(false)
			return
		}
		slot, n := int(binary.LittleEndian.Uint16(body)), int(body[2])
		var out []byte
		for i := range n {
			k := (slot + i) % lg.Entries
			out = append(out, p.Mem[lg.Base+lg.RecordSize*k:lg.Base+lg.RecordSize*(k+1)]...)
			if lg.HighAreas != 0 {
				out = append(out, p.Mem[lg.HighAreas+k])
			}
		}
		reply(out...)
	case connect.CmdGetPCOutputs:
		reply(p.PCOutputs, 0)
	case connect.CmdSetPCOutputs:
		if len(body) != 4 {
			ack(false)
			return
		}
		// As the firmware does it (0xF9585): set the masked bits to the value.
		v, m := body[0], body[1]
		p.PCOutputs = (p.PCOutputs | v&m) & (v | ^m)
		reply(connect.ACK)
	case connect.CmdGetOutputs:
		if len(body) != 1 || body[0] > 0x10 {
			ack(false)
			return
		}
		reply(p.Outputs[int(body[0])])
	case connect.CmdArmAreas:
		if len(body) < 2 || body[0] > 3 || p.Armed || p.Exiting {
			ack(false)
			return
		}
		reply(connect.ACK)
		p.arm(body[0])
	case connect.CmdDisarmAreas:
		reply(connect.ACK)
		wasArmed := p.Armed
		p.Armed, p.Alarm, p.Exiting, p.Part, p.Entry = false, false, false, false, 0
		p.push([]byte{connect.MsgArea, 1, 0})
		if wasArmed {
			p.addLog(42, 5, 0, 1) // Remote Open/Close, Disarmed
		}
		p.reinstate()
	default:
		ack(false)
	}
}

// arm starts the exit delay for a full or part arm.
func (p *Panel) arm(armType byte) {
	p.ArmTypes = append(p.ArmTypes, armType)
	p.Part = armType != connect.ArmFull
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
}

// zoneByte is a zone's Connect state byte: active, and omitted.
func (p *Panel) zoneByte(z int) byte {
	var b byte
	if p.Open[z] {
		b |= 0x01
	}
	if p.Omitted[z] {
		b |= 0x20
	}
	return b
}

// ZoneByte is zoneByte, locked, for pushing zone events from outside.
func (p *Panel) ZoneByte(z int) byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.zoneByte(z)
}

// reinstate brings omitted zones back on disarm (System options "Omitted zones": reinstated).
func (p *Panel) reinstate() {
	for z := range p.Omitted {
		delete(p.Omitted, z)
		p.push([]byte{connect.MsgZone, byte(z), p.zoneByte(z)})
	}
}

// SetOutput changes an output location's state and pushes an OUTPUT message, as the panel does
// when an output turns on or off.
func (p *Panel) SetOutput(location int, state byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Outputs[location] = state
	p.push([]byte{connect.MsgOutput, byte(location), state})
}

// userCode is user u's code as typed, or "" for none.
func (p *Panel) userCode(u int) string {
	return memmap.CodeDigits(p.Mem[userCodes+3*u : userCodes+3*u+3])
}

func (p *Panel) codeTyped() bool {
	for u := 1; u < 50; u++ {
		if c := p.userCode(u); len(c) >= 4 && c == string(p.typed) {
			return true
		}
	}
	return false
}

// systemTests are the items in the user menu's System Tests, in Down order: the engineer's
// "Do Bell Test" list from the installation manual (INS176). The user menu's own list isn't
// known.
var systemTests = []string{"Test Bell", "Test Strobe", "Test Speaker", "Test Digi", "Test Panel", "LCD Display"}

// userMenu are the user menu's items (INS176's menu table), by number.
var userMenu = map[int]string{0: "Exit Menu", 1: "View Event Log", 2: "Change Code", 3: "Edit Chime Zones",
	4: "System Tests", 5: "Walk Test", 6: "Enable Engineer", 7: "Set System Time", 8: "Set System Date", 9: "Override Timers"}

// virtualKey runs the virtual keypad's menus, as far as the simulator knows them: Chime toggles
// chime (no code); a code then Yes sets the area; a code then Omit opens the Omit menu, where a
// zone number then Yes omits or reinstates that zone (if it has the Omittable attribute). No
// leaves a menu. A code then Menu asks "Do you want Arming Menu ?", Menu again "User Menu ?"
// (as the installation manual's screens suggest), and Yes opens it; in the user menu a digit picks
// an item and Yes opens it. System Tests (4) lists tests, Down steps, Yes starts one and Menu
// stops it; Walk Test (5) asks for areas, then Yes starts it. Menu goes back a level and Reset
// back to the idle screen. These are the sequences the service expects, still to be checked on
// the real panel.
func (p *Panel) virtualKey(k byte) {
	digit := map[byte]byte{0x01: '1', 0x02: '2', 0x03: '3', 0x04: '4', 0x05: '5', 0x06: '6', 0x07: '7', 0x08: '8', 0x09: '9', 0x0A: '0'}
	if p.userMenuKey(k, digit[k]) {
		return
	}
	switch {
	case k == 0x14: // Chime
		p.Chime ^= 0x01
		p.typed = nil
	case digit[k] != 0:
		p.typed = append(p.typed, digit[k])
		if p.codeTyped() { // a code entered clears the panel message (firmware 0xC08C6)
			p.Message = nil
		}
	case k == 0x0B && p.menu == "" && p.codeTyped() && !p.NoOmitMenu: // Omit
		p.menu, p.typed = "omit", nil
	case k == 0x0D && p.menu == "omit": // Yes: toggle the zone
		z, _ := strconv.Atoi(string(p.typed))
		if z >= 1 && z <= Zones && p.Mem[0x140+2*(z-1)]&0x01 != 0 && !p.Armed && !p.Exiting {
			p.Omitted[z] = !p.Omitted[z]
			if !p.Omitted[z] {
				delete(p.Omitted, z)
			}
			p.push([]byte{connect.MsgZone, byte(z), p.zoneByte(z)})
		}
		p.menu, p.typed = "", nil
	case k == 0x0D && p.menu == "" && p.codeTyped() && !p.Armed && !p.Exiting: // a code, then Yes: full set
		p.typed = nil
		p.arm(connect.ArmFull)
	case k == 0x0C && p.menu == "" && p.codeTyped() && !p.Armed && !p.Exiting: // a code, then Menu
		p.menu, p.typed = "ask_arming", nil
	default: // No, Menu and the rest: back to the start
		p.menu, p.typed = "", nil
	}
}

// userMenuKey handles a key in the arming and user menus; false when the keypad isn't in one.
func (p *Panel) userMenuKey(k, digit byte) bool {
	const menu, yes, reset, down, up = 0x0C, 0x0D, 0x15, 0x17, 0x16
	switch p.menu {
	case "ask_arming":
		switch {
		case k == menu && !p.NoUserMenu:
			p.menu = "ask_user"
		case k == yes:
			p.menu = "arming"
		default:
			p.menu = ""
		}
	case "ask_user":
		if k == yes {
			p.menu, p.item = "user", 0
		} else {
			p.menu = ""
		}
	case "arming":
		p.menu = "" // the simulator doesn't run the arming menu
	case "user":
		switch {
		case digit != 0:
			p.item = int(digit - '0')
		case k == yes && p.item == 4:
			p.menu, p.item = "systests", 0
		case k == yes && p.item == 5:
			p.menu = "walkareas"
		case k == menu || k == reset:
			p.menu = ""
		}
	case "systests":
		switch k {
		case down:
			p.item = (p.item + 1) % len(systemTests)
		case up:
			p.item = (p.item + len(systemTests) - 1) % len(systemTests)
		case yes:
			if key := strings.ToLower(strings.TrimPrefix(systemTests[p.item], "Test ")); slices.Contains([]string{"bell", "strobe", "speaker"}, key) {
				p.menu, p.Testing = "testing", key
				p.TestsRun = append(p.TestsRun, key)
			}
		case menu:
			p.menu, p.item = "user", 4
		case reset:
			p.menu = ""
		}
	case "testing":
		if k == menu || k == reset || k == yes {
			p.Testing = ""
			p.menu = map[bool]string{true: "", false: "systests"}[k == reset]
		}
	case "walkareas":
		switch k {
		case yes:
			p.menu, p.Testing = "walking", "walk"
			p.TestsRun = append(p.TestsRun, "walk")
			p.addLog(74, 0, 2, 1) // User Walk Test Start
		case menu:
			p.menu = "user"
		case reset:
			p.menu = ""
		}
	case "walking":
		if k == menu || k == reset {
			p.Testing = ""
			p.addLog(74, 0x80, 2, 1) // ... End (a restore)
			p.menu = map[bool]string{true: "", false: "user"}[k == reset]
		}
	default:
		return false
	}
	p.typed = nil
	return true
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

// Enter opens an entry/exit zone, as someone coming in would. If area 1 is armed, its entry delay
// starts, then the second entry delay, then the alarm (memory's Entry 1 and Second entry delays),
// unless it's disarmed first.
func (p *Panel) Enter(zone int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Open[zone] = true
	p.push([]byte{connect.MsgZone, byte(zone), p.zoneByte(zone)})
	if !p.Armed || p.Alarm || p.Entry != 0 {
		return
	}
	delay := func(addr int) time.Duration {
		return time.Duration(int(p.Mem[addr])|int(p.Mem[addr+1])<<8) * time.Second
	}
	p.Entry = 1
	p.push([]byte{connect.MsgArea, 1, 2})
	p.addLog(34, 16, byte(zone), 1) // Entry Started
	time.AfterFunc(delay(0x0C68), func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.Entry != 1 {
			return
		}
		p.Entry = 2
		time.AfterFunc(delay(0x0CA8), func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.Entry != 2 {
				return
			}
			p.Entry, p.Alarm = 0, true
			p.push([]byte{connect.MsgArea, 1, 5})
			p.addLog(1, 3, byte(zone), 1) // Entry/Exit 1, Alarm
		})
	})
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

// AlarmLog writes an entry into the alarm log's slot and moves its pointer (one byte, the next
// slot) past it.
func (p *Panel) AlarmLog(slot int, code, group, parameter, areas byte, t time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	copy(p.Mem[alarmLog+8*slot:], append([]byte{code, group, parameter, areas}, Stamp(t)...))
	p.Mem[alarmLogPointer] = byte((slot + 1) % 20)
}

// ScreenAddr is where live memory holds the virtual keypad's screen, and WiredScreenAddr the
// wired keypad's, as on the Elite 64.
const (
	ScreenAddr      = 0x0C0A
	WiredScreenAddr = 0x0EAF
)

// LEDAddr is where live memory holds the keypad's lights, as on the Elite 64 (memmap's
// KeypadLEDs: the byte after the virtual keypad's screen and sound).
const LEDAddr = 0x0C2B

// areaFlags is Get Area Flags' reply: a byte per flag, bit n-1 area n.
func (p *Panel) areaFlags() []byte {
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
	switch p.Entry {
	case 1:
		flags[connect.FlagEntry] = 1
	case 2:
		flags[connect.FlagSecondEntry] = 1
	}
	if p.Alarm {
		flags[connect.FlagAlarm] = 1
	}
	if p.ResetRequired {
		flags[connect.FlagResetRequired] = 1
	}
	if p.Testing == "walk" {
		flags[connect.FlagWalkTest] = 1
	}
	flags[connect.FlagChimeEnabled] = p.Chime
	for f, on := range p.PanelTests {
		if on {
			flags[f] |= 1
		}
	}
	return flags
}

func (p *Panel) systemFlags() []byte {
	on := slices.Clone(p.SystemFlags)
	if p.Armed && !p.Part {
		on = append(on, connect.SysFullyArm)
	}
	if !p.Armed {
		on = append(on, connect.SysSystemOpen)
	}
	return connect.SystemFlagsBody(on...)
}

// Where live memory (UDL R) holds what Connect's Get Area Flags, Get System Flags and Get Date and
// Time answer from, on the Elite 64 with firmware V6.06.02 (memmap.LiveState).
const (
	AreaFlagsAddr   = 0x1570
	SystemFlagsAddr = 0x16AE
	ClockAddr       = 0x380A
)

// liveState puts the area flags (a 16-bit word each), system flags and clock in live memory.
func (p *Panel) liveState() {
	if p.Identity != "" { // another model keeps them elsewhere
		return
	}
	for i, f := range p.areaFlags() {
		p.Live[AreaFlagsAddr+2*i], p.Live[AreaFlagsAddr+2*i+1] = f, 0
	}
	copy(p.Live[SystemFlagsAddr:], p.systemFlags())
	t := connect.DateTimeBody(p.Clock()) // day, month, year, hour, minute, second
	copy(p.Live[ClockAddr:], append(slices.Clone(t[3:]), t[:3]...))
}

// LEDs is the keypad's lights as the real panel sets them (firmware 0xE6F76): bit 0 mains off,
// 1 armed, 2 ready, 4 attention (reset required, service, confirm devices), 5 zones omitted.
func (p *Panel) LEDs() byte {
	var b byte
	if slices.Contains(p.SystemFlags, connect.SysMainsOff) {
		b |= 1
	}
	if p.Armed {
		b |= 2
	}
	open := false
	for _, o := range p.Open {
		open = open || o
	}
	if !p.Armed && !open {
		b |= 4
	}
	if p.ResetRequired || slices.Contains(p.SystemFlags, connect.SysServiceRequired) {
		b |= 0x10
	}
	for _, o := range p.Omitted {
		if o {
			b |= 0x20
		}
	}
	return b
}

// Screen is what the keypad shows when idle: the banner, then the time and date as the real
// panel writes them ("19:58.06 Thu 03 ").
func (p *Panel) Screen() []byte {
	if len(p.Message) == 32 && p.Message[0] != 0 && p.menu == "" {
		return slices.Clone(p.Message)
	}
	if p.menu == "omit" {
		return []byte(fmt.Sprintf("%-16s%-16s", "Omit zones", "Zone: "+string(p.typed)))
	}
	screen := func(a, b string) []byte { return []byte(fmt.Sprintf("%-16.16s%-16.16s", a, b)) }
	switch p.menu {
	case "ask_arming":
		return screen("Do you want", "Arming Menu ?")
	case "ask_user":
		return screen("Do you want", "User Menu ?")
	case "arming":
		return screen("Arming Menu", "Exit Menu")
	case "user":
		return screen("Select Option:", fmt.Sprintf("%d %s", p.item, userMenu[p.item]))
	case "systests":
		return screen("System Tests", systemTests[p.item])
	case "testing":
		return screen(systemTests[p.item], "Active")
	case "walkareas":
		return screen("Walk Test Areas", ">A<")
	case "walking":
		return screen("Zones that need", "testing: 09 10")
	}
	banner := string(bytes.TrimRight(p.Mem[0x1180:0x1190], " "))
	t := p.Clock()
	line2 := fmt.Sprintf("%02d:%02d.%02d %s %02d ", t.Hour(), t.Minute(), t.Second(), t.Format("Mon"), t.Day())
	return []byte(fmt.Sprintf("%-16s%-16s", banner, line2))[:32]
}

// ----------------------------------------------------------------------------------- UDL

func (p *Panel) onUDL(conn net.Conn, body []byte) {
	reply := func(b ...byte) {
		if p.loseReply(body[0]) {
			return
		}
		frame := udl.Frame(b)
		if p.SlowUDL {
			time.Sleep(27*time.Millisecond + time.Duration(len(frame))*time.Second*11/19200)
		}
		conn.Write(frame)
	}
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
	case cmd == udl.Test && len(rest) == 2:
		p.Tests = append(p.Tests, slices.Clone(rest))
		if p.PanelTests == nil {
			p.PanelTests = map[int]bool{}
		}
		switch {
		case rest[0] == udl.TestStop:
			clear(p.PanelTests)
			p.Live[p.RAM(OutputTestsRAM)] &^= 0x0B
		case rest[0] == udl.TestBell && rest[1] == 1:
			p.PanelTests[connect.FlagStrobe] = true
		case rest[0] == udl.TestBell:
			p.PanelTests[connect.FlagBellSAB] = true
		case rest[0] == udl.TestSpeaker:
			p.PanelTests[connect.FlagInternalAlarm] = true
			p.Live[p.RAM(VolumeRAM)] = rest[1] & 7
		case rest[0] == udl.TestPanelOutputs:
			p.Live[p.RAM(OutputTestsRAM)] |= 2
			p.Live[p.RAM(PanelOutputsRAM)] = rest[1] & 0x1F
		case rest[0] == udl.TestDigiOutputs:
			p.Live[p.RAM(OutputTestsRAM)] |= 1
			p.Live[p.RAM(DigiOutputsRAM)] = rest[1]
		default:
			reply(connect.NAK)
			return
		}
		reply(udl.ACK)
	case (cmd == 'O' || cmd == 'R') && len(rest) == 4:
		addr, n := int(rest[0])<<16|int(rest[1])<<8|int(rest[2]), int(rest[3])
		mem, letter := p.Mem, byte('I')
		if cmd == 'R' {
			mem, letter = p.Live, 'W'
			p.liveState()
			copy(p.Live[ScreenAddr:], p.Screen())
			p.Live[LEDAddr] = p.LEDs()
			wired := p.WiredScreen
			if wired == nil {
				wired = p.Screen()
			}
			copy(p.Live[WiredScreenAddr:WiredScreenAddr+32], wired)
		}
		if cmd == 'O' {
			p.ConfigReads++
		} else {
			p.LiveReads++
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
	case cmd == 'W' && len(rest) >= 4:
		addr, n := int(rest[0])<<16|int(rest[1])<<8|int(rest[2]), int(rest[3])
		data := rest[4:]
		if len(data) != n || addr+n > len(p.Live) {
			reply(connect.NAK)
			return
		}
		copy(p.Live[addr:], data)
		p.LiveWrites = append(p.LiveWrites, LiveWrite{addr, bytes.Clone(data)})
		reply(udl.ACK)
	case cmd == 'I' && len(rest) >= 4:
		addr, n := int(rest[0])<<16|int(rest[1])<<8|int(rest[2]), int(rest[3])
		data := rest[4:]
		if len(data) != n || addr+n > len(p.Mem) || p.RefuseWrites || (p.RefuseWritesAfter > 0 && len(p.UDLWrites) >= p.RefuseWritesAfter) {
			reply(connect.NAK)
			return
		}
		copy(p.Mem[addr:], data)
		if addr < udlPassword+16 && addr+n > udlPassword { // the next login needs the new one
			p.password = bytes.TrimRight(p.Mem[udlPassword:udlPassword+16], " ")
			p.password = bytes.Clone(p.password)
		}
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

// Fixture is config memory shaped like the test panel's (Elite 64, V6.06.02), with made-up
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
	for _, t := range [][2]int{{0x05E8, 64}, {0x0D58, 30}, {0x0E50, 256}, {0x11A0, 16}, {0x1A30, 32}, {0x1F80, 64}, {0x5300, 32}} {
		put(m, t[0], "", t[1])
	}
	put(m, 0x1A30, "07700900123", 16) // an SMS number (Ofcom's drama range)
	// Tags for users 2-4 (as on the real panel), a keyfob for user 3 (none on the real panel);
	// four learned Ricochet devices.
	for u := range 50 {
		copy(m[0x4226+4*u:], []byte{0xFF, 0xFF, 0xFF, 0xFF})
		copy(m[0x5320+4*u:], []byte{0xFF, 0xFF, 0xFF, 0xFF})
	}
	for u, id := range map[int][]byte{2: {0xA1, 0xB2, 0xC3, 0xD4}, 3: {0xA1, 0xB2, 0xC3, 0xD5}, 4: {0xA1, 0xB2, 0xC3, 0xD6}} {
		copy(m[0x4226+4*u:], id)
	}
	copy(m[0x5320+4*3:], []byte{0xF0, 0xB1, 0xF0, 0xB2})
	// Ricochet slots are per zone (device n is zone n+8): a contact on zone 9 and PIRs on 10-12,
	// with their types at 0x06E8 as on the real panel.
	for i := range 64 {
		copy(m[0x51EA+3*i:], []byte{0xFF, 0xFF, 0xFF})
		m[0x06E8+i] = 0xFF
	}
	copy(m[0x51EA:], []byte{0x20, 0x00, 0x01, 0x02, 0x3C, 0x01, 0x02, 0x3C, 0x02, 0x02, 0x3C, 0x03})
	copy(m[0x06E8:], []byte{0x21, 0x12, 0x12, 0x12})
	// The receiver's last report about each (9 bytes a zone, zone 9 first), as read on 2026-12-21:
	// a count, then perhaps the temperature in °C, the battery and two bytes that vary.
	for i, r := range [][]byte{{4, 0x13, 0xA7, 0x00, 0x10}, {4, 0x14, 0xA4, 0x00, 0x11}, {4, 0x15, 0xA2, 0x0E, 0x03}, {4, 0x17, 0xA1, 0x00, 0x0F}} {
		copy(m[0x5518+9*i:], r)
	}
	// Secrets outside any resource: the Unique ID, the second code table and module PINs.
	copy(m[0x5CF4:], []byte("UNIQUE-ID-AND-RADIO-KEY-32-BYTES"))
	for i := range 8 {
		copy(m[0x5E49+3*i:], []byte{0x12, 0x34, 0xDD})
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
	for u, name := range []string{"Engineer", "Master", "Alex", "Sam", "Spare"} {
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
	put(m, 0x1140, "Call the installer", 32)
	put(m, 0x1160, "No Location Text Has Been Setup", 32)
	put(m, 0x1180, "Fake Panel", 16)
	put(m, 0x1190, " * PART ARMED * ", 16)
	put(m, 0x1800, "Evening Arm", 16)
	put(m, 0x1810, "Bedtime Arm 1", 16)
	put(m, 0x1820, "Bedtime Arm 2", 16)
	put(m, udlPassword, password, 16)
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
	m[alarmLogPointer] = 1
	m[0x1FCA], m[0x1FCC] = 1, 1 // Confirm Devices: keypad 1 and expander 1
	return m
}

// LiveWrite is one UDL write to live memory.
type LiveWrite struct {
	Addr int
	Data []byte
}

// networkLive fills the wired devices' live status (memmap.NetworkLive, from live 0x0F00) as the
// real panel had it on 2026-12-11: keypad 1 and expander 1 fitted and present, the expander with
// 4 errors, no volts reported and its aux input low; keypad outputs 1-8 shown on.
func (p *Panel) networkLive() {
	copy(p.Live[0x0F00:], []byte{0x32})
	copy(p.Live[0x0F10:], []byte{0x32})
	p.Live[0x0F30] = 4
	copy(p.Live[0x0F40:], []byte{0x09, 0x00, 0x01, 0x00, 0x01, 0x00})
	p.Live[0x0F5A] = 0xFF
	p.Live[0x168E] = 0xFF
}

// ricochetLive fills the live Ricochet records (memmap.RicochetLive: at UDL live 0x2224 and
// 0x261C) for the four devices as the real panel had them on 2026-12-09, with zone 12 relayed
// through zone 10, its battery low, its last message over an hour ago and the panel still waiting
// for it to go from awake to auto. One receiver has the first 32 wireless zones, as there.
func (p *Panel) ricochetLive() {
	for d := range 64 {
		copy(p.Live[0x2224+7*d:], []byte{0xFF, 0, 0, 0, 0, 0xFF, 0xFF})
	}
	recs := [][]byte{
		{0x21, 0x22, 0x02, 0x00, 0x00, 0x2e, 0x4a},
		{0x12, 0x33, 0x03, 0x00, 0x00, 0x1d, 0x4e},
		{0x12, 0x33, 0x03, 0x00, 0x00, 0x23, 0x4c},
		{0x12, 0x32, 0x03, 0x00, 0x10, 0xF4, 0x4d},
	}
	msgs := map[int][]byte{
		0x4a: {0x00, 0x06, 0, 0, 0, 0, 0x0e, 0x0e, 0, 0, 0},
		0x4e: {0x01, 0x06, 0, 0, 0, 0, 0xf9, 0x0d, 0, 0, 0},
		0x4c: {0x02, 0x06, 0, 0, 0, 0, 0x44, 0x0b, 0, 0, 0},
		0x4d: {0x03, 0x06, 2, 0, 0x08, 0, 0x4a, 0x07, 0, 0, 0},
	}
	for d, r := range recs {
		copy(p.Live[0x2224+7*d:], r)
	}
	for k, m := range msgs {
		copy(p.Live[0x261C+11*k:], m)
	}
	copy(p.Live[0x2C70:], []byte{0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF})
	// The receiver's own record: expander 1, 32 zones, network 5 on 868 MHz, version 3.1.15.
	copy(p.Live[0x23EC:], []byte{0x00, 0x20, 0x20, 0x00, 0x05})
	copy(p.Live[0x23EC+0x1D:], []byte{0x82, 3, 1, 15, 0x10})
}

// systemLog is the system log of the model the panel says it is (Identity), from its memory map;
// the Elite 64's when the model has none.
func (p *Panel) systemLog() memmap.Log {
	id := Ident
	if p.Identity != "" {
		id = p.Identity
	}
	info := connect.ParseIdentification([]byte(id))
	if m, _ := memmap.Resolve(info.Model, info.Firmware); m != nil {
		if lg, ok := m.Log("system"); ok {
			return lg
		}
	}
	return memmap.Log{Pointer: systemLogPointer, Base: systemLog, Entries: systemLogEntries, RecordSize: 8}
}
