package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Diagnostics: what the keypad's engineer utilities and Wintex's
// diagnostics show, as far as it's known how to read it.
//
// Live status per network device (fitted, present, missing, tamper, errors, outputs, supply)
// comes from the panel's RAM (memmap.NetworkLive, mapped 2026-12-11); "status_mapped" says
// whether it could be read. Alongside: the power readings, each device's settings, the event log's
// tamper and trouble entries, and zone activity counted from live events.

// Log codes about network devices: expander and keypad tampers and trouble, expander low
// voltage, and the power supply's faults.
var codesDevices = []int{63, 64, 65, 66, 96, 107, 109, 110}

// Log codes about wireless devices: supervision fault, RF low battery, radio jamming.
const (
	codeSupervision = 97
	codeLowBattery  = 99
	codeJamming     = 101
)

func (s *Server) activity() *history.Activity { return s.Activity }

// configItems reads every item of a resource (cached), keyed by number, or nil and the error.
func (s *Server) configItems(ctx context.Context, key string) (map[int]map[string]any, error) {
	return s.itemsAged(ctx, key, CacheAge)
}

// shownItems is configItems for settings that are only shown, never acted on (diagnostics):
// whatever's cached, at once, read again behind when it's old. A "config" event says when.
func (s *Server) shownItems(ctx context.Context, key string) (map[int]map[string]any, error) {
	return s.itemsAged(ctx, key, panelmem.AnyAge)
}

func (s *Server) itemsAged(ctx context.Context, key string, age time.Duration) (map[int]map[string]any, error) {
	m, err := s.memmap()
	if err != nil {
		return nil, err
	}
	res, ok := m.Resource(key)
	if !ok {
		return nil, errors.New("the memory map has no " + key)
	}
	items, info, err := s.readItems(ctx, res, allIndexes(res.Count), age, link.Normal)
	if err != nil {
		return nil, err
	}
	if age == panelmem.AnyAge {
		s.freshness(res, info, age) // queues a check behind an old answer
	}
	out := map[int]map[string]any{}
	for i, item := range items {
		out[res.First+i] = item["values"].(map[string]any)
	}
	return out, nil
}

// errText is an error for the JSON, saying plainly when it's the panel ignoring UDL.
func errText(err error) map[string]any {
	if err == nil {
		return nil
	}
	out := map[string]any{"error": err.Error()}
	var he httpError
	if errors.As(err, &he) {
		out["error"] = he.msg
	}
	if strings.Contains(err.Error(), "ignoring") || strings.Contains(err.Error(), "busy") {
		out["code"] = "udl_busy"
	}
	return out
}

// recentLog is the newest archived system-log entries with these codes (none without data_dir).
func (s *Server) recentLog(codes []int, limit int) []history.Item {
	if s.History == nil {
		return nil
	}
	return s.History.Logs.Find(history.Query{Log: "system", Codes: codes, Limit: limit}).Entries
}

func (s *Server) diagDevices(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	snap := s.panel.Snapshot()
	out := map[string]any{"power": nil, "keypads": []map[string]any{}, "expanders": []map[string]any{},
		"status_mapped": false, "status_error": nil, "network": []memmap.DeviceStatus{}, "config_error": nil, "events": s.recentLog(codesDevices, 20),
		"archive": s.History != nil, "conditions": snap["conditions"]}
	if p, raw, at := s.panel.Power(); p != nil {
		var mains any
		if c, ok := snap["conditions"].(map[string]any); ok {
			mains = c["mains"]
		}
		out["power"] = map[string]any{"panel_voltage": p.PanelVoltage, "battery_voltage": p.BatteryVoltage,
			"panel_current_ma": p.PanelCurrentMA, "battery_current_ma": p.BatteryCurrentMA, "mains": mains,
			"read_at": at.UTC(), "raw": hex.EncodeToString(raw)}
	}
	screens := 0
	status := func(expander bool, n int) any { return nil }
	if m, err := s.memmap(); err == nil {
		screens = len(m.WiredKeypads)
		if decode, err := s.network(ctx, m); err != nil {
			out["status_error"] = errText(err)
		} else if decode != nil {
			out["status_mapped"] = true
			status = func(expander bool, n int) any { return decode(expander, n-1) }
			for _, expander := range []bool{false, true} {
				for slot := range 16 {
					if d := decode(expander, slot); d.Fitted || d.Present || d.Confirmed {
						out["network"] = append(out["network"].([]memmap.DeviceStatus), d)
					}
				}
			}
		}
	}
	keypads, err := s.shownItems(ctx, "keypads")
	if err == nil {
		var expanders map[int]map[string]any
		expanders, err = s.shownItems(ctx, "expanders")
		for n := 1; n <= len(expanders); n++ {
			v := expanders[n]
			out["expanders"] = append(out["expanders"].([]map[string]any), map[string]any{"number": n,
				"name": v["name"], "areas": v["areas"], "aux_input": v["aux_input"], "volume": v["volume"], "status": status(true, n)})
		}
	}
	for n := 1; n <= len(keypads); n++ {
		v := keypads[n]
		name := ""
		if n <= len(s.gw.KeypadNames) {
			name = s.gw.KeypadNames[n-1]
		}
		out["keypads"] = append(out["keypads"].([]map[string]any), map[string]any{"number": n, "name": name,
			"areas": v["areas"], "volume": v["volume"], "options": v["options"],
			"screen": n <= screens, "known": name != "" || n <= screens, "status": status(false, n)})
	}
	out["config_error"] = errText(err)
	writeJSON(w, http.StatusOK, out)
	return nil
}

