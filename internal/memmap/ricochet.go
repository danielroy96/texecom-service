package memmap

// Ricochet live state, decoded from the V6.06 firmware's Ricochet diagnostics screen (0x0E1C18)
// and checked against the test panel's four devices on 2026-12-09 (docs/memory-map.md, Wireless).

// RicochetLive is where live memory holds each wireless device's state. Both tables are indexed
// by zone - 9. The addresses are as UDL's live reads return them: 2 bytes above the firmware's
// RAM addresses (0x2222 and 0x261A) for these tables.
type RicochetLive struct {
	Devices  Table // 7 bytes a device
	Messages Table // 11 bytes a slot; a device's record names its slot
	Slots    int   // message slots
}

// RicochetStatus is one device's live state.
type RicochetStatus struct {
	Type       int    `json:"type"`
	TypeName   string `json:"type_name"`
	Alarm      bool   `json:"alarm"`       // any of the three alarm input flags (AAA)
	Tamper     bool   `json:"tamper"`      // either tamper flag (TT)
	LowBattery bool   `json:"low_battery"` // the P flag, which the keyfob screen shows as "Low Bat"
	Flags      uint16 `json:"flags"`       // all 16 status flags, as the keypad shows them
	// LastMessageSeconds is how long ago the device last sent anything, to 15 s; nil if it hasn't
	// since the panel started. OverAnHour: the panel stopped counting.
	LastMessageSeconds *int `json:"last_message_seconds"`
	OverAnHour         bool `json:"over_an_hour"`
	// Signal is each hop's signal in percent as the keypad shows it, the last into the receiver;
	// Repeaters, how many devices relayed the last message. Nil without a message on record.
	Signal    []int `json:"signal"`
	Repeaters *int  `json:"repeaters"`
}

// RicochetSlot returns the message slot a device's record names, or -1.
func RicochetSlot(rec []byte) int {
	if len(rec) < 7 || rec[0] == 0xFF || rec[6] == 0xFF {
		return -1
	}
	return int(rec[6])
}

// DecodeRicochet decodes a device's 7-byte record and its 11-byte message record (msg may be nil).
// device is zone - 9. ok is false when no device is learned there.
func DecodeRicochet(device int, rec, msg []byte) (st RicochetStatus, ok bool) {
	if len(rec) < 7 || rec[0] == 0xFF {
		return st, false
	}
	st.Type = int(rec[0] >> 4)
	for _, o := range ricochetTypes() {
		if o.Value == st.Type {
			st.TypeName = o.Label
		}
	}
	st.Flags = uint16(rec[3])<<8 | uint16(rec[4])
	st.Alarm = rec[3]&0x07 != 0
	st.Tamper = rec[4]&0x03 != 0
	st.LowBattery = rec[4]&0x10 != 0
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
				}
				st.Signal = append(st.Signal, SignalPercent(msg[4+i]))
			}
			st.Repeaters = &n
		}
	}
	return st, true
}

// SignalPercent is the keypad's conversion of a hop's signal byte (constants at 0x0A0754).
func SignalPercent(b byte) int {
	return min(max((int(int8(b))+62)*100/90, 0), 100)
}
