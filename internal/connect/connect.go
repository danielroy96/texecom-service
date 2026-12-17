// Package connect implements Texecom's Connect protocol (panel firmware v4+), as spoken by a
// COM port set to "No Module Fitted" at 19200 8N2. Tested on a Premier Elite 64, V6.06.02.
//
// Frames, both ways:  't' type length seq payload crc8
//
//	type    'C' command (us), 'R' response (panel), 'M' unsolicited message (panel)
//	length  the whole frame, header and CRC included
//	seq     ours for commands; the panel echoes it. Messages count on their own.
//	crc8    polynomial 0x85, initial 0xFF, not reflected, over everything before it
//
// A response payload starts with the command byte, then the data, or ACK 06 / NAK 15.
//
// Command and message numbers, zone types and log event names follow the decoder by Joseph
// Heenan and Charly Anderson (github.com/mpredfearn/texecom-connect, Apache-2.0). Area flags,
// the fault and tamper tables and "reset before disarm after an alarm" follow
// metaljay/ha-texecom (MIT). The code here is our own.
package connect

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	ACK = 0x06
	NAK = 0x15
)

// Commands.
const (
	CmdLogin                  = 1
	CmdGetZoneState           = 2
	CmdGetZoneDetails         = 3
	CmdBypassZone             = 4 // zone: omits it if it's Omittable. The panel ACKs either way: read the zone back
	CmdUnbypassZone           = 5 // zone: reinstates it. ACKs either way, like 4
	CmdArmAreas               = 6
	CmdDisarmAreas            = 8
	CmdResetAreas             = 9
	CmdGetSystemFlags         = 10
	CmdGetAreaFlags           = 11
	CmdKeyPress               = 12 // one key byte (Wintex's key codes); the panel ACKs. From shuuryou/texmond's reply table
	CmdGetLCDDisplay          = 13
	CmdSetLCDDisplay          = 14 // exactly 32 bytes of text: the panel NAKs any other length (firmware, docs/connect-protocol.md)
	CmdGetLogPointer          = 15 // the system log's next slot, 2 bytes little-endian
	CmdGetLogEvents           = 16 // slot (2 bytes LE), count (1-10): count 8-byte entries from slot on
	CmdGetPCOutputs           = 18 // reply: 2 bytes, the PC control outputs (RAM 0x394E: bit n-1 is PC output n) and the X-10 outputs (0x3958)
	CmdSetPCOutputs           = 19 // value, mask, value 2, mask 2: sets 0x394E's masked bits to value; the second pair toggles X-10 outputs. Only sent as PCOutputsBody builds it (Guarded)
	CmdGetOutputs             = 20 // an output location (0-9 the panel's own, as OutputLocationName): its state byte
	CmdGetPanelIdentification = 22
	CmdGetDateTime            = 23 // reply: day, month, year-2000, hour, minute, second
	CmdSetDateTime            = 24 // the same 6 bytes; the panel ACKs and logs Date and Time Changed (from shuuryou/texmond; works on the Elite 64 V6.06.02, 2026-12-05)
	CmdGetSystemPower         = 25
	CmdGetUser                = 27 // the reply holds the user's code after the name: only the name is read
	CmdGetAreaDetails         = 35
	CmdGetZoneChanges         = 36
	CmdSetEventMessages       = 37
)

// MaxLogEvents is the most entries one Get Log Events returns.
const MaxLogEvents = 10

// Forbidden are command numbers the service must never send (docs/connect-protocol.md, read from
// the panel firmware): 0xE0 restarts the panel into its firmware loader, where it stays (alarm
// off, even after a power cycle) until a flasher runs it; 0xE1/0xE2 are for firmware upgrades, 21 drives
// outputs directly (one frame could sound the bell), 26 and 28 change or delete users and their
// codes, and 38 and 39 are for Texecom's comms modules (39 can rewrite the UDL password). The
// link refuses them, so no bug or crafted request can reach the panel with one.
var Forbidden = map[byte]string{
	21: "set outputs", 26: "set user", 28: "delete user",
	38: "comms module status", 39: "comms module handshake",
	0xE0: "restart into the firmware loader", 0xE1: "upgrade marker", 0xE2: "comms module mode", 0xE7: "comms module",
}

