package connect

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Frames marked "captured" are real traffic with the panel (Premier Elite 64, 2026-12-03).
var (
	loginAck = []byte{0x74, 0x52, 0x07, 0x00, 0x01, 0x06, 0xe3} // captured
	ident    = append(append([]byte{0x74, 0x52, 0x26, 0x01, 0x16}, "Elite 64     ENG->SW V6.06.02LS1"...), 0x0e)
	power    = []byte{0x74, 0x52, 0x0b, 0x02, 0x19, 0xb0, 0xae, 0xad, 0x1c, 0x01, 0xb0} // captured
)

func TestCommandsMatchCapturedFrames(t *testing.T) {
	for _, tc := range []struct {
		seq, cmd byte
		want     []byte
	}{
		{1, CmdGetPanelIdentification, []byte{0x74, 0x43, 0x06, 0x01, 0x16, 0xfb}},
		{2, CmdGetSystemPower, []byte{0x74, 0x43, 0x06, 0x02, 0x19, 0xe5}},
		{3, CmdGetLCDDisplay, []byte{0x74, 0x43, 0x06, 0x03, 0x0d, 0x0a}},
	} {
		if got := Command(tc.seq, tc.cmd, nil); !bytes.Equal(got, tc.want) {
			t.Errorf("Command(%d, %d) = % x, want % x", tc.seq, tc.cmd, got, tc.want)
		}
	}
	// The captured responses carry valid CRCs.
	for _, f := range [][]byte{loginAck, ident, power} {
		if CRC8(f[:len(f)-1]) != f[len(f)-1] {
			t.Errorf("bad CRC on captured frame % x", f)
		}
	}
}

