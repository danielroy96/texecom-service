package memmap

import (
	"encoding/binary"
	"fmt"
	"slices"
)

// Ricochet live state, decoded from the V6.06 firmware's Ricochet diagnostics screen (0x0E1C18)
// and checked against the test panel's four devices on 2026-12-09 (docs/memory-map.md, Wireless).

// RicochetLive is where live memory holds each wireless device's state. Both tables are indexed
// by zone - 9. The addresses are as UDL's live reads return them: 2 bytes above the firmware's
// RAM addresses (0x2222 and 0x261A) for these tables.
type RicochetLive struct {
	Devices  Table // 7 bytes a device
	Messages Table // 11 bytes a slot; a device's record names its slot
	Slots    int   // message slots
	// Receivers holds, for each eight wireless zones from zone 9, which receiver has them (FF =
	// none). Devices are numbered within their receiver. 0: not known.
	Receivers int
	// ReceiverRecords is what the panel knows about each receiver, by the index Receivers gives.
	ReceiverRecords Table
}

// ReceiverBlocks is how many bytes RicochetLive.Receivers has: eight wireless zones each.
const ReceiverBlocks = 8

// ReceiverFirstZone is the zone of device 1 on the receiver that has this device (zone - 9),
// from RicochetLive.Receivers, or 0 if no receiver has it. The keypad's Ricochet diagnostics
// turn a repeater's number into a zone this way (firmware 0x0E15E6): number + 8 for each block
// before the receiver's first + 8.
func ReceiverFirstZone(receivers []byte, device int) int {
	b := device / 8
	if device < 0 || b >= len(receivers) || receivers[b] == 0xFF {
		return 0
	}
	return slices.Index(receivers, receivers[b])*8 + 9
}

// RicochetStatus is one device's live state.
type RicochetStatus struct {
	Type       int    `json:"type"`
	TypeName   string `json:"type_name"`
	Model      string `json:"model"`       // Texecom's name for the device type's whole byte, or ""
	Alarm      bool   `json:"alarm"`       // any of the three alarm input flags (AAA), or a sensor below
	Tamper     bool   `json:"tamper"`      // either tamper flag (TT)
	LowBattery bool   `json:"low_battery"` // any of its batteries is low (the P flag, on most devices)
	Fault      bool   `json:"fault"`       // a fault in the device itself (the D flag, on most devices)
	// Mode is how the device says it's running: "asleep", "awake" or "auto"; "" when it hasn't said,
	// and for a model that reports its outputs there instead. WalkTest: it's in walk test.
	Mode     string `json:"mode"`
	WalkTest bool   `json:"walk_test"`
	// Updating: the panel wants it in another mode, and it hasn't confirmed that yet.
	Updating bool   `json:"updating"`
	Flags    uint16 `json:"flags"` // all 16 status flags, as the keypad shows them
	// Sensors is what the device can detect, and whether each was detecting at its last message; a
	// multi-sensor device has several. Nil for a model that isn't in ricochetModels, or has none.
	Sensors []RicochetSensor `json:"sensors"`
	// Conditions is what this model can report about its own state, other than tamper.
	Conditions []RicochetCondition `json:"conditions"`
	// LastMessageSeconds is how long ago the device last sent anything, to 15 s; nil if it hasn't
	// since the panel started. OverAnHour: the panel stopped counting.
	LastMessageSeconds *int `json:"last_message_seconds"`
	OverAnHour         bool `json:"over_an_hour"`
	// Signal is each hop's signal in percent as the keypad shows it, the last into the receiver;
	// Repeaters, how many devices relayed the last message. Nil without a message on record.
	Signal    []int `json:"signal"`
	Repeaters *int  `json:"repeaters"`
	// Via is the zones of those repeaters, in order. InRange is the zones of the other devices in
	// range of this one, which could relay for it if its own path fails (Ricochet Monitor's
	// "signal security"); nil if the receiver hasn't reported it.
	Via     []int `json:"via"`
	InRange []int `json:"in_range"`
}

