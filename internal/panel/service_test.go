package panel

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/codeguard"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

const wait = 5 * time.Second

func testTiming() Timing {
	t := DefaultTiming()
	t.Idle, t.Power, t.Settle = 100*time.Millisecond, 100*time.Millisecond, 0
	t.ReconnectMax = 200 * time.Millisecond
	t.FlagsAfterEvent = 200 * time.Millisecond
	t.Link = link.Options{CmdTimeout: 500 * time.Millisecond, UDLTimeout: 500 * time.Millisecond}
	return t
}

type rig struct {
	panel  *fakepanel.Panel
	svc    *Service
	broker *testutil.Broker
}

func start(t *testing.T, timing Timing) *rig {
	t.Helper()
	return startOn(t, timing, fakepanel.New("udl123"), "")
}

// startOn runs a service on panel p, keeping its data in dataDir ("" for none).
func startOn(t *testing.T, timing Timing, p *fakepanel.Panel, dataDir string) *rig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	addr := ln.Addr().(*net.TCPAddr)
	cfg, err := config.Parse([]byte(`
bridge: {host: 127.0.0.1, port: ` + strconv.Itoa(addr.Port) + `}
mqtt: {host: unused, username: t, topic: texecom}
data_dir: "` + dataDir + `"
areas:
  - {number: 1, entity_id: alarm_control_panel.house_alarm}
zones:
  9: {name: Front door, device_class: door, entity_id: binary_sensor.alarm_front_door}
`))
	if err != nil {
		t.Fatal(err)
	}
	b := testutil.NewBroker()
	s := New(cfg, config.Secrets{UDLPassword: "udl123", MQTTPassword: "x", AlarmCode: "4321"}, b, timing)
	ctx, cancel := context.WithCancel(context.Background())
	go s.Run(ctx)
	t.Cleanup(func() { cancel(); ln.Close() })
	return &rig{p, s, b}
}

func (r *rig) online(t *testing.T) {
	t.Helper()
	testutil.Eventually(t, wait, "online", func() bool { v, _ := r.broker.Get("texecom/status"); return v == "online" })
}

func (r *rig) is(topic, want string) func() bool {
	return func() bool { v, _ := r.broker.Get(topic); return v == want }
}

func logMsg(code, group, param byte) []byte {
	t := uint32(26)<<26 | 3<<21 | 1<<16 | 12<<12
	return append([]byte{connect.MsgLog, code, group, param, 1}, binary.LittleEndian.AppendUint32(nil, t)...)
}

func TestSessionSetupAndEvents(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	b := r.broker
	z9 := b.JSON("homeassistant/binary_sensor/texecom/zone_009/config")
	z11 := b.JSON("homeassistant/binary_sensor/texecom/zone_011/config")
	if z9["name"] != "Front door" || z9["device_class"] != "door" { // config.yml wins
		t.Errorf("zone 9: %v", z9)
	}
	if z11["name"] != "Bedroom" || z11["device_class"] != "motion" {
		t.Errorf("zone 11: %v", z11)
	}
	if _, ok := b.Get("homeassistant/binary_sensor/texecom/zone_001/config"); ok {
		t.Error("unused zone announced")
	}
	if z11["device"].(map[string]any)["sw_version"] != "V6.06.02LS1" {
		t.Errorf("device: %v", z11["device"])
	}
	testutil.Eventually(t, wait, "zone 11 off", r.is("texecom/zone/011", "OFF"))
	testutil.Eventually(t, wait, "disarmed", r.is("texecom/area/1/state", "disarmed"))
	if b.JSON("texecom/power")["battery_voltage"] != 13.49 {
		t.Errorf("power: %v", b.JSON("texecom/power"))
	}

	r.panel.Push([]byte{connect.MsgZone, 11, 0x01})
	testutil.Eventually(t, wait, "zone 11 on", r.is("texecom/zone/011", "ON"))
	r.panel.Push([]byte{connect.MsgZone, 11, 0x02}) // tamper: not active, but flagged
	testutil.Eventually(t, wait, "tamper", func() bool {
		return b.JSON("texecom/zone/011/attributes")["condition"] == "tamper"
	})
	if v, _ := b.Get("texecom/zone/011"); v != "OFF" {
		t.Error("a tamper isn't active")
	}
	r.panel.Push(logMsg(99, 1, 11))
	testutil.Eventually(t, wait, "event", func() bool { return b.JSON("texecom/event")["event_type"] == "rf_device_low_battery" })
	// Idle refreshes keep the session alive, alternating zone states and armed flags.
	testutil.Eventually(t, wait, "refreshes", func() bool {
		return r.panel.Count(connect.CmdGetZoneState) >= 3 && r.panel.Count(connect.CmdGetAreaFlags) >= 3
	})
	if v, _ := b.Get("texecom/zone/011"); v != "OFF" {
		t.Error("the refresh should agree with the last event")
	}
}