func TestIdentification(t *testing.T) {
	got := ParseIdentification(ident[5 : len(ident)-1])
	if want := (PanelInfo{"Elite 64", 64, "V6.06.02LS1"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestPower(t *testing.T) {
	got, err := ParsePower(power[5 : len(power)-1])
	if want := (Power{13.56, 13.49, 252, 9}); err != nil || got != want {
		t.Errorf("got %+v %v, want %+v", got, err, want)
	}
	if _, err := ParsePower([]byte{1}); err == nil {
		t.Error("short reply accepted")
	}
}

func TestZoneDetails(t *testing.T) {
	data := append([]byte{3, 1}, append([]byte("Bedroom"), make([]byte, 25)...)...)
	if d := ParseZoneDetails(data, 1); d != (ZoneDetails{3, 1, "Bedroom"}) || !d.Used() {
		t.Errorf("got %+v", d)
	}
	if ParseZoneDetails(make([]byte, 34), 1).Used() {
		t.Error("type 0 is unused")
	}
}

func TestZoneEventAndStates(t *testing.T) {
	ev := DecodeMessage([]byte{MsgZone, 9, 0x01}).(ZoneEvent)
	if ev.Zone != 9 || !ev.State.Active() {
		t.Errorf("got %+v", ev)
	}
	tamper := ZoneState(0x02 | 0x04 | 0x20)
	want := map[string]any{"condition": "tamper", "fault": true, "failed_test": false,
		"alarmed": false, "bypassed": true, "masked": false}
	if tamper.Active() || !reflect.DeepEqual(tamper.Attributes(), want) {
		t.Errorf("got %v", tamper.Attributes())
	}
}

func TestAreaEvents(t *testing.T) {
	for state, want := range map[byte]string{1: "arming", 3: "armed_away", 4: "armed_home", 5: "triggered", 6: "armed_home", 7: "armed_home", 8: "armed_home", 9: "unknown_9"} {
		if got := DecodeMessage([]byte{MsgArea, 1, state}); got != (AreaEvent{1, want}) {
			t.Errorf("state %d: got %+v", state, got)
		}
	}
}

func stamp(y, mo, d, h, mi, s uint32) []byte {
	return binary.LittleEndian.AppendUint32(nil, y<<26|d<<21|h<<16|mo<<12|mi<<6|s)
}

func TestLogEvent(t *testing.T) {
	got := DecodeMessage(append([]byte{MsgLog, 99, 0x41, 12, 0b1}, stamp(26, 12, 3, 0, 55, 22)...))
	want := LogEvent{99, "RF Device Low Battery", 1, 12, 1, "2026-12-03 00:55:22"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestUnknownMessageIsKept(t *testing.T) {
	got := DecodeMessage([]byte{MsgDebug, 0, 1}).(OtherMessage)
	if !bytes.Equal(got.Payload, []byte{0, 0, 1}) {
		t.Errorf("got %+v", got)
	}
}

func TestOutputMessage(t *testing.T) {
	if got := DecodeMessage([]byte{MsgOutput, 1, 0b101}); got != (OutputEvent{1, 0b101}) {
		t.Errorf("got %+v", got)
	}
	for loc, want := range map[int]string{0: "Panel outputs", 3: "Digi channels 9-16", 8: "Custom output 4", 0x21: "Network 2 device 1"} {
		if got := OutputLocationName(loc); got != want {
			t.Errorf("location %d: %q", loc, got)
		}
	}
}

func TestAreaBitmap(t *testing.T) {
	if !bytes.Equal(AreaBitmap(1, 1), []byte{1}) || !bytes.Equal(AreaBitmap(3, 1), []byte{4}) ||
		!bytes.Equal(AreaBitmap(9, 2), []byte{0, 1}) {
		t.Error("wrong bitmaps")
	}
}

func flags(on ...int) AreaFlags {
	b := make([]byte, AreaFlagCount)
	for _, f := range on {
		b[f] = 1
	}
	return AreaFlags{b, 1}
}

func TestAreaFlagsState(t *testing.T) {
	for _, tc := range []struct {
		f    AreaFlags
		area int
		want string
	}{
		{flags(), 1, "disarmed"},
		{flags(FlagExit), 1, "arming"},
		{flags(FlagExit, FlagArmed, FlagFullArmed), 1, "armed_away"}, // Exit lingers
		{flags(FlagPartArming, FlagArmed, FlagPartArmed), 1, "armed_home"},
		{flags(FlagEntry, FlagArmed), 1, "pending"},
		{flags(FlagAlarm, FlagArmed), 1, "triggered"},
		{flags(FlagArmed), 2, "disarmed"}, // area 2's bit isn't set
	} {
		if got := tc.f.State(tc.area); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
	if !flags().Complete() || (AreaFlags{[]byte{0}, 1}).Complete() {
		t.Error("Complete")
	}
	// Captured (area 1 disarmed): Ready, Force Armable, Bell SCB, Detector Reset, LED control.
	live := flags(16, 25, 29, 32, 67)
	if live.State(1) != "disarmed" || !live.Has(FlagReady, 1) || live.AnyArea(FlagArmed, FlagAlarm) {
		t.Error("captured flags")
	}
	if !flags(FlagExit).AnyArea(FlagArmed, FlagExit) {
		t.Error("AnyArea")
	}
}

func TestUserNameNeverReadsTheCode(t *testing.T) {
	data := append(append([]byte("Alex\x00\x00\x00\x00"), 0x12, 0x34), make([]byte, 13)...)
	if got := ParseUserName(data); got != "Alex" {
		t.Errorf("got %q", got)
	}
	if ParseUserName(make([]byte, 23)) != "" || ParseUserName([]byte{NAK}) != "" {
		t.Error("blank or NAK should give no name")
	}
}

func TestDateTime(t *testing.T) {
	loc := time.FixedZone("BST", 3600)
	want := time.Date(2026, 12, 5, 19, 58, 6, 0, loc)
	body := DateTimeBody(want)
	if !bytes.Equal(body, []byte{5, 12, 26, 19, 58, 6}) {
		t.Fatalf("body % x", body)
	}
	got, err := ParseDateTime(append(body, 0xAA), loc)
	if err != nil || !got.Equal(want) {
		t.Errorf("parse: %v %v", got, err)
	}
	if _, err := ParseDateTime([]byte{0, 13, 26, 0, 0, 0}, loc); err == nil {
		t.Error("month 13 should fail")
	}
}

// Every code in the firmware's table (1-138, 204-212) has a name.
func TestLogEventNames(t *testing.T) {
	for code := 1; code <= 138; code++ {
		if strings.HasPrefix(LogEventName(code), "Event ") {
			t.Errorf("%d has no name", code)
		}
	}
	if LogGroupWords[6] != "Armed" || LogGroupWords[21] != "Changed" || LogGroupWords[0] != "" {
		t.Errorf("group words: %v", LogGroupWords)
	}
	for code, want := range map[int]string{113: "Remote Command", 114: "User Added", 115: "User Deleted",
		128: "No ATS Path", 137: "Remote Access Begin", 207: "Remote Part Arm 1", 212: "Timed Part Arm 3", 250: "Event 250"} {
		if got := LogEventName(code); got != want {
			t.Errorf("%d: %q, want %q", code, got, want)
		}
	}
}

// The Elite 640's stored record is 16 bytes: a two-byte parameter and a 64-bit area mask after
// the timestamp (its log routine, 0xC9ABE).
func TestDecodeLogRecord640(t *testing.T) {
	b := []byte{3, 0x42, 0x2C, 0x01, 0x01, 0x10, 0x8C, 0x67, 0x01, 0, 0, 0, 0, 0, 0, 0x80}
	ev := DecodeLogRecord(b)
	if ev.Code != 3 || ev.Group != 2 || ev.Parameter != 300 || uint64(ev.Areas) != 1|1<<63 {
		t.Errorf("%+v", ev)
	}
	if ev.Timestamp != DecodeLogRecord(b[:8]).Timestamp {
		t.Errorf("timestamp %s", ev.Timestamp)
	}
}