// Guarded are commands the link sends only with a body their check accepts. Set PC Outputs (19)
// only switches PC control outputs: its X-10 half (value 2, mask 2) must be zero, so it can't
// touch anything else. PC control outputs drive only the outputs an installer set to the PC
// control type (firmware: the keypad's PC output menu at 0xD04B8 toggles the same bits).
var Guarded = map[byte]func(body []byte) bool{
	CmdSetPCOutputs: func(b []byte) bool { return len(b) == 4 && b[2] == 0 && b[3] == 0 },
}

// PCOutputs is how many PC control outputs the panel has (the output editor's limit for the PC
// control group, firmware table 0xA028C; the keypad names the first four).
const PCOutputs = 8

// PCOutputsBody is Set PC Outputs' body: PC output n (1-8) on or off, the rest and X-10 left alone.
func PCOutputsBody(n int, on bool) []byte {
	bit := byte(1) << (n - 1)
	v := byte(0)
	if on {
		v = bit
	}
	return []byte{v, bit, 0, 0}
}

// Message types, and the SET_EVENT_MESSAGES flags (bit per type).
const (
	MsgDebug  = 0
	MsgZone   = 1
	MsgArea   = 2
	MsgOutput = 3
	MsgUser   = 4
	MsgLog    = 5

	EventsZone   = 1 << MsgZone
	EventsArea   = 1 << MsgArea
	EventsOutput = 1 << MsgOutput
	EventsUser   = 1 << MsgUser
	EventsLog    = 1 << MsgLog
)

// ARM_AREAS' first byte: the arm type. Full is what Home Assistant has always sent; part arms
// 1-3 follow texecom-connect's command table (to check on the real panel: the area should come
// back part armed).
const (
	ArmFull  = 0
	ArmPart1 = 1
	ArmPart2 = 2
	ArmPart3 = 3
)

// GET_AREA_FLAGS: one area bitmap per flag. Read 0..AreaFlagCount-1 in one request.
const (
	AreaFlagCount     = 72
	FlagAlarm         = 0
	FlagReady         = 16 // ready to arm: no zone open
	FlagEntry         = 17
	FlagSecondEntry   = 18
	FlagExit          = 19
	FlagArmed         = 21
	FlagFullArmed     = 22
	FlagPartArmed     = 23
	FlagPartArming    = 24
	FlagForceArmed    = 26
	FlagBellSAB       = 28
	FlagBellSCB       = 29
	FlagStrobe        = 30
	FlagDetectorReset = 32
	FlagWalkTest      = 33 // the panel's walk test is running in the area
	FlagResetRequired = 36
	FlagChimeMimic    = 38 // a zone just chimed in the area (the panel's chime counters run)
	FlagChimeEnabled  = 39 // chime is on: the Chime key toggles it (firmware 0xC0A22, RAM 0x15BE)
	FlagOnTest        = 42 // zones in the area are on soak test
	FlagTestFail      = 43 // a zone on soak test has activated
	FlagInternalAlarm = 44 // the panel's speakers sound an alarm; the speaker test sets it too
)

const UserNameLength = 8