func TestArmDisarmAndGuards(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	r.svc.Enqueue(Command{1, "arm_away"})
	testutil.Eventually(t, wait, "armed", r.is("texecom/area/1/state", "armed_away"))
	states := r.broker.History("texecom/area/1/state")
	if !slices.Equal(states[len(states)-2:], []string{"arming", "armed_away"}) {
		t.Errorf("states %v", states)
	}
	// A repeat right after success is dropped: the panel sees one ARM.
	r.svc.Enqueue(Command{1, "arm_away"})
	time.Sleep(300 * time.Millisecond)
	if n := r.panel.Count(connect.CmdArmAreas); n != 1 {
		t.Errorf("%d arms", n)
	}
	// Disarm from MQTT needs the code; the wrong one never reaches the panel.
	r.svc.HandleMQTT("texecom/area/1/set", []byte(`{"action": "DISARM", "code": "0000"}`))
	time.Sleep(300 * time.Millisecond)
	if r.panel.Count(connect.CmdDisarmAreas) != 0 {
		t.Error("disarmed with the wrong code")
	}
	r.svc.HandleMQTT("texecom/area/1/set", []byte(`{"action": "DISARM", "code": "4321"}`))
	testutil.Eventually(t, wait, "disarmed", r.is("texecom/area/1/state", "disarmed"))
	if n := r.panel.Count(connect.CmdDisarmAreas); n != 1 {
		t.Errorf("%d disarms", n)
	}
	// Commands for unconfigured areas and garbage are ignored.
	r.svc.HandleMQTT("texecom/area/2/set", []byte(`{"action": "ARM_AWAY"}`))
	r.svc.HandleMQTT("texecom/area/1/set", []byte(`not json`))
	time.Sleep(200 * time.Millisecond)
	if n := r.panel.Count(connect.CmdArmAreas); n != 1 {
		t.Errorf("%d arms", n)
	}
}

// Wrong ALARM_CODEs from Home Assistant lock disarming out, and the lockout is reported both to
// Home Assistant (the Code lockout event) and on the gateway's events.
func TestWrongAlarmCodesLockOut(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	r.svc.Enqueue(Command{1, "arm_away"})
	testutil.Eventually(t, wait, "armed", r.is("texecom/area/1/state", "armed_away"))
	r.svc.Guard = codeguard.New(codeguard.Options{Name: "home_assistant", Tries: 3, First: time.Hour, Max: time.Hour,
		OnLockout: r.svc.CodeLockout})
	events, stop := r.svc.Subscribe()
	defer stop()
	for range 3 {
		r.svc.HandleMQTT("texecom/area/1/set", []byte(`{"action": "DISARM", "code": "0000"}`))
	}
	r.svc.HandleMQTT("texecom/area/1/set", []byte(`{"action": "DISARM", "code": "4321"}`)) // right, but locked out
	time.Sleep(300 * time.Millisecond)
	if r.panel.Count(connect.CmdDisarmAreas) != 0 {
		t.Error("disarmed while locked out")
	}
	testutil.Eventually(t, wait, "a lockout event", func() bool { return len(r.broker.History("texecom/security")) == 1 })
	for {
		select {
		case ev := <-events:
			if ev["type"] == "security" {
				if ev["source"] != "home_assistant" {
					t.Errorf("event %v", ev)
				}
				return
			}
		case <-time.After(wait):
			t.Fatal("no security event on the gateway's stream")
		}
	}
}