// network reads the wired devices' live status (memmap.NetworkLive) and returns a decoder for a
// keypad's or expander's slot, or nil when the map has no such table.
func (s *Server) network(ctx context.Context, m *memmap.Map) (func(expander bool, slot int) memmap.DeviceStatus, error) {
	nl := m.Network
	if nl.Base == 0 {
		return nil, nil
	}
	block, err := s.mem.ReadRaw(ctx, link.Normal, udl.Live, nl.Base, memmap.NetworkSpan)
	if err != nil {
		return nil, err
	}
	// The keypads' and expanders' output bytes, in one read when they're close (8 bytes apart on
	// the Elite 64): a request costs about 70 ms more than a byte.
	lo, hi := min(nl.KeypadOutputs, nl.ExpanderOutputs), max(nl.KeypadOutputs+2, nl.ExpanderOutputs+16)
	var kout, eout []byte
	if hi-lo <= panelmem.Gap+18 {
		outs, err := s.mem.ReadRaw(ctx, link.Normal, udl.Live, lo, hi-lo)
		if err != nil {
			return nil, err
		}
		kout, eout = outs[nl.KeypadOutputs-lo:][:2], outs[nl.ExpanderOutputs-lo:][:16]
	} else {
		if kout, err = s.mem.ReadRaw(ctx, link.Normal, udl.Live, nl.KeypadOutputs, 2); err != nil {
			return nil, err
		}
		if eout, err = s.mem.ReadRaw(ctx, link.Normal, udl.Live, nl.ExpanderOutputs, 16); err != nil {
			return nil, err
		}
	}
	// Which devices have been confirmed: config, so cached like any setting.
	conf, err := s.mem.Read(ctx, link.Normal, nl.Confirmed, 4, CacheAge)
	if err != nil {
		return nil, err
	}
	return func(expander bool, slot int) memmap.DeviceStatus {
		outs := kout
		if expander {
			outs = eout
		}
		return memmap.DecodeNetwork(expander, slot, block, outs, conf)
	}, nil
}

// lastByZone is the newest archived entry per zone (the entry's parameter) among these codes.
func (s *Server) lastByZone(codes []int) map[int]history.Item {
	out := map[int]history.Item{}
	for _, e := range s.recentLog(codes, 2000) {
		if _, seen := out[e.Parameter]; !seen {
			out[e.Parameter] = e
		}
	}
	return out
}

// zoneAlarmCodes are the log codes of alarms by zone type (their parameter is the zone).
var zoneAlarmCodes = func() []int {
	var out []int
	for c := 1; c <= 21; c++ {
		out = append(out, c)
	}
	return append(out, 67, 68) // fire zone tamper, zone tamper
}()

func timeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

func (s *Server) diagZones(w http.ResponseWriter, r *http.Request) error {
	details, states := s.panel.Zones()
	var since any
	counts := map[int]history.ZoneActivity{}
	persisted := false
	if a := s.activity(); a != nil {
		t, c := a.Get()
		since, counts, persisted = t, c, a.Persisted()
	}
	cfg, cfgErr := s.shownItems(r.Context(), "zones")
	alarms := s.lastByZone(zoneAlarmCodes)
	zones := []map[string]any{}
	numbers := slices.Sorted(func(yield func(int) bool) {
		for z := range details {
			if !yield(z) {
				return
			}
		}
	})
	for _, z := range numbers {
		d := details[z]
		zone := map[string]any{"zone": z, "name": d.Name, "type": d.Type, "type_name": connect.ZoneTypes[d.Type],
			"areas": d.Areas, "wireless": nil, "condition": nil, "active": nil, "activations": nil,
			"last_active": nil, "last_tamper": nil, "last_alarm": nil}
		if st, ok := states[z]; ok {
			zone["active"] = st.Active()
			for k, v := range st.Attributes() {
				zone[k] = v
			}
		}
		if v, ok := cfg[z]; ok {
			zone["wireless"] = v["wireless"]
		}
		if s.activity() != nil {
			c := counts[z]
			zone["activations"], zone["last_active"], zone["last_tamper"] = c.Count, timeOrNil(c.LastActive), timeOrNil(c.LastTamper)
		}
		if e, ok := alarms[z]; ok {
			zone["last_alarm"] = e
		}
		zones = append(zones, zone)
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": since, "persisted": persisted, "counting": s.activity() != nil,
		"archive": s.History != nil, "zones": zones, "config_error": errText(cfgErr)})
	return nil
}