// CRC8 is the frame checksum: polynomial 0x85, initial 0xFF.
func CRC8(data []byte) byte {
	crc := byte(0xFF)
	for _, b := range data {
		crc ^= b
		for range 8 {
			if crc&0x80 != 0 {
				crc = crc<<1 ^ 0x85
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func frame(kind byte, seq byte, payload []byte) []byte {
	f := append([]byte{'t', kind, byte(len(payload) + 5), seq}, payload...)
	return append(f, CRC8(f))
}

// Command frames a command with its body.
func Command(seq byte, cmd byte, body []byte) []byte {
	return frame('C', seq, append([]byte{cmd}, body...))
}

// ResponseFrame and MessageFrame frame panel-side traffic (the fake panel uses them).
func ResponseFrame(seq byte, payload []byte) []byte { return frame('R', seq, payload) }
func MessageFrame(seq byte, payload []byte) []byte  { return frame('M', seq, payload) }

// ------------------------------------------------------------------------------------ messages

// ZoneState is a zone's state byte: bits 0-1 secure/active/tamper/short, then fault, failed
// test, alarmed, bypassed (manual, auto) and masked.
type ZoneState byte

var conditions = [4]string{"secure", "active", "tamper", "short"}

func (z ZoneState) Condition() string { return conditions[z&3] }
func (z ZoneState) Active() bool      { return z&3 == 1 }
func (z ZoneState) Fault() bool       { return z&(1<<2) != 0 }
func (z ZoneState) FailedTest() bool  { return z&(1<<3) != 0 }
func (z ZoneState) Alarmed() bool     { return z&(1<<4) != 0 }
func (z ZoneState) Bypassed() bool    { return z&0x60 != 0 }
func (z ZoneState) Masked() bool      { return z&(1<<7) != 0 }

// Attributes is the state as Home Assistant attributes (and the gateway's JSON).
func (z ZoneState) Attributes() map[string]any {
	return map[string]any{
		"condition": z.Condition(), "fault": z.Fault(), "failed_test": z.FailedTest(),
		"alarmed": z.Alarmed(), "bypassed": z.Bypassed(), "masked": z.Masked(),
	}
}

// Message is a decoded unsolicited message.
type Message any

type ZoneEvent struct {
	Zone  int
	State ZoneState
}

type AreaEvent struct {
	Area  int
	State string // an AreaStates value, or "unknown_<n>"
}

type UserEvent struct {
	User   int
	Method string // code | tag | code+tag
}

type LogEvent struct {
	Code      int
	Name      string
	Group     int
	Parameter int // often the zone or user number
	Areas     int // bitmap
	Timestamp string
}

// OutputEvent is an OUTPUT message: one location's outputs, a bit each (bit 0 is the first).
// Locations follow Joseph Heenan's texecomConnect.py; see OutputLocationName.
type OutputEvent struct {
	Location int
	State    byte
}

type OtherMessage struct{ Payload []byte }

// OutputLocationName names an output location: the panel's own outputs, then network devices as
// network<<4 | device. Unchecked on the Elite 64.
func OutputLocationName(loc int) string {
	names := []string{"Panel outputs", "Digi outputs", "Digi channels 1-8", "Digi channels 9-16",
		"Redcare outputs", "Custom output 1", "Custom output 2", "Custom output 3", "Custom output 4", "X-10 outputs"}
	switch {
	case loc < len(names):
		return names[loc]
	case loc >= 0x10:
		return fmt.Sprintf("Network %d device %d", loc>>4, loc&0x0F)
	}
	return fmt.Sprintf("Location %d", loc)
}

// AreaStates maps AREA message states to Home Assistant alarm_control_panel states. On the
// test Elite 64 (2026-12-06), part set 1 sends 4 then 6, and part sets 2 and 3 end on 7 and 8,
// from a keypad or Connect; 6-8 aren't in the decoders this follows. All part sets are
// armed_home: Home Assistant can only full set here, so which part set doesn't change anything.
var AreaStates = map[byte]string{
	0: "disarmed", 1: "arming", 2: "pending", 3: "armed_away", 4: "armed_home", 5: "triggered",
	6: "armed_home", 7: "armed_home", 8: "armed_home",
}

func DecodeMessage(payload []byte) Message {
	if len(payload) == 0 {
		return OtherMessage{payload}
	}
	kind, body := payload[0], payload[1:]
	switch {
	case kind == MsgZone && (len(body) == 2 || len(body) == 3):
		zone := int(body[0])
		if len(body) == 3 {
			zone |= int(body[1]) << 8
		}
		return ZoneEvent{zone, ZoneState(body[len(body)-1])}
	case kind == MsgArea && len(body) >= 2:
		state, ok := AreaStates[body[1]]
		if !ok {
			state = fmt.Sprintf("unknown_%d", body[1])
		}
		return AreaEvent{int(body[0]), state}
	case kind == MsgUser && len(body) >= 2:
		method := map[byte]string{0: "code", 1: "tag", 2: "code+tag"}[body[1]]
		if method == "" {
			method = strconv.Itoa(int(body[1]))
		}
		return UserEvent{int(body[0]), method}
	case kind == MsgOutput && len(body) == 2:
		return OutputEvent{int(body[0]), body[1]}
	case kind == MsgLog && (len(body) == 8 || len(body) == 9):
		return DecodeLogRecord(body)
	}
	return OtherMessage{payload}
}

// DecodeLogRecord decodes a log entry: in a LOG message, and in the panel's stored log, which
// uses the same 8-byte record (9 on 168-zone panels: a second area byte at the end). The Elite
// 640 stores 16 bytes (its log routine, 0xC9ABE): the parameter is two bytes (2-3, its zone and
// user numbers pass 255) and the areas a 64-bit mask after the timestamp (8-15), so areas 54-64
// are past what a JSON number holds exactly.
func DecodeLogRecord(b []byte) LogEvent {
	param, areas := int(b[2]), int(b[3])
	switch len(b) {
	case 9:
		areas |= int(b[8]) << 8
	case 16:
		param = int(binary.LittleEndian.Uint16(b[2:4]))
		areas = int(binary.LittleEndian.Uint64(b[8:16]))
	}
	return LogEvent{Code: int(b[0]), Name: LogEventName(int(b[0])), Group: int(b[1] & 0x3F),
		Parameter: param, Areas: areas, Timestamp: LogTimestamp(b[4:8])}
}

// LogTimestamp decodes the panel's packed 32-bit little-endian time.
func LogTimestamp(b []byte) string {
	t := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d",
		2000+(t>>26&63), t>>12&15, t>>21&31, t>>16&31, t>>6&63, t&63)
}

func LogEventName(code int) string {
	if name, ok := LogEvents[code]; ok {
		return name
	}
	return fmt.Sprintf("Event %d", code)
}

// ----------------------------------------------------------------------------------- responses

type PanelInfo struct {
	Model    string `json:"model"`
	Zones    int    `json:"zones"`
	Firmware string `json:"firmware"`
}

// ParseIdentification: "Elite 64     ENG->SW V6.06.02LS1" -> model, zone count, firmware.
func ParseIdentification(data []byte) PanelInfo {
	words := strings.Fields(string(data))
	if len(words) == 0 {
		return PanelInfo{}
	}
	for i, w := range words {
		if n, err := strconv.Atoi(w); err == nil {
			return PanelInfo{strings.Join(words[:i+1], " "), n, words[len(words)-1]}
		}
	}
	return PanelInfo{strings.Join(words[:len(words)-1], " "), 0, words[len(words)-1]}
}

type ZoneDetails struct {
	Type  int
	Areas int
	Name  string
}

func (d ZoneDetails) Used() bool { return d.Type != 0 }

func ParseZoneDetails(data []byte, areaBytes int) ZoneDetails {
	if len(data) < 1+areaBytes {
		return ZoneDetails{}
	}
	areas := 0
	for i := range areaBytes {
		areas |= int(data[1+i]) << (8 * i)
	}
	name := bytes.ReplaceAll(data[1+areaBytes:], []byte{0}, []byte{' '})
	return ZoneDetails{int(data[0]), areas, strings.TrimSpace(string(name))}
}

type Power struct {
	PanelVoltage     float64 `json:"panel_voltage"`
	BatteryVoltage   float64 `json:"battery_voltage"`
	PanelCurrentMA   int     `json:"panel_current_ma"`
	BatteryCurrentMA int     `json:"battery_current_ma"`
}

func round2(v float64) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
	return f
}

func ParsePower(data []byte) (Power, error) {
	if len(data) < 5 {
		return Power{}, fmt.Errorf("short power reply (%d bytes)", len(data))
	}
	ref, sysV, batV := float64(data[0]), float64(data[1]), float64(data[2])
	return Power{round2(13.7 + (sysV-ref)*0.07), round2(13.7 + (batV-ref)*0.07),
		int(data[3]) * 9, int(data[4]) * 9}, nil
}

// AreaBitmap is a one-area bitmap of `size` bytes.
func AreaBitmap(area, size int) []byte {
	b := make([]byte, size)
	b[(area-1)/8] = 1 << ((area - 1) % 8)
	return b
}

// AreaFlags is a GET_AREA_FLAGS reply from flag 0.
type AreaFlags struct {
	Data []byte
	Size int // bytes per area bitmap
}

func (f AreaFlags) Has(flag, area int) bool {
	chunk := f.Data[min(flag*f.Size, len(f.Data)):min((flag+1)*f.Size, len(f.Data))]
	if len(chunk) != f.Size {
		return false
	}
	i := (area - 1) / 8
	return i < len(chunk) && chunk[i]>>((area-1)%8)&1 == 1
}

// AnyArea reports whether any area has any of these flags.
func (f AreaFlags) AnyArea(flags ...int) bool {
	for _, fl := range flags {
		for _, b := range f.Data[min(fl*f.Size, len(f.Data)):min((fl+1)*f.Size, len(f.Data))] {
			if b != 0 {
				return true
			}
		}
	}
	return false
}

func (f AreaFlags) Complete() bool { return len(f.Data) == AreaFlagCount*f.Size }

// State is the area's Home Assistant state. An exit delay sets Exit (or Part Arming) before
// Armed; after a full arm, Exit can stay set a moment longer, so Armed wins.
func (f AreaFlags) State(area int) string {
	on := func(flags ...int) bool {
		for _, fl := range flags {
			if f.Has(fl, area) {
				return true
			}
		}
		return false
	}
	switch {
	case on(FlagAlarm):
		return "triggered"
	case on(FlagEntry, FlagSecondEntry):
		return "pending"
	case on(FlagExit, FlagPartArming) && !on(FlagArmed):
		return "arming"
	case on(FlagPartArmed):
		return "armed_home"
	case on(FlagArmed, FlagFullArmed, FlagForceArmed):
		return "armed_away"
	}
	return "disarmed"
}

// ParseUserName returns a user's name from a GET_USER reply, or "" for a NAK. The rest of the
// reply (the code) is never decoded.
func ParseUserName(data []byte) string {
	if len(data) <= UserNameLength {
		return ""
	}
	return strings.TrimSpace(string(bytes.ReplaceAll(data[:UserNameLength], []byte{0}, []byte{' '})))
}

// ParseDateTime reads a GET_DATE_TIME reply (day, month, year-2000, hour, minute, second) as a
// time in loc, the zone the panel keeps its clock in. Extra bytes are ignored.
func ParseDateTime(data []byte, loc *time.Location) (time.Time, error) {
	if len(data) < 6 {
		return time.Time{}, fmt.Errorf("short date and time reply (%d bytes)", len(data))
	}
	d, mo, y, h, mi, s := int(data[0]), int(data[1]), int(data[2]), int(data[3]), int(data[4]), int(data[5])
	if d < 1 || d > 31 || mo < 1 || mo > 12 || h > 23 || mi > 59 || s > 59 {
		return time.Time{}, fmt.Errorf("the panel's date and time don't make sense: % x", data[:6])
	}
	return time.Date(2000+y, time.Month(mo), d, h, mi, s, 0, loc), nil
}

// DateTimeBody is SET_DATE_TIME's body for t, in t's own zone.
func DateTimeBody(t time.Time) []byte {
	return []byte{byte(t.Day()), byte(t.Month()), byte(t.Year() - 2000), byte(t.Hour()), byte(t.Minute()), byte(t.Second())}
}