func TestWrongUDLPasswordIsNotASession(t *testing.T) {
	r := start(t, testTiming())
	r.panel.SetPassword("other")
	time.Sleep(500 * time.Millisecond)
	if v, _ := r.broker.Get("texecom/status"); v == "online" {
		t.Error("online with the wrong password")
	}
}

func TestZoneTamperFaultAndReady(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	b := r.broker
	testutil.Eventually(t, wait, "zone 10 published", func() bool {
		tamper, _ := b.Get("texecom/zone/010/tamper")
		fault, _ := b.Get("texecom/zone/010/fault")
		return tamper == "OFF" && fault == "OFF"
	})
	cfg := b.JSON("homeassistant/binary_sensor/texecom/zone_009_tamper/config")
	if cfg["default_entity_id"] != "binary_sensor.alarm_front_door_tamper" || cfg["device_class"] != "tamper" || cfg["entity_category"] != "diagnostic" {
		t.Errorf("tamper config %v", cfg)
	}
	testutil.Eventually(t, wait, "ready", r.is("texecom/area/1/ready", "ON"))
	if who := b.JSON("homeassistant/sensor/texecom/area_1_changed_by/config"); who["default_entity_id"] != "sensor.house_alarm_changed_by" {
		t.Errorf("changed_by config %v", who)
	}
	if _, ok := b.JSON("homeassistant/alarm_control_panel/texecom/area_1/config")["json_attributes_topic"]; ok {
		t.Error("the alarm panel takes no attributes")
	}
	if rd := b.JSON("homeassistant/binary_sensor/texecom/area_1_ready/config"); rd["default_entity_id"] != "binary_sensor.house_alarm_ready" {
		t.Errorf("ready config %v", rd)
	}
	r.panel.Push([]byte{connect.MsgZone, 10, 0x02 | 0x04}) // tamper + fault
	testutil.Eventually(t, wait, "tamper and fault", func() bool {
		tamper, _ := b.Get("texecom/zone/010/tamper")
		fault, _ := b.Get("texecom/zone/010/fault")
		return tamper == "ON" && fault == "ON"
	})
}

func TestPanelConditions(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	cond := func() map[string]any { return r.broker.JSON("texecom/conditions") }
	list := func(key string) []string {
		var out []string
		for _, v := range cond()[key].([]any) {
			out = append(out, v.(string))
		}
		return out
	}
	testutil.Eventually(t, wait, "mains on", func() bool { return cond() != nil && cond()["mains"] == true })
	r.panel.Push(logMsg(60, 11, 0))  // panel lid opened
	r.panel.Push(logMsg(99, 20, 11)) // wireless low battery, zone 11
	testutil.Eventually(t, wait, "tamper", func() bool { return slices.Equal(list("tampers"), []string{"Panel Box Tamper"}) })
	testutil.Eventually(t, wait, "fault", func() bool { return slices.Equal(list("faults"), []string{"RF Device Low Battery: Bedroom"}) })
	r.panel.Push(logMsg(60, 12, 0)) // lid closed
	testutil.Eventually(t, wait, "tamper cleared", func() bool { return len(list("tampers")) == 0 })
	// Mains off: the panel logs it, and the readings agree; only readings say it's back.
	r.panel.Lock(func(p *fakepanel.Panel) { p.Power = []byte{0xb0, 0xa0, 0xa0, 0, 0} }) // 12.72 V, no current
	r.panel.Push(logMsg(47, 20, 0))
	testutil.Eventually(t, wait, "mains off", func() bool { return cond()["mains"] == false && slices.Contains(list("faults"), "AC Fail") })
	r.panel.Lock(func(p *fakepanel.Panel) { p.Power = []byte{0xb0, 0xae, 0xad, 0x1c, 0x01} })
	testutil.Eventually(t, wait, "mains back", func() bool { return cond()["mains"] == true && !slices.Contains(list("faults"), "AC Fail") })
}

