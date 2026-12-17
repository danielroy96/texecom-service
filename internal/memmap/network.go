package memmap

import "math"

// NetworkLive is where the panel keeps its wired network devices' live status: what the keypad's
// Engineer Utils show on View RKP Status (firmware 0xD31CC) and View Exp. Status (0xD2D04), read in
// Ghidra on 2026-12-11. Devices sit in slots 0-15, slot s being network s/8+1, device s%8+1, with
// keypads and expanders numbered apart ("N1,R1" and "N1,E1"). Keypad n is slot n-1, expander n
// slot n-1.
//
// Offsets from Base (live 0x0F00):
//
//	0x00+s keypad fitted (0 = "*NOT FITTED*"; 0x32 on the test panel's)   0x10+s expander fitted
//	0x20+s keypad error count                                       0x30+s expander error count
//	0x42   keypads present (2 bytes, bit s)                         0x44   expanders present
//	0x48   keypad tampers (2 bytes, bit s; the screen's A, else H)  0x4E   expander tampers
//	0x5A+s expander volts (raw; FF = not reported)                  0x6A+s aux input (< 0x80 = low)
//	0xBC   which volts scale each expander uses (2 bytes, bit s)
//	0xBE+s PSU: bit 7 fitted, bits 0-4 the screen's "A12FT"         0xCE+s PSU volts  0xDE+s PSU current
//
// Confirm Devices copies the present masks (0x0F42, 0x0F44) to config (Confirmed): a device
// that's confirmed but not present is the "RKP n,n LOST" / "EXP n,n LOST" fault.
type NetworkLive struct {
	Base            int // live
	KeypadOutputs   int // live, 2 bytes: bit s = keypad slot s's output ("Output=1")
	ExpanderOutputs int // live, a byte per expander: bit n-1 = its output n ("Outputs 1.......")
	Confirmed       int // config, 4 bytes: keypads then expanders, bit s
}

// NetworkSpan is how many bytes from NetworkLive.Base the decoding needs.
const NetworkSpan = 0xEE

type PSUStatus struct {
	Volts     float64 `json:"volts"`
	CurrentMA int     `json:"current_ma"`
	// Flags is the screen's "A12FT" with a dot for each flag that's off. What each letter stands
	// for isn't known yet (perhaps AC, outputs 1 and 2, fuse, tamper).
	Flags string `json:"flags"`
}

type DeviceStatus struct {
	Slot      int  `json:"slot"`
	Network   int  `json:"network"`
	Device    int  `json:"device"`
	Fitted    bool `json:"fitted"`
	Present   bool `json:"present"`
	Confirmed bool `json:"confirmed"`
	// Missing is confirmed but not present: the panel's "LOST" fault.
	Missing bool `json:"missing"`
	Tamper  bool `json:"tamper"`
	Errors  int  `json:"errors"`
	// Keypads: whether the keypad's output is on, as the status screen shows it.
	Output *bool `json:"output,omitempty"`
	// Expanders: the outputs that are on (1-8), the supply voltage (nil when the expander doesn't
	// report one), whether the aux input is low, and the power supply, if it has one.
	Outputs     []int      `json:"outputs"`
	Volts       *float64   `json:"volts,omitempty"`
	AuxInputLow *bool      `json:"aux_input_low,omitempty"`
	PSU         *PSUStatus `json:"psu,omitempty"`
}

func bit16(b []byte, off, s int) bool { return (int(b[off])|int(b[off+1])<<8)&(1<<s) != 0 }

// Volts scales: raw × 5/256 × 4 or raw × 0.019140625 × 4.3 (firmware 0xF37CA, the bit at 0xBC
// choosing), shown to a tenth.
func scaleVolts(raw byte, first bool) float64 {
	v := float64(raw) * 0.019140625 * 4.3
	if first {
		v = float64(raw) * 5 / 256 * 4
	}
	return math.Round(v*10) / 10
}

// DecodeNetwork decodes keypad or expander slot s from the block at NetworkLive.Base (at least
// NetworkSpan bytes), the outputs (2 bytes at KeypadOutputs for keypads, 16 at ExpanderOutputs for
// expanders) and the 4 confirmed bytes.
func DecodeNetwork(expander bool, s int, block, outputs, confirmed []byte) DeviceStatus {
	k := 0
	if expander {
		k = 1
	}
	d := DeviceStatus{Slot: s, Network: s/8 + 1, Device: s%8 + 1,
		Fitted:    block[0x10*k+s] != 0,
		Errors:    int(block[0x20+0x10*k+s]),
		Present:   bit16(block, 0x42+2*k, s),
		Tamper:    bit16(block, 0x48+6*k, s),
		Confirmed: bit16(confirmed, 2*k, s),
	}
	d.Missing = d.Confirmed && !d.Present
	if !expander {
		on := bit16(outputs, 0, s)
		d.Output = &on
		return d
	}
	d.Outputs = []int{}
	for i := range 8 {
		if outputs[s]&(1<<i) != 0 {
			d.Outputs = append(d.Outputs, i+1)
		}
	}
	if raw := block[0x5A+s]; raw != 0xFF {
		v := scaleVolts(raw, bit16(block, 0xBC, s))
		d.Volts = &v
	}
	low := block[0x6A+s] < 0x80
	d.AuxInputLow = &low
	if p := block[0xBE+s]; p&0x80 != 0 {
		flags := []byte("A12FT")
		for i := range flags {
			if p&(1<<i) == 0 {
				flags[i] = '.'
			}
		}
		d.PSU = &PSUStatus{Volts: scaleVolts(block[0xCE+s], true),
			CurrentMA: int(math.Round(float64(block[0xDE+s]) * 5 / 256 * 64.649 * 10)), Flags: string(flags)}
	}
	return d
}