// faultActive reports whether a fault is current: from the archive, whether the zone's newest
// entry for the code starts the condition; without it, whether the service's conditions name it.
func (s *Server) faultActive(entries map[int]history.Item, zone int, label string, names []string, conditions []string) any {
	if s.History != nil {
		e, ok := entries[zone]
		return ok && connect.GroupsStarting[e.Group]
	}
	for _, c := range conditions {
		for _, n := range names {
			if n != "" && c == label+": "+n {
				return true
			}
		}
	}
	return false
}

func (s *Server) diagWireless(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	m0, _ := s.memmap()
	snap := s.panel.Snapshot()
	var conditions []string
	if c, ok := snap["conditions"].(map[string]any); ok {
		conditions, _ = c["faults"].([]string)
	}
	out := map[string]any{"devices": []map[string]any{}, "zones": []map[string]any{}, "signal_mapped": m0 != nil && m0.Ricochet.Devices.Stride > 0,
		"live_error": nil, "receivers": []map[string]any{}, "since": nil, // when each zone's activations were first counted
		"archive": s.History != nil, "config_error": nil, "jamming": nil,
		"jamming_events": s.recentLog([]int{codeJamming}, 5)}
	if j := s.recentLog([]int{codeJamming}, 1); len(j) > 0 {
		out["jamming"] = connect.GroupsStarting[j[0].Group]
	} else if s.History != nil {
		out["jamming"] = false
	}

	m, err := s.memmap()
	if err != nil {
		return err
	}
	devices, err := s.shownItems(ctx, "wireless")
	temperature := map[int]*int{} // by zone
	if err == nil {
		var raw []byte
		tbl := m.WirelessDiagnostics
		if tbl.Stride > 0 {
			raw, err = s.mem.Read(ctx, link.Normal, tbl.Base, tbl.Stride*len(devices), 30*time.Second)
		}
		for n := 1; n <= len(devices); n++ {
			if !memmap.WirelessLearned(devices[n]) {
				continue
			}
			d := map[string]any{"number": n, "zone": n + 8, "device_id": devices[n]["device_id"], "raw": nil, "signal": nil, "battery": nil}
			if tbl.Stride > 0 && len(raw) >= tbl.Stride*n {
				report := raw[tbl.Stride*(n-1) : tbl.Stride*n]
				d["raw"] = hex.EncodeToString(report)
				d["raw_address"] = tbl.Base + tbl.Stride*(n-1)
				temperature[n+8] = memmap.ReportTemperature(report)
			}
			out["devices"] = append(out["devices"].([]map[string]any), d)
		}
	}
	zones, zerr := s.shownItems(ctx, "zones")
	if err == nil {
		err = zerr
	}
	out["config_error"] = errText(err)

	details, states := s.panel.Zones()
	var counts map[int]history.ZoneActivity
	if a := s.activity(); a != nil {
		out["since"], counts = a.Get()
	}
	supervision, battery := s.lastByZone([]int{codeSupervision}), s.lastByZone([]int{codeLowBattery})
	var wirelessZones []int
	for z := 1; z <= len(zones); z++ {
		if wl, _ := zones[z]["wireless"].(bool); wl && z > 8 { // the first eight are always wired
			wirelessZones = append(wirelessZones, z)
		}
	}
	blocks, receivers, lerr := s.receivers(ctx, m)
	var radio map[int]memmap.RicochetStatus
	if lerr == nil {
		radio, lerr = s.ricochet(ctx, m, wirelessZones, blocks)
	}
	out["live_error"] = errText(lerr)
	if len(receivers) > 0 {
		expanders, _ := s.shownItems(ctx, "expanders") // only for their names
		list := []map[string]any{}
		for _, rc := range receivers {
			name, _ := expanders[rc.Expander]["name"].(string)
			list = append(list, map[string]any{"name": name, "expander": rc.Expander, "first_zone": rc.FirstZone, "last_zone": rc.LastZone,
				"version": rc.Version, "network": rc.Network, "frequency_mhz": rc.FrequencyMHz,
				"tamper": rc.Tamper, "jamming": rc.Jamming, "network_clash": rc.NetworkClash})
		}
		out["receivers"] = list
	}
	for z := 1; z <= len(zones); z++ {
		v := zones[z]
		if wl, _ := v["wireless"].(bool); !wl {
			continue
		}
		d := details[z]
		name, _ := v["name"].(string)
		names := []string{name, d.Name, s.zoneLabel(z)}
		zone := map[string]any{"zone": z, "name": name, "device_mode": v["device_mode"], "type_name": connect.ZoneTypes[d.Type],
			"condition": nil, "last_active": nil, "activations": nil, "signal": nil,
			"supervision_fault": s.faultActive(supervision, z, "Supervision Fault", names, conditions),
			"low_battery":       s.faultActive(battery, z, "RF Device Low Battery", names, conditions),
			"last_supervision":  nil, "last_low_battery": nil, "temperature_c": temperature[z]}
		if st, ok := states[z]; ok {
			zone["condition"] = st.Condition()
		}
		zone["radio"] = nil
		if st, ok := radio[z]; ok {
			zone["radio"] = st
			if len(st.Signal) > 0 {
				zone["signal"] = slices.Min(st.Signal) // the weakest hop
			}
		}
		if counts != nil {
			c := counts[z]
			zone["last_active"], zone["activations"] = timeOrNil(c.LastActive), c.Count
		}
		if e, ok := supervision[z]; ok {
			zone["last_supervision"] = e
		}
		if e, ok := battery[z]; ok {
			zone["last_low_battery"] = e
		}
		out["zones"] = append(out["zones"].([]map[string]any), zone)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// zoneLabel is the zone's name as the service's conditions use it (config.yml's name wins).
func (s *Server) zoneLabel(z int) string {
	if s.ZoneNames != nil {
		return s.ZoneNames[z]
	}
	return ""
}

// receivers reads which receiver has each eight wireless zones, and those receivers' records.
func (s *Server) receivers(ctx context.Context, m *memmap.Map) (blocks []byte, out []memmap.RicochetReceiver, err error) {
	rl := m.Ricochet
	if rl.Receivers == 0 {
		return nil, nil, nil
	}
	if blocks, err = s.mem.ReadRaw(ctx, link.Normal, udl.Live, rl.Receivers, memmap.ReceiverBlocks); err != nil {
		return nil, nil, err
	}
	var used []int
	for _, b := range blocks {
		if b < 16 && !slices.Contains(used, int(b)) { // the panel has room for 16
			used = append(used, int(b))
		}
	}
	t := rl.ReceiverRecords
	if t.Stride == 0 || len(used) == 0 {
		return blocks, nil, nil
	}
	recs, err := s.mem.ReadRaw(ctx, link.Normal, udl.Live, t.Base, t.Stride*(slices.Max(used)+1))
	if err != nil {
		return blocks, nil, err
	}
	for _, i := range used {
		if r, ok := memmap.DecodeReceiver(recs[t.Stride*i : t.Stride*(i+1)]); ok {
			out = append(out, r)
		}
	}
	return blocks, out, nil
}

// ricochet reads the live state of the wireless devices on zones (memmap.RicochetLive): their
// records, then the span of message slots they name.
func (s *Server) ricochet(ctx context.Context, m *memmap.Map, zones []int, receivers []byte) (map[int]memmap.RicochetStatus, error) {
	rl := m.Ricochet
	if rl.Devices.Stride == 0 || len(zones) == 0 {
		return nil, nil
	}
	last := slices.Max(zones) - 9
	recs, err := s.mem.ReadRaw(ctx, link.Normal, udl.Live, rl.Devices.Base, rl.Devices.Stride*(last+1))
	if err != nil {
		return nil, err
	}
	rec := func(z int) []byte { d := z - 9; return recs[rl.Devices.Stride*d : rl.Devices.Stride*(d+1)] }
	lo, hi := rl.Slots, -1
	for _, z := range zones {
		if z < 9 {
			continue
		}
		if k := memmap.RicochetSlot(rec(z)); k >= 0 && k < rl.Slots {
			lo, hi = min(lo, k), max(hi, k)
		}
	}
	var msgs []byte
	if hi >= 0 {
		if msgs, err = s.mem.ReadRaw(ctx, link.Normal, udl.Live, rl.Messages.Base+rl.Messages.Stride*lo, rl.Messages.Stride*(hi-lo+1)); err != nil {
			return nil, err
		}
	}
	out := map[int]memmap.RicochetStatus{}
	for _, z := range zones {
		if z < 9 {
			continue
		}
		var msg []byte
		if k := memmap.RicochetSlot(rec(z)); k >= lo && k <= hi {
			msg = msgs[rl.Messages.Stride*(k-lo) : rl.Messages.Stride*(k-lo+1)]
		}
		if st, ok := memmap.DecodeRicochet(z-9, memmap.ReceiverFirstZone(receivers, z-9), rec(z), msg); ok {
			out[z] = st
		}
	}
	return out, nil
}