func TestConditionsSurviveARestart(t *testing.T) {
	r := start(t, testTiming())
	on := true
	r.svc.RestoreConditions(&on, nil, []string{"Supervision Fault: Bedroom"}, map[string][]int{"supervision": {11}})
	r.svc.RestoreConditions(nil, nil, []string{"something stale"}, nil) // only the first copy counts
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if !r.svc.faults["Supervision Fault: Bedroom"] || len(r.svc.faults) != 1 || !r.svc.wirelessFaults[wirelessFault{97, 11}] {
		t.Errorf("faults %v", r.svc.faults)
	}
}

func TestChangedBy(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	who := func() any { return r.broker.JSON("texecom/area/1/attributes")["changed_by"] }
	// Alex arms at the keypad: their tag, then the exit delay.
	r.panel.Push([]byte{connect.MsgUser, 2, 0})
	testutil.Eventually(t, wait, "user name", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.users[2] == "Alex"
	})
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed = true })
	r.panel.Push([]byte{connect.MsgArea, 1, 1})
	testutil.Eventually(t, wait, "changed by Alex", func() bool { return who() == "Alex" })
	r.panel.Push([]byte{connect.MsgArea, 1, 3})
	testutil.Eventually(t, wait, "armed", r.is("texecom/area/1/state", "armed_away"))
	if who() != "Alex" {
		t.Error("kept through arming -> armed")
	}
	// HA disarms.
	r.svc.mu.Lock()
	r.svc.lastUser = nil
	r.svc.mu.Unlock()
	r.svc.Enqueue(Command{1, "disarm"})
	testutil.Eventually(t, wait, "disarmed", r.is("texecom/area/1/state", "disarmed"))
	if who() != "Home Assistant" {
		t.Errorf("changed by %v", who())
	}
}

func TestDisarmAfterAlarmResetsFirst(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed, p.Alarm = true, true })
	r.panel.Push([]byte{connect.MsgArea, 1, 5})
	testutil.Eventually(t, wait, "triggered", r.is("texecom/area/1/state", "triggered"))
	r.svc.Enqueue(Command{1, "disarm"})
	testutil.Eventually(t, wait, "disarmed", r.is("texecom/area/1/state", "disarmed"))
	var got []int
	r.panel.Lock(func(p *fakepanel.Panel) { got = slices.Clone(p.Received) })
	if slices.Index(got, connect.CmdResetAreas) > slices.Index(got, connect.CmdDisarmAreas) {
		t.Errorf("reset should come before disarm: %v", got)
	}
}

// An engineer reset due: the disarm goes without Connect's reset, which would clear it.
func TestDisarmLeavesEngineerReset(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	r.panel.Lock(func(p *fakepanel.Panel) { p.Armed, p.Alarm, p.ResetRequired = true, true, true })
	r.panel.Push([]byte{connect.MsgArea, 1, 5})
	testutil.Eventually(t, wait, "triggered", r.is("texecom/area/1/state", "triggered"))
	r.svc.Enqueue(Command{1, "disarm"})
	testutil.Eventually(t, wait, "disarmed", r.is("texecom/area/1/state", "disarmed"))
	if n := r.panel.Count(connect.CmdResetAreas); n != 0 {
		t.Errorf("%d resets sent", n)
	}
	var rr bool
	r.panel.Lock(func(p *fakepanel.Panel) { rr = p.ResetRequired })
	if !rr {
		t.Error("the engineer reset was cleared")
	}
}

func TestReadyFollowsZoneEventsQuickly(t *testing.T) {
	timing := testTiming()
	timing.Idle = 30 * time.Second // only the post-event read can update it
	r := start(t, timing)
	r.online(t)
	testutil.Eventually(t, wait, "ready", r.is("texecom/area/1/ready", "ON"))
	time.Sleep(300 * time.Millisecond) // let the driver settle into its long idle wait
	r.panel.Lock(func(p *fakepanel.Panel) { p.Open[11] = true })
	r.panel.Push([]byte{connect.MsgZone, 11, 0x01})
	testutil.Eventually(t, 2500*time.Millisecond, "not ready", r.is("texecom/area/1/ready", "OFF"))
	r.panel.Lock(func(p *fakepanel.Panel) { delete(p.Open, 11) })
	r.panel.Push([]byte{connect.MsgZone, 11, 0x00})
	testutil.Eventually(t, 2500*time.Millisecond, "ready again", r.is("texecom/area/1/ready", "ON"))
}