// RicochetSensor is one of the things a device detects.
type RicochetSensor struct {
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

// RicochetCondition is one thing a device can report about its own state.
type RicochetCondition struct {
	Key    string `json:"key"` // battery, fault, dirty, masked, ... (the ricochetCond values)
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

// RicochetReceiver is what the panel knows about a Ricochet receiver.
type RicochetReceiver struct {
	Expander  int    `json:"expander"`   // the receiver is this expander (item number, from 1)
	FirstZone int    `json:"first_zone"` // the zones it has
	LastZone  int    `json:"last_zone"`
	Version   string `json:"version"` // its firmware, "" until it has said
	Network   int    `json:"network"` // the radio network number: receivers in range of each other need different ones
	// FrequencyMHz is the band it uses, or nil if the panel's value isn't one we know.
	FrequencyMHz *int `json:"frequency_mhz"`
	Tamper       bool `json:"tamper"`
	Jamming      bool `json:"jamming"`
	// NetworkClash: another receiver on this panel has the same network number and band.
	NetworkClash bool `json:"network_clash"`
}

// ReceiverRecordSize is how long each of RicochetLive.ReceiverRecords is.
const ReceiverRecordSize = 0x23

// DecodeReceiver decodes a receiver's record. ok is false when there's no receiver there.
//
// The firmware's reply to Texecom's Ricochet Monitor (0x0E2B7E) names most of it: it sends bytes
// 0x1E-0x20 as the version, the low six bits of byte 4 as the network number and the top two as
// the band. Byte 5 bit 7 logs Expander Tamper and bit 1 Radio Jamming (0x0DD9A8).
func DecodeReceiver(rec []byte) (r RicochetReceiver, ok bool) {
	if len(rec) < ReceiverRecordSize || rec[1] == 0 || rec[2] == 0 {
		return r, false
	}
	r.Expander = int(rec[0]) + 1
	r.FirstZone = int(rec[0])*8 + 9
	r.LastZone = r.FirstZone + int(rec[2]) - 1
	if v := rec[0x1E:0x21]; v[0]|v[1]|v[2] != 0 {
		r.Version = fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
	}
	r.Network = int(rec[4] & 0x3F)
	if bands := []int{868, 433, 866}; int(rec[4]>>6) < len(bands) { // Ricochet Monitor's order
		r.FrequencyMHz = &bands[rec[4]>>6]
	}
	r.Tamper, r.Jamming = rec[5]&0x80 != 0, rec[5]&0x02 != 0
	r.NetworkClash = rec[6]&0x01 != 0
	return r, true
}

// RicochetSlot returns the message slot a device's record names, or -1.
func RicochetSlot(rec []byte) int {
	if len(rec) < 7 || rec[0] == 0xFF || rec[6] == 0xFF {
		return -1
	}
	return int(rec[6])
}

// DecodeRicochet decodes a device's 7-byte record and its 11-byte message record (msg may be nil).
// device is zone - 9; first is the zone of its receiver's device 1 (ReceiverFirstZone), or 0 if
// not known, which leaves out Via and InRange. ok is false when no device is learned there.
func DecodeRicochet(device, first int, rec, msg []byte) (st RicochetStatus, ok bool) {
	if len(rec) < 7 || rec[0] == 0xFF {
		return st, false
	}
	st.Type = int(rec[0] >> 4)
	for _, o := range ricochetTypes() {
		if o.Value == st.Type {
			st.TypeName = o.Label
		}
	}
	model := ricochetModels[rec[0]]
	st.Model = model.name
	st.Flags = uint16(rec[3])<<8 | uint16(rec[4])
	st.Alarm = rec[3]&0x07 != 0
	st.Tamper = rec[4]&0x03 != 0
	for bit, label := range model.sensors {
		if label != "" {
			on := rec[3]&(1<<bit) != 0
			st.Sensors = append(st.Sensors, RicochetSensor{label, on})
			st.Alarm = st.Alarm || on && label != "Test"
		}
	}
	// The mode it last reported, then the one the panel expects (0: none), a nibble each. The panel
	// resends its settings while they differ (firmware 0x0DCEBE).
	reported, expected := rec[1]&0x0F, rec[1]>>4
	st.Updating = expected != 0 && expected != reported
	if !ricochetOwnModes(rec[0]) {
		st.Mode = [4]string{"", "asleep", "awake", "auto"}[reported&0x03]
		st.WalkTest = reported&0x08 != 0
	}
	status := model.status
	if status == nil {
		status = usualStatus
	}
	st.Conditions = []RicochetCondition{}
	for bit, c := range status {
		if c == "" {
			continue
		}
		on := rec[4]&(1<<bit) != 0
		st.Conditions = append(st.Conditions, RicochetCondition{string(c), ricochetCondLabels[c], on})
		switch c {
		case condBattery, condSensorBattery, condModuleBattery:
			st.LowBattery = st.LowBattery || on
		case condFault:
			st.Fault = st.Fault || on
		}
	}
	switch age := rec[5]; {
	case age == 0xFF:
	case age >= 0xF0:
		st.OverAnHour = true
	default:
		s := int(age) * 15
		st.LastMessageSeconds = &s
	}
	if len(msg) >= 7 {
		word := int(msg[0]) | int(msg[1])<<8
		if word&0x1FF == device && word&0x200 != 0 {
			n := 0
			for i := range 3 {
				if i < 2 && msg[2+i] == 0 {
					continue
				}
				if i < 2 {
					n++
					if first > 0 {
						st.Via = append(st.Via, first+int(msg[2+i])-1)
					}
				}
				st.Signal = append(st.Signal, SignalPercent(msg[4+i]))
			}
			st.Repeaters = &n
		}
		if len(msg) >= 11 && word&0x1FF == device && word&0x400 != 0 && first > 0 {
			st.InRange = []int{}
			for others, n := binary.LittleEndian.Uint32(msg[7:]), 0; n < 32; n++ {
				if z := first + n; others&(1<<n) != 0 && z != device+9 {
					st.InRange = append(st.InRange, z)
				}
			}
		}
	}
	return st, true
}

// SignalPercent is the keypad's conversion of a hop's signal byte (constants at 0x0A0754).
func SignalPercent(b byte) int {
	return min(max((int(int8(b))+62)*100/90, 0), 100)
}

// WirelessLearned reports whether a "wireless" item has a device learned. The device type says so:
// deleting a device at the keypad sets it to FF (firmware 0x0DE95C) and was not seen to clear the ID.
func WirelessLearned(values map[string]any) bool {
	if id, _ := values["device_id"].(string); id == "" {
		return false
	}
	t, mapped := values["device_type"]
	return !mapped || t != nil
}

// WirelessZones are the zones set as wireless that have a device learned, from config memory.
func (m *Map) WirelessZones(mem []byte) []int {
	read := func(res Resource, i int, key string) any {
		for _, f := range res.Fields {
			if f.Key == key && f.Stored() && f.Addr(i)+f.Size <= len(mem) {
				return f.Decode(mem[f.Addr(i) : f.Addr(i)+f.Size])
			}
		}
		return nil
	}
	zones, _ := m.Resource("zones")
	devices, _ := m.Resource("wireless")
	var out []int
	for i := range zones.Count {
		if on, _ := read(zones, i, "wireless").(bool); !on {
			continue
		}
		d := i - 8 // device 1 is zone 9
		if d >= 0 && d < devices.Count && WirelessLearned(map[string]any{
			"device_id": read(devices, d, "device_id"), "device_type": read(devices, d, "device_type")}) {
			out = append(out, zones.First+i)
		}
	}
	return out
}

// ReportTemperature is the temperature in °C from the receiver's report about a device
// (Map.WirelessDiagnostics: a count, then that many bytes), or nil if it has none.
//
// Inferred, from the test panel's four devices: the first byte read 20 to 24 on 2026-12-03 and
// 19 to 23 on 2026-12-21, all of them the same or lower together. The panel only stores the
// report, so nothing in its firmware confirms it (docs/memory-map.md). The second byte (0xA0 to
// 0xA7) may be the battery, but nothing found gives its scale (Texecom's own Ricochet Monitor only
// has low or OK), so it isn't decoded.
func ReportTemperature(report []byte) *int {
	if len(report) < 2 || report[0] == 0 {
		return nil
	}
	t := int(int8(report[1]))
	if t < -40 || t > 85 { // no detector works outside this: it's something else
		return nil
	}
	return &t
}

// ricochetCond is a state a status bit reports.
type ricochetCond string

const (
	condBattery       ricochetCond = "battery"
	condSensorBattery ricochetCond = "sensor_battery"
	condModuleBattery ricochetCond = "module_battery"
	condPower         ricochetCond = "power"
	condFault         ricochetCond = "fault"
	condDirty         ricochetCond = "dirty"
	condMasked        ricochetCond = "masked"
	condDisqualified  ricochetCond = "disqualified" // Optex's DQ: fog, rain or snow has made the beam too weak to trust
	condLowFluid      ricochetCond = "low_fluid"
)

var ricochetCondLabels = map[ricochetCond]string{
	condBattery:       "Low battery",
	condSensorBattery: "Low sensor battery",
	condModuleBattery: "Low radio module battery",
	condPower:         "Power fault",
	condFault:         "Device fault",
	condDirty:         "Dirty",
	condMasked:        "Masked",
	condDisqualified:  "Poor visibility (DQ)",
	condLowFluid:      "Low fluid",
}

// The status bits (byte 4 of the live record) by bit; bits 0 and 1 are the tampers.
var (
	usualStatus = []ricochetCond{3: condFault, 4: condBattery}
	batteryOnly = []ricochetCond{4: condBattery}
)

// ricochetModel is a device type: its name, what each bit of the live record's byte 3 detects, and
// what each bit of byte 4 reports (nil: usualStatus).
type ricochetModel struct {
	name    string
	sensors []string
	status  []ricochetCond
}

// ricochetOwnModes says whether a device type's mode bits aren't how it's running: Ricochet
// Monitor's list gives them as its outputs (a siren, a relay), or gives the model none.
func ricochetOwnModes(t byte) bool {
	switch t {
	case 0x00, 0x08, 0x40, 0x42, 0x44, 0x45, 0x50, 0x51, 0x52, 0x60, 0x61, 0x62, 0x80, 0x83, 0xD1, 0xD2:
		return true
	}
	return t >= 0xE0
}

// ricochetModels are the device types by their whole byte, from the list in Texecom's Ricochet
// Monitor 2.20. It gets both status bytes from the panel, which copies them from the live record
// as they are (firmware 0x0E2496), so its bits are the record's. Checked on the test panel: 21 is
// its contact and 12 its PIRs, by their labels. The other models' bits are the list's word only.
// The shock and contact models take two zones, with a type for each.
var ricochetModels = map[byte]ricochetModel{
	0x10: {"Premier Elite XT-W", []string{"Movement"}, nil},
	0x11: {"Premier Elite QD-W", []string{"Movement"}, nil},
	0x12: {"Capture P15-W or Q20-W", []string{"Movement"}, nil},
	0x13: {"Capture CQ-W", []string{"Movement"}, nil},
	0x14: {"Premier Compact XT-W", []string{"Movement"}, nil},
	0x15: {"Premier Compact QD-W", []string{"Movement"}, nil},
	0x16: {"Premier Compact PW-W", []string{"Movement"}, nil},
	0x17: {"Premier 360-W", []string{"Movement"}, nil},
	0x18: {"Premier Elite DT-W", []string{"Movement"}, nil},
	0x19: {"Capture D20-W", []string{"Movement"}, nil},
	0x1A: {"Optex RXC-ST-W", []string{"Movement"}, batteryOnly},
	0x1B: {"Capture CD-W", []string{"Movement"}, nil},
	0x20: {"Premier Elite Impaq Contact-W", []string{"Magnet contact", "Input 1", "Input 2"}, nil},
	0x21: {"Premier Elite Micro Contact-W", []string{"Contact"}, nil},
	0x2E: {"Micro Shock & Contact (contact)", []string{"Contact"}, nil},
	0x2F: {"Micro Shock & Contact (shock)", []string{4: "Shock"}, nil},
	0x30: {"Premier Elite Impaq Plus-W", []string{"Magnet contact", "Shock"}, nil},
	0x31: {"Premier Elite Glassbreak-W", []string{"Glass break"}, nil},
	0x32: {"Premier Elite Micro Shock-W", []string{"Shock"}, nil},
	0x3E: {"Impaq SC-W (first zone)", []string{"Contact", "T1", 7: "Shock"}, nil},
	0x3F: {"Impaq SC-W (second zone)", []string{6: "T2", 7: "Shock"}, nil},
	0x40: {"OH Fire-W", []string{"Smoke", "Heat", "Freeze", "Test"}, []ricochetCond{2: condDirty, 3: condFault, 4: condBattery}},
	0x42: {"Exodus AC Module-W", []string{"Fire"}, []ricochetCond{2: condPower, 3: condFault, 4: condBattery}},
	0x44: {"CO-W", []string{"Carbon monoxide"}, nil},
	0x45: {"LPG-W", []string{"Gas"}, []ricochetCond{3: condFault}},
	0x50: {"Premier Elite Odyssey-W", nil, nil},
	0x51: {"Premier Elite Odyssey 5CI-W", nil, nil},
	0x52: {"Protect Fog", []string{"Fog active"}, []ricochetCond{3: condFault, 4: condLowFluid}},
	0x60: {"Premier Elite PA DP-W", []string{"Panic"}, batteryOnly},
	0x61: {"Premier Elite Micro PA-W", []string{"Panic"}, nil},
	0x62: {"PA Portable", []string{"Alarm", "Second alert", "Man down"}, []ricochetCond{}},
	0x80: {"Plug-W", nil, []ricochetCond{}},
	0x90: {"Premier Elite External TD-W", []string{"Alarm"}, nil},
	0x91: {"GJD Detect-W", []string{"Alarm"}, batteryOnly},
	0x92: {"Optex BX-W", []string{"Movement"}, nil},
	0x93: {"Optex HX-W", []string{"Movement"}, []ricochetCond{2: condMasked, 3: condFault, 4: condBattery}},
	0x94: {"Optex FTN-W", []string{"Movement"}, nil},
	0x95: {"Optex VXI-W", []string{"Movement"}, nil},
	0x96: {"Optex SIP-W", []string{"Movement"}, nil},
	0xA0: {"Optex SL-QFR-RX-W", []string{"Beam"}, []ricochetCond{2: condDisqualified, 3: condSensorBattery, 4: condModuleBattery}},
	0xA1: {"Optex SL-QFR-TX-W", nil, []ricochetCond{3: condSensorBattery, 4: condModuleBattery}},
	0xA2: {"Optex AX-TFR-RX-W", []string{"Beam"}, []ricochetCond{2: condDisqualified, 3: condSensorBattery, 4: condModuleBattery}},
	0xA3: {"Optex AX-TFR-TX-W", nil, []ricochetCond{3: condSensorBattery, 4: condModuleBattery}},
	0xA4: {"Optex SL-TNR-W", []string{"Beam"}, []ricochetCond{3: condSensorBattery, 4: condModuleBattery}},
	0xD1: {"IO Module-W", []string{"Input 0", "Input 1", "Input 2"}, nil},
	0xD2: {"Relay-W", nil, []ricochetCond{}},
}