func TestIsDuplicate(t *testing.T) {
	w := 60 * time.Second
	t0 := time.Unix(100, 0)
	if IsDuplicate(nil, "disarm", t0, w) {
		t.Error("nothing done yet")
	}
	if !IsDuplicate(&done{"disarm", t0}, "disarm", t0.Add(100*time.Millisecond), w) {
		t.Error("the double tap seen 2026-12-02")
	}
	if IsDuplicate(&done{"disarm", t0}, "disarm", t0.Add(w+time.Second), w) {
		t.Error("after the window it runs")
	}
	if IsDuplicate(&done{"arm_away", t0}, "disarm", t0.Add(time.Second), w) {
		t.Error("after an arm, a disarm is never a duplicate")
	}
}

func TestSnapshotAndEvents(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	events, stop := r.svc.Subscribe()
	defer stop()
	r.panel.Push([]byte{connect.MsgZone, 11, 0x01})
	select {
	case ev := <-events:
		if ev["type"] != "zone" || ev["zone"] != 11 || ev["active"] != true {
			t.Errorf("event %v", ev)
		}
	case <-time.After(wait):
		t.Fatal("no event")
	}
	snap := r.svc.Snapshot()
	areas := snap["areas"].(map[int]any)
	if len(areas) != 4 { // an Elite 64 has 4 areas
		t.Errorf("areas %v", areas)
	}
	zones := snap["zones"].(map[int]any)
	if z := zones[9].(map[string]any); z["name"] != "Front Door" || z["type_name"] != "Entry/Exit 1" {
		t.Errorf("zone 9 %v", z)
	}
}

// A wireless device's battery and supervision each have an entity, once its zone is known to
// have one, reading the retained conditions; they go when the device does.
func TestWirelessDeviceEntities(t *testing.T) {
	r := start(t, testTiming())
	r.online(t)
	cfg := func(z int, suffix string) string {
		v, _ := r.broker.Get(fmt.Sprintf("homeassistant/binary_sensor/texecom/zone_%03d_%s/config", z, suffix))
		return v
	}
	if cfg(9, "battery") != "" {
		t.Error("a battery entity before the zone is known to be wireless")
	}
	r.svc.SetWirelessZones([]int{9, 11})
	door := r.broker.JSON("homeassistant/binary_sensor/texecom/zone_009_battery/config")
	if door["name"] != "Front door battery" || door["device_class"] != "battery" || door["state_topic"] != "texecom/conditions" ||
		door["default_entity_id"] != "binary_sensor.alarm_front_door_battery" ||
		door["value_template"] != "{{ 'ON' if 9 in value_json.wireless.battery else 'OFF' }}" {
		t.Errorf("zone 9's battery: %v", door)
	}
	sup := r.broker.JSON("homeassistant/binary_sensor/texecom/zone_011_supervision/config")
	if sup["name"] != "Bedroom supervision fault" || sup["device_class"] != "problem" {
		t.Errorf("zone 11's supervision: %v", sup)
	}
	// The conditions keep them by zone number, so zones with the same name don't share one.
	faults := func() string { return fmt.Sprint(r.broker.JSON("texecom/conditions")["wireless"]) }
	r.panel.Push(logMsg(97, 20, 11))
	r.panel.Push(logMsg(99, 20, 9))
	testutil.Eventually(t, wait, "both faults", func() bool { return faults() == "map[battery:[9] supervision:[11]]" })
	r.panel.Push(logMsg(97, 10, 11))
	testutil.Eventually(t, wait, "supervision back", func() bool { return faults() == "map[battery:[9] supervision:[]]" })

	r.svc.SetWirelessZones([]int{9})
	if cfg(11, "battery") != "" || cfg(11, "supervision") != "" || cfg(9, "battery") == "" {
		t.Error("only zone 11's should have gone")
	}
	// A log entry about a device the settings didn't show still gives it its entities.
	r.panel.Push(logMsg(99, 20, 10))
	testutil.Eventually(t, wait, "zone 10's battery", func() bool { return cfg(10, "battery") != "" })
}
