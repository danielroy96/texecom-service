// Package panel is the service's core: one Connect session with the panel, kept alive and
// re-established, published to Home Assistant over MQTT, and offered to the gateway API.
//
// The service holds one logged-in Connect session. It subscribes to zone, area, user and log
// events, and sends a command at least every 25 s because the panel drops an idle session after
// 60 s. Those idle commands also re-read zone states and the area flags, so a missed event
// corrects itself.
//
// Home Assistant gets, all on one "Texecom alarm" device:
//   - an alarm panel per configured area, with "ready to arm" and "last changed by" sensors;
//   - per used zone: a binary sensor, plus tamper and fault binary sensors;
//   - panel conditions: mains power, battery low, panel tamper and panel fault binary sensors
//     (kept across restarts in a retained topic), power readings, and an event entity for the
//     panel's log.
package panel

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/esphomeapi"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Broker is the MQTT client, as the service uses it.
type Broker interface {
	Publish(topic string, payload []byte, retain bool)
	Subscribe(topic string)
	Unsubscribe(topic string)
}

// Timing holds the service's intervals, so tests can shorten them.
type Timing struct {
	Idle            time.Duration // keep-alive and re-check; the panel drops a session after 60 s idle
	Power           time.Duration
	Settle          time.Duration // early bytes get lost while the bridge sets up; Texecom asks for >= 0.5 s
	ReconnectMax    time.Duration
	Duplicate       time.Duration // a repeat of an area's last successful command is dropped (a double tap)
	EventPriority   time.Duration // a flag read doesn't override an area event this recent
	FlagsAfterEvent time.Duration // re-read the area flags this soon after an event, for "ready to arm"
	ChangedBy       time.Duration // who changed an area: our command, or a user's code/tag, this recently
	Link            link.Options
}

func DefaultTiming() Timing {
	return Timing{Idle: 25 * time.Second, Power: 60 * time.Second, Settle: 2 * time.Second,
		ReconnectMax: 60 * time.Second, Duplicate: 60 * time.Second, EventPriority: 5 * time.Second,
		FlagsAfterEvent: time.Second, ChangedBy: 30 * time.Second}
}

// Mains from the power readings (the panel logs mains failing, not coming back). With mains
// about 300 mA flows at 13.6 V; on battery the current reads 0 and the voltage drops under 13 V.
// One reading can be wrong, so "on battery" takes two in a row (after metaljay/ha-texecom).
const (
	mainsVoltage    = 13.3
	batteryReadings = 2
)

// Bytes per area bitmap, and areas, by panel size (zones).
var (
	areaBytes = map[int]int{12: 1, 24: 1, 48: 1, 64: 1, 88: 1, 168: 2, 640: 8}
	areaCount = map[int]int{12: 2, 24: 2, 48: 4, 64: 4, 88: 8, 168: 16, 640: 64}
)

// Default HA device class by zone type, when config.yml doesn't say.
var zoneDeviceClass = map[int]string{1: "door", 2: "door", 3: "motion", 4: "window", 9: "smoke", 11: "gas"}

// Command is an arm or disarm request for an area.
type Command struct {
	Area   int
	Action string // arm_away | disarm
}

// Event is one item on the gateway's event stream.
type Event map[string]any

type done struct {
	action string
	at     time.Time
}

type seen struct {
	user int
	at   time.Time
}

type Service struct {
	cfg     *config.Config
	sec     config.Secrets
	broker  Broker
	timing  Timing
	log     *slog.Logger
	base    string
	disco   string
	areaCfg map[int]config.Area

	commands chan Command
	wake     chan struct{}

	mu                 sync.Mutex
	areaState          map[int]string // configured areas; "" until known
	areaEventAt        map[int]time.Time
	areaAttrs          map[int]map[string]any
	areaReady          map[int]bool
	areaFlags          *connect.AreaFlags
	flagsDue           time.Time
	zoneDetails        map[int]connect.ZoneDetails
	zoneState          map[int]connect.ZoneState
	users              map[int]string
	fetching           map[int]bool
	lastUser           *seen
	lastOwn            map[int]time.Time
	ownBy              map[int]string // who sent our last command for an area ("Home Assistant", or the app's user)
	tampers            map[string]bool
	faults             map[string]bool
	mains              *bool
	conditionsRestored bool
	batteryRun         int
	info               *connect.PanelInfo
	areaBytes          int
	power              *connect.Power
	powerRaw           []byte
	powerAt            time.Time
	alive              bool
	link               *link.Link
	queued             map[Command]bool
	lastDone           map[int]done
	listeners          map[int]chan Event
	nextListener       int
	outputs            map[int]OutputState // by Connect output location, from OUTPUT messages
}

// OutputState is one output location's state: a bit per output, when it was read or reported,
// and how: "read" (Connect's Get Outputs, at the start of each session) or "message" (an OUTPUT
// message from the panel).
type OutputState struct {
	Location int       `json:"location"`
	Name     string    `json:"name"`
	State    byte      `json:"state"`
	At       time.Time `json:"at"`
	Source   string    `json:"source"`
}

func New(cfg *config.Config, sec config.Secrets, broker Broker, timing Timing) *Service {
	s := &Service{cfg: cfg, sec: sec, broker: broker, timing: timing, log: slog.With("component", "panel"),
		base: cfg.MQTT.Topic, disco: cfg.MQTT.DiscoveryPrefix, areaCfg: map[int]config.Area{},
		commands: make(chan Command, 32), wake: make(chan struct{}, 1),
		areaState: map[int]string{}, areaEventAt: map[int]time.Time{}, areaAttrs: map[int]map[string]any{},
		areaReady: map[int]bool{}, zoneDetails: map[int]connect.ZoneDetails{},
		zoneState: map[int]connect.ZoneState{}, users: map[int]string{}, fetching: map[int]bool{},
		lastOwn: map[int]time.Time{}, ownBy: map[int]string{}, tampers: map[string]bool{}, faults: map[string]bool{},
		areaBytes: 1, queued: map[Command]bool{}, lastDone: map[int]done{}, listeners: map[int]chan Event{},
		outputs: map[int]OutputState{}}
	for _, a := range cfg.Areas {
		s.areaCfg[a.Number] = a
		s.areaState[a.Number] = ""
		s.areaAttrs[a.Number] = map[string]any{"changed_by": nil}
	}
	return s
}

// ------------------------------------------------------------------------------------ helpers

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func slug(text string) string {
	return strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(text), "_"), "_")
}

// EventTypes are the panel log's event entity types.
var EventTypes = func() []string {
	set := map[string]bool{}
	for _, name := range connect.LogEvents {
		set[slug(name)] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}()

// IsDuplicate: `action` is what last succeeded for the area, and recently. Only the most recent
// success counts, so disarm, arm, disarm within the window all run. It never looks at the
// area's state: that can be stale, and skipping a real disarm is worse than a duplicate.
func IsDuplicate(last *done, action string, now time.Time, window time.Duration) bool {
	return last != nil && last.action == action && now.Sub(last.at) < window
}

func (s *Service) pub(topic string, payload any, retain bool) {
	var data []byte
	switch p := payload.(type) {
	case string:
		data = []byte(p)
	default:
		var err error
		if data, err = json.Marshal(p); err != nil {
			s.log.Error("can't encode MQTT payload", "topic", topic, "err", err)
			return
		}
	}
	s.broker.Publish(topic, data, retain)
}

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ------------------------------------------------------------------------- MQTT: discovery

func (s *Service) device() map[string]any {
	d := map[string]any{"identifiers": []string{"texecom_panel"}, "name": s.cfg.PanelName,
		"manufacturer": "Texecom", "model": "Premier Elite"}
	if s.info != nil {
		d["model"] = s.info.Model
		d["sw_version"] = s.info.Firmware
	}
	return d
}

func (s *Service) entity(platform, objectID string, cfg map[string]any) {
	cfg["device"] = s.device()
	cfg["availability"] = []map[string]string{{"topic": s.base + "/status"}}
	s.pub(fmt.Sprintf("%s/%s/texecom/%s/config", s.disco, platform, objectID), cfg, true)
}

func (s *Service) announceAll() {
	for _, a := range s.cfg.Areas {
		s.announceArea(a.Number)
	}
	zones := map[int]bool{}
	for z := range s.cfg.Zones {
		zones[z] = true
	}
	for z := range s.zoneDetails {
		zones[z] = true
	}
	keys := make([]int, 0, len(zones))
	for z := range zones {
		keys = append(keys, z)
	}
	slices.Sort(keys)
	for _, z := range keys {
		s.announceZone(z)
	}
	s.announcePanel()
}

// withEntity sets default_entity_id from an area's entity_id, swapping its domain.
func withEntity(cfg map[string]any, entityID, domain, suffix string) map[string]any {
	if entityID != "" {
		_, obj, _ := strings.Cut(entityID, ".")
		cfg["default_entity_id"] = domain + "." + obj + suffix
	}
	return cfg
}

func capitalize(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

func (s *Service) announceArea(n int) {
	ac := s.areaCfg[n]
	cfg := map[string]any{
		"name":                 nil, // the entity takes the device's name
		"unique_id":            fmt.Sprintf("texecom_area_%d", n),
		"state_topic":          fmt.Sprintf("%s/area/%d/state", s.base, n),
		"command_topic":        fmt.Sprintf("%s/area/%d/set", s.base, n),
		"command_template":     `{"action": "{{ action }}", "code": "{{ code }}"}`,
		"supported_features":   []string{"arm_away"},
		"code":                 "REMOTE_CODE",
		"code_arm_required":    false,
		"code_disarm_required": true,
	}
	label := ""
	if len(s.areaCfg) > 1 || ac.Name != "" {
		label = ac.Name
		if label == "" {
			label = fmt.Sprintf("Area %d", n)
		}
		cfg["name"] = label
	}
	if ac.EntityID != "" {
		cfg["default_entity_id"] = ac.EntityID
	}
	s.entity("alarm_control_panel", fmt.Sprintf("area_%d", n), cfg)
	s.entity("binary_sensor", fmt.Sprintf("area_%d_ready", n), withEntity(map[string]any{
		"name":        capitalize(label + " ready to arm"),
		"unique_id":   fmt.Sprintf("texecom_area_%d_ready", n),
		"state_topic": fmt.Sprintf("%s/area/%d/ready", s.base, n),
		"payload_on":  "ON", "payload_off": "OFF",
		"icon": "mdi:shield-check-outline",
	}, ac.EntityID, "binary_sensor", "_ready"))
	// HA's MQTT alarm panel won't take changed_by as an attribute (it's on a block list), so
	// who armed or disarmed is its own sensor.
	s.entity("sensor", fmt.Sprintf("area_%d_changed_by", n), withEntity(map[string]any{
		"name":           capitalize(label + " last changed by"),
		"unique_id":      fmt.Sprintf("texecom_area_%d_changed_by", n),
		"state_topic":    fmt.Sprintf("%s/area/%d/attributes", s.base, n),
		"value_template": "{{ value_json.changed_by or 'Unknown' }}",
		"icon":           "mdi:account-lock",
	}, ac.EntityID, "sensor", "_changed_by"))
}

func (s *Service) zoneName(z int) string {
	if zc, ok := s.cfg.Zones[z]; ok && zc.Name != "" {
		return zc.Name
	}
	if d, ok := s.zoneDetails[z]; ok && d.Name != "" {
		return d.Name
	}
	return fmt.Sprintf("Zone %03d", z)
}

func (s *Service) announceZone(z int) {
	zc := s.cfg.Zones[z]
	dclass := zc.DeviceClass
	if dclass == "" {
		dclass = zoneDeviceClass[s.zoneDetails[z].Type]
		if dclass == "" {
			dclass = "motion"
		}
	}
	name := s.zoneName(z)
	topic := fmt.Sprintf("%s/zone/%03d", s.base, z)
	cfg := map[string]any{
		"name": name, "unique_id": fmt.Sprintf("texecom_zone_%03d", z), "state_topic": topic,
		"json_attributes_topic": topic + "/attributes", "payload_on": "ON", "payload_off": "OFF",
		"device_class": dclass,
	}
	if zc.EntityID != "" {
		cfg["default_entity_id"] = zc.EntityID // only applies when HA first creates it
	}
	s.entity("binary_sensor", fmt.Sprintf("zone_%03d", z), cfg)
	for _, k := range [][2]string{{"tamper", "tamper"}, {"fault", "problem"}} {
		extra := map[string]any{
			"name": name + " " + k[0], "unique_id": fmt.Sprintf("texecom_zone_%03d_%s", z, k[0]),
			"state_topic": topic + "/" + k[0], "payload_on": "ON", "payload_off": "OFF",
			"device_class": k[1], "entity_category": "diagnostic",
		}
		if zc.EntityID != "" {
			extra["default_entity_id"] = zc.EntityID + "_" + k[0]
		}
		s.entity("binary_sensor", fmt.Sprintf("zone_%03d_%s", z, k[0]), extra)
	}
}

func (s *Service) announcePanel() {
	for _, p := range [][5]string{
		{"panel_voltage", "Panel voltage", "voltage", "V", "sensor.alarm_panel_voltage"},
		{"battery_voltage", "Battery voltage", "voltage", "V", "sensor.alarm_battery_voltage"},
		{"panel_current_ma", "Panel current", "current", "mA", "sensor.alarm_panel_current"},
		{"battery_current_ma", "Battery charging current", "current", "mA", "sensor.alarm_battery_charging_current"},
	} {
		s.entity("sensor", p[0], map[string]any{
			"name": p[1], "unique_id": "texecom_" + p[0], "default_entity_id": p[4],
			"state_topic": s.base + "/power", "value_template": "{{ value_json." + p[0] + " }}",
			"device_class": p[2], "unit_of_measurement": p[3], "state_class": "measurement",
			"entity_category": "diagnostic",
		})
	}
	// key, name, device class, value template on the conditions JSON, attributes key.
	// "None" makes the state unknown (mains before the first power reading).
	for _, c := range [][5]string{
		{"mains", "Mains power", "power", "{{ 'None' if value_json.mains is none else ('ON' if value_json.mains else 'OFF') }}", ""},
		{"battery_low", "Panel battery", "battery", "{{ 'ON' if 'Low Battery' in value_json.faults else 'OFF' }}", ""},
		{"tamper", "Panel tamper", "tamper", "{{ 'ON' if value_json.tampers else 'OFF' }}", "tampers"},
		{"fault", "Panel fault", "problem", "{{ 'ON' if value_json.faults else 'OFF' }}", "faults"},
	} {
		cfg := map[string]any{
			"name": c[1], "unique_id": "texecom_panel_" + c[0],
			"default_entity_id": "binary_sensor.alarm_panel_" + c[0],
			"state_topic":       s.base + "/conditions", "value_template": c[3],
			"payload_on": "ON", "payload_off": "OFF", "device_class": c[2],
		}
		if c[4] != "" {
			cfg["json_attributes_topic"] = s.base + "/conditions"
			cfg["json_attributes_template"] = fmt.Sprintf("{{ {'%s': value_json.%s} | tojson }}", c[4], c[4])
		}
		s.entity("binary_sensor", "panel_"+c[0], cfg)
	}
	s.entity("event", "panel_log", map[string]any{
		"name": "Panel event", "unique_id": "texecom_panel_log",
		"default_entity_id": "event.alarm_panel_event", "state_topic": s.base + "/event",
		"event_types": EventTypes,
	})
}

func (s *Service) publishAvailability() {
	s.pub(s.base+"/status", map[bool]string{true: "online", false: "offline"}[s.alive], true)
}

// MQTTConnected is called by the MQTT client on every (re)connection.
func (s *Service) MQTTConnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Info("MQTT connected")
	s.broker.Subscribe(s.base + "/area/+/set")
	if !s.conditionsRestored {
		s.broker.Subscribe(s.base + "/conditions") // our own retained copy
	}
	s.announceAll()
	s.publishAvailability()
	for _, a := range s.cfg.Areas {
		if st := s.areaState[a.Number]; st != "" {
			s.pub(fmt.Sprintf("%s/area/%d/state", s.base, a.Number), st, true)
		}
	}
}

// HandleMQTT takes a message on a subscribed topic.
func (s *Service) HandleMQTT(topic string, payload []byte) {
	if topic == s.base+"/conditions" {
		s.broker.Unsubscribe(topic)
		var saved struct {
			Mains   *bool    `json:"mains"`
			Tampers []string `json:"tampers"`
			Faults  []string `json:"faults"`
		}
		if json.Unmarshal(payload, &saved) == nil {
			s.RestoreConditions(saved.Mains, saved.Tampers, saved.Faults)
		}
		return
	}
	parts := strings.Split(topic, "/")
	var body struct {
		Action string `json:"action"`
		Code   any    `json:"code"`
	}
	if len(parts) < 2 || json.Unmarshal(payload, &body) != nil {
		s.log.Warn("ignoring malformed command", "topic", topic)
		return
	}
	area, err := strconv.Atoi(parts[len(parts)-2])
	action := map[string]string{"ARM_AWAY": "arm_away", "DISARM": "disarm"}[body.Action]
	if err != nil || action == "" {
		s.log.Warn("ignoring malformed command", "topic", topic)
		return
	}
	if _, ok := s.areaCfg[area]; !ok {
		s.log.Warn("ignoring command for an unconfigured area", "area", area)
		return
	}
	if action == "disarm" {
		code := ""
		if body.Code != nil {
			code = fmt.Sprint(body.Code)
		}
		if s.sec.AlarmCode == "" || subtle.ConstantTimeCompare([]byte(code), []byte(s.sec.AlarmCode)) != 1 {
			s.log.Warn("disarm refused: wrong or missing code", "area", area)
			return
		}
	}
	s.Enqueue(Command{area, action})
}

// Enqueue queues an arm or disarm, dropping a repeat of one already waiting.
func (s *Service) Enqueue(cmd Command) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queued[cmd] {
		s.log.Info("already queued: dropping the repeat", "action", cmd.Action, "area", cmd.Area)
		return
	}
	select {
	case s.commands <- cmd:
		s.queued[cmd] = true
		s.log.Info("queued", "action", cmd.Action, "area", cmd.Area)
	default:
		s.log.Error("command queue full: dropped", "action", cmd.Action, "area", cmd.Area)
	}
}

// ---------------------------------------------------------------------------- conditions

// RestoreConditions applies our retained copy, from before a restart, if nothing newer is known.
func (s *Service) RestoreConditions(mains *bool, tampers, faults []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conditionsRestored {
		return
	}
	s.conditionsRestored = true
	for _, t := range tampers {
		s.tampers[t] = true
	}
	for _, f := range faults {
		s.faults[f] = true
	}
	if s.mains == nil && mains != nil {
		s.mains = mains
	}
	s.log.Info("restored conditions", "tampers", sortedKeys(s.tampers), "faults", sortedKeys(s.faults))
	s.publishConditions()
}

func (s *Service) conditions() map[string]any {
	return map[string]any{"mains": s.mains, "tampers": sortedKeys(s.tampers), "faults": sortedKeys(s.faults)}
}

func (s *Service) publishConditions() { s.pub(s.base+"/conditions", s.conditions(), true) }

func (s *Service) setCondition(kind map[string]bool, name string, active bool) {
	if kind[name] == active {
		return // the panel logs some events twice
	}
	if active {
		kind[name] = true
	} else {
		delete(kind, name)
	}
	s.conditionsRestored = true // what we've seen now beats the retained copy
	s.log.Info("condition", "name", name, "active", active)
	s.publishConditions()
}

func (s *Service) onPower(p connect.Power) {
	if p.PanelVoltage < 9 {
		return // a garbled reading: the panel couldn't be running
	}
	onBattery := p.PanelCurrentMA == 0 && p.PanelVoltage < mainsVoltage
	if onBattery {
		s.batteryRun++
	} else {
		s.batteryRun = 0
	}
	var mains *bool
	if s.mains != nil {
		v := *s.mains
		mains = &v
	}
	if s.batteryRun >= batteryReadings {
		f := false
		mains = &f
	} else if !onBattery {
		t := true
		mains = &t
	}
	if mains != nil && (s.mains == nil || *mains != *s.mains) {
		s.mains = mains
		s.conditionsRestored = true
		s.log.Info("mains", "on", *mains, "current_ma", p.PanelCurrentMA, "voltage", p.PanelVoltage)
		if *mains {
			delete(s.faults, "AC Fail") // the panel doesn't log mains coming back
		}
		s.publishConditions()
	}
}

// ---------------------------------------------------------------------------- panel -> MQTT

func (s *Service) changedBy(n int) any {
	now := time.Now()
	if t, ok := s.lastOwn[n]; ok && now.Sub(t) < s.timing.ChangedBy {
		if by := s.ownBy[n]; by != "" {
			return by
		}
		return "Home Assistant"
	}
	if s.lastUser != nil && now.Sub(s.lastUser.at) < s.timing.ChangedBy {
		if name := s.users[s.lastUser.user]; name != "" {
			return name
		}
		return fmt.Sprintf("User %d", s.lastUser.user)
	}
	return nil
}

func (s *Service) setArea(n int, state, why string) {
	old, ok := s.areaState[n]
	if !ok || old == state {
		return
	}
	s.log.Info("area", "area", n, "state", state, "from", why)
	s.areaState[n] = state
	// Who: worked out when an arm starts (or arms with no exit delay) and on disarm.
	// Arming -> armed keeps it: the exit delay can outlast the window.
	armed := state == "armed_away" || state == "armed_home"
	if old != "" && (state == "arming" || state == "disarmed" || (armed && old != "arming")) {
		s.areaAttrs[n] = map[string]any{"changed_by": s.changedBy(n)}
		s.pub(fmt.Sprintf("%s/area/%d/attributes", s.base, n), s.areaAttrs[n], true)
	}
	s.pub(fmt.Sprintf("%s/area/%d/state", s.base, n), state, true)
}

// setZone records a zone's state and publishes it to MQTT, reporting whether it changed.
func (s *Service) setZone(z int, st connect.ZoneState) bool {
	if _, used := s.zoneDetails[z]; !used {
		if _, configured := s.cfg.Zones[z]; !configured {
			return false // unused, or an event during setup before the zone list is read
		}
	}
	old, known := s.zoneState[z]
	if known && old == st {
		return false
	}
	s.zoneState[z] = st
	if known {
		s.log.Info("zone", "zone", z, "name", s.zoneName(z), "condition", st.Condition())
	}
	topic := fmt.Sprintf("%s/zone/%03d", s.base, z)
	s.pub(topic+"/attributes", st.Attributes(), true)
	s.pub(topic, onOff(st.Active()), true)
	s.pub(topic+"/tamper", onOff(st.Condition() == "tamper" || st.Condition() == "short"), true)
	s.pub(topic+"/fault", onOff(st.Fault() || st.Masked() || st.FailedTest()), true)
	return true
}

// polledZone records a zone state the service read itself (not from a ZONE message) and, if it
// changed, tells the event stream, as a message would. The panel sends no ZONE message when a
// zone is omitted over Connect, so without this the app wouldn't see it until a reload.
func (s *Service) polledZone(z int, st connect.ZoneState) {
	_, known := s.zoneState[z]
	if s.setZone(z, st) && known {
		s.emit(zoneEvent(z, st))
	}
}

func zoneEvent(z int, st connect.ZoneState) Event {
	ev := Event{"type": "zone", "zone": z, "active": st.Active()}
	for k, v := range st.Attributes() {
		ev[k] = v
	}
	return ev
}

func (s *Service) onFrame(f link.Frame) { s.onMessage(connect.DecodeMessage(f.Payload)) }

func (s *Service) onMessage(m connect.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev := s.eventFor(m); ev != nil {
		s.emit(ev)
	}
	switch m := m.(type) {
	case connect.ZoneEvent:
		s.flagsSoon()
		s.setZone(m.Zone, m.State)
	case connect.AreaEvent:
		s.flagsSoon()
		s.areaEventAt[m.Area] = time.Now()
		s.setArea(m.Area, m.State, "event")
	case connect.UserEvent:
		s.lastUser = &seen{m.User, time.Now()}
		s.log.Info("user", "user", m.User, "name", s.users[m.User], "method", m.Method)
		if _, known := s.users[m.User]; !known && !s.fetching[m.User] && s.link != nil {
			s.fetching[m.User] = true // fetch once
			go s.fetchUser(s.link, m.User)
		}
	case connect.LogEvent:
		s.onLog(m)
	case connect.OutputEvent:
		old, known := s.outputs[m.Location]
		s.outputs[m.Location] = OutputState{m.Location, connect.OutputLocationName(m.Location), m.State, time.Now(), "message"}
		if !known || old.State != m.State {
			s.log.Debug("outputs", "location", connect.OutputLocationName(m.Location), "state", fmt.Sprintf("%08b", m.State))
		}
	default:
		s.log.Debug("message", "message", fmt.Sprintf("%v", m))
	}
}

func (s *Service) flagsSoon() {
	if s.flagsDue.IsZero() {
		s.flagsDue = time.Now().Add(s.timing.FlagsAfterEvent)
		select {
		case s.wake <- struct{}{}: // wake the driver so it sees the new deadline
		default:
		}
	}
}

func (s *Service) onLog(m connect.LogEvent) {
	event := map[string]any{"event_type": slug(m.Name), "name": m.Name, "parameter": m.Parameter,
		"areas": m.Areas, "panel_time": m.Timestamp}
	if _, ok := s.zoneDetails[m.Parameter]; ok && connect.IsZoneLog(m.Code) {
		event["zone"] = s.zoneName(m.Parameter)
	}
	s.log.Info("panel log", "event", m.Name, "parameter", m.Parameter, "group", m.Group)
	s.pub(s.base+"/event", event, false)
	var active bool
	switch {
	case connect.GroupsStarting[m.Group]:
		active = true
	case connect.GroupsRestoring[m.Group]:
		active = false
	default:
		return
	}
	if name, ok := connect.TamperLogs[m.Code]; ok {
		s.setCondition(s.tampers, name, active)
	} else if name, ok := connect.FaultLogs[m.Code]; ok {
		if zone, ok := event["zone"]; ok && connect.ZoneFaultLogs[m.Code] {
			name = fmt.Sprintf("%s: %s", name, zone)
		}
		if m.Code == 47 && active { // AC Fail; mains coming back shows in the power readings
			f := false
			s.mains = &f
		}
		s.setCondition(s.faults, name, active)
	}
}

// ------------------------------------------------------------------------ the gateway's view

func (s *Service) eventFor(m connect.Message) Event {
	switch m := m.(type) {
	case connect.ZoneEvent:
		return zoneEvent(m.Zone, m.State)
	case connect.AreaEvent:
		return Event{"type": "area", "area": m.Area, "state": m.State}
	case connect.UserEvent:
		var name any
		if n := s.users[m.User]; n != "" {
			name = n
		}
		return Event{"type": "user", "user": m.User, "name": name, "method": m.Method}
	case connect.OutputEvent:
		return Event{"type": "output", "location": m.Location, "name": connect.OutputLocationName(m.Location), "state": m.State}
	case connect.LogEvent:
		return Event{"type": "log", "code": m.Code, "name": m.Name, "group": m.Group,
			"parameter": m.Parameter, "areas": m.Areas, "panel_time": m.Timestamp}
	}
	return nil
}

func (s *Service) emit(ev Event) {
	for _, ch := range s.listeners {
		select {
		case ch <- ev:
		default: // a stuck listener loses events rather than holding up the panel
		}
	}
}

// Subscribe returns a stream of panel events and a function to stop it.
func (s *Service) Subscribe() (<-chan Event, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextListener
	s.nextListener++
	ch := make(chan Event, 256)
	s.listeners[id] = ch
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.listeners, id)
	}
}

func (s *Service) Listeners() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.listeners)
}

// Snapshot is everything the service knows about the panel, for GET /v1/state.
func (s *Service) Snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	areas := map[int]any{}
	count := 1
	if s.info != nil && areaCount[s.info.Zones] > 0 {
		count = areaCount[s.info.Zones]
	}
	for n := 1; n <= count; n++ {
		a := map[string]any{"state": nil, "ready": nil, "reset_required": nil}
		if st := s.areaState[n]; st != "" {
			a["state"] = st
		} else if s.areaFlags != nil {
			a["state"] = s.areaFlags.State(n)
		}
		if s.areaFlags != nil {
			a["ready"] = s.areaFlags.Has(connect.FlagReady, n)
			a["reset_required"] = s.areaFlags.Has(connect.FlagResetRequired, n)
		}
		areas[n] = a
	}
	zones := map[int]any{}
	for z, d := range s.zoneDetails {
		zone := map[string]any{"name": d.Name, "type": d.Type, "type_name": connect.ZoneTypes[d.Type],
			"areas": d.Areas, "active": nil}
		if st, ok := s.zoneState[z]; ok {
			zone["active"] = st.Active()
			for k, v := range st.Attributes() {
				zone[k] = v
			}
		}
		zones[z] = zone
	}
	users := map[int]string{}
	for n, name := range s.users {
		if name != "" {
			users[n] = name
		}
	}
	outputs := []OutputState{}
	for _, o := range s.outputs {
		outputs = append(outputs, o)
	}
	slices.SortFunc(outputs, func(a, b OutputState) int { return a.Location - b.Location })
	return map[string]any{"link": s.alive, "panel": s.info, "areas": areas, "zones": zones,
		"users": users, "power": s.power, "conditions": s.conditions(), "outputs": outputs}
}

// Info is the panel's identity, once a session has read it.
func (s *Service) Info() (connect.PanelInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info == nil {
		return connect.PanelInfo{}, false
	}
	return *s.info, true
}

// Link is the current panel link, if a session is up.
func (s *Service) Link() *link.Link {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive {
		return nil
	}
	return s.link
}

func (s *Service) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive
}

var ErrNoSession = errors.New("no panel session")

// AreaFlagsNow reads the area flags fresh from the panel.
func (s *Service) AreaFlagsNow(ctx context.Context, p link.Priority) (connect.AreaFlags, error) {
	l := s.Link()
	if l == nil {
		return connect.AreaFlags{}, ErrNoSession
	}
	s.mu.Lock()
	size := s.areaBytes
	s.mu.Unlock()
	data, err := l.Request(ctx, p, connect.CmdGetAreaFlags, []byte{0, connect.AreaFlagCount})
	if err != nil {
		return connect.AreaFlags{}, err
	}
	flags := connect.AreaFlags{Data: data, Size: size}
	if !flags.Complete() {
		return connect.AreaFlags{}, fmt.Errorf("short area flags reply (%d bytes)", len(data))
	}
	return flags, nil
}

// AreaCount is how many areas the panel has (1 until it's identified).
func (s *Service) AreaCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info != nil && areaCount[s.info.Zones] > 0 {
		return areaCount[s.info.Zones]
	}
	return 1
}

// PanelIdle reports whether no area is armed, arming, in entry or in alarm, read fresh.
func (s *Service) PanelIdle(ctx context.Context) (bool, error) {
	flags, err := s.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return false, err
	}
	return !flags.AnyArea(connect.FlagAlarm, connect.FlagEntry, connect.FlagSecondEntry,
		connect.FlagExit, connect.FlagArmed, connect.FlagFullArmed, connect.FlagPartArmed,
		connect.FlagPartArming, connect.FlagForceArmed), nil
}

// Resettable reports whether an area can be reset now: it's unset (not armed, arming, in entry
// or still in alarm) and the panel wants a reset.
func Resettable(flags connect.AreaFlags, area int) bool {
	for _, f := range []int{connect.FlagAlarm, connect.FlagEntry, connect.FlagSecondEntry, connect.FlagExit,
		connect.FlagArmed, connect.FlagFullArmed, connect.FlagPartArmed, connect.FlagPartArming, connect.FlagForceArmed} {
		if flags.Has(f, area) {
			return false
		}
	}
	return flags.Has(connect.FlagResetRequired, area)
}

// ResetArea resets an area after an alarm (Connect's reset, as Home Assistant's disarm uses),
// returning whether the panel accepted it. The panel refuses when the area needs an engineer or
// anti-code reset. Callers check Resettable first.
func (s *Service) ResetArea(ctx context.Context, area int) (bool, error) {
	l := s.Link()
	if l == nil {
		return false, ErrNoSession
	}
	s.mu.Lock()
	mask := connect.AreaBitmap(area, s.areaBytes)
	s.mu.Unlock()
	ok, err := l.Acked(ctx, link.High, connect.CmdResetAreas, mask)
	if err != nil {
		return false, err
	}
	s.log.Info("reset", "area", area, "accepted", ok)
	s.mu.Lock()
	s.flagsSoon() // so "reset required" clears without waiting for the next idle read
	s.mu.Unlock()
	return ok, nil
}

// ------------------------------------------------------------------- arming from the app

// Arm modes, by the name the gateway takes, and the Connect arm type for each.
var ArmModes = map[string]byte{"full": connect.ArmFull, "part1": connect.ArmPart1,
	"part2": connect.ArmPart2, "part3": connect.ArmPart3}

// ArmArea arms one area (full or a part arm) for the gateway, returning whether the panel
// accepted it. `by` names who asked, for the "last changed by" sensor. The caller checks the
// area and its zones first; the panel still has the last word.
func (s *Service) ArmArea(ctx context.Context, area int, mode, by string) (bool, error) {
	armType, ok := ArmModes[mode]
	if !ok {
		return false, fmt.Errorf("no such arm mode %q", mode)
	}
	return s.control(ctx, area, by, map[bool]string{true: "arm_away", false: "arm_home"}[mode == "full"],
		func(l *link.Link, mask []byte) (bool, error) {
			return l.Acked(ctx, link.High, connect.CmdArmAreas, append([]byte{armType}, mask...))
		})
}

// DisarmArea disarms one area for the gateway (after a reset, if the panel wants one first), as
// Home Assistant's disarm does. The caller has checked the user's code.
func (s *Service) DisarmArea(ctx context.Context, area int, by string) (bool, error) {
	return s.control(ctx, area, by, "disarm", func(l *link.Link, mask []byte) (bool, error) {
		s.mu.Lock()
		needsReset := s.areaState[area] == "triggered" ||
			(s.areaFlags != nil && s.areaFlags.Has(connect.FlagResetRequired, area))
		s.mu.Unlock()
		if needsReset {
			if r, err := l.Acked(ctx, link.High, connect.CmdResetAreas, mask); err != nil {
				return false, err
			} else if !r {
				s.log.Warn("reset refused; trying the disarm anyway", "area", area)
			}
		}
		return l.Acked(ctx, link.High, connect.CmdDisarmAreas, mask)
	})
}

func (s *Service) control(ctx context.Context, area int, by, action string, send func(*link.Link, []byte) (bool, error)) (bool, error) {
	l := s.Link()
	if l == nil {
		return false, ErrNoSession
	}
	s.mu.Lock()
	mask := connect.AreaBitmap(area, s.areaBytes)
	// Marked before sending: the panel's area event can arrive in the same read as its ACK.
	s.lastOwn[area], s.ownBy[area] = time.Now(), by
	s.mu.Unlock()
	ok, err := send(l, mask)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || !ok {
		delete(s.lastOwn, area)
		return false, err
	}
	s.lastDone[area] = done{action, time.Now()} // so a repeat from Home Assistant just after is dropped
	s.flagsSoon()
	return true, nil
}

// Zones are the used zones' details and live states, copied.
func (s *Service) Zones() (map[int]connect.ZoneDetails, map[int]connect.ZoneState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.zoneDetails), maps.Clone(s.zoneState)
}

// Outputs are the output locations the panel has reported, by location.
func (s *Service) Outputs() map[int]OutputState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.outputs)
}

// LogPointer is the system log's next slot, from Get Log Pointer.
func (s *Service) LogPointer(ctx context.Context, p link.Priority) (int, error) {
	l := s.Link()
	if l == nil {
		return 0, ErrNoSession
	}
	data, err := l.Request(ctx, p, connect.CmdGetLogPointer, nil)
	if err != nil {
		return 0, err
	}
	if len(data) != 2 { // a NAK is one byte
		return 0, fmt.Errorf("log pointer reply % x", data)
	}
	return int(data[0]) | int(data[1])<<8, nil
}

// LogEvents reads n (at most connect.MaxLogEvents) 8-byte system log entries from slot on, with
// Get Log Events.
func (s *Service) LogEvents(ctx context.Context, p link.Priority, slot, n int) ([]byte, error) {
	l := s.Link()
	if l == nil {
		return nil, ErrNoSession
	}
	if n < 1 || n > connect.MaxLogEvents || slot < 0 || slot > 0xFFFF {
		return nil, fmt.Errorf("log events %d from slot %d", n, slot)
	}
	data, err := l.Request(ctx, p, connect.CmdGetLogEvents, []byte{byte(slot), byte(slot >> 8), byte(n)})
	if err != nil {
		return nil, err
	}
	if len(data) != 8*n {
		return nil, fmt.Errorf("log events reply: %d bytes, want %d", len(data), 8*n)
	}
	return data, nil
}

// ZoneCommand sends a Connect command whose payload is one zone number (Bypass Zone, Unbypass
// Zone) and reports whether the panel ACKed it.
func (s *Service) ZoneCommand(ctx context.Context, cmd byte, zone int) (bool, error) {
	l := s.Link()
	if l == nil {
		return false, ErrNoSession
	}
	if zone < 1 || zone > 255 {
		return false, fmt.Errorf("no such zone %d", zone)
	}
	return l.Acked(ctx, link.High, cmd, []byte{byte(zone)})
}

// ZoneStateNow reads one zone's state fresh from the panel.
func (s *Service) ZoneStateNow(ctx context.Context, zone int) (connect.ZoneState, error) {
	l := s.Link()
	if l == nil {
		return 0, ErrNoSession
	}
	data, err := l.Request(ctx, link.High, connect.CmdGetZoneState, []byte{byte(zone), 1})
	if err != nil {
		return 0, err
	}
	if len(data) < 1 {
		return 0, errors.New("empty zone state reply")
	}
	st := connect.ZoneState(data[0])
	s.mu.Lock()
	s.polledZone(zone, st)
	s.mu.Unlock()
	return st, nil
}

// Power is the last power reading, decoded and raw, and when it was taken.
func (s *Service) Power() (*connect.Power, []byte, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.power, slices.Clone(s.powerRaw), s.powerAt
}

// ---------------------------------------------------------------------------- the session

// Run keeps a panel session up until ctx ends.
func (s *Service) Run(ctx context.Context) {
	backoff := 2 * time.Second
	addr := net.JoinHostPort(s.cfg.Bridge.Host, strconv.Itoa(s.cfg.Bridge.Port))
	for {
		started := time.Now()
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		conn, err := s.dial(dctx, addr)
		cancel()
		if err == nil {
			s.log.Info("connected to bridge", "addr", addr, "transport", s.cfg.Bridge.Transport)
			err = s.session(ctx, conn)
		} else if errors.Is(err, esphomeapi.ErrPortInUse) {
			// Something else (Home Assistant, a second copy of this service) holds the panel's
			// serial line. Keep retrying, but say plainly why the alarm is offline.
			s.log.Error("bridge's serial proxy is held by another API client", "addr", addr)
		}
		s.mu.Lock()
		if s.alive {
			s.alive = false
			s.publishAvailability()
		}
		s.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		s.log.Warn("panel session ended", "err", err)
		if time.Since(started) > 5*time.Minute {
			backoff = 2 * time.Second // the session had been up a while: retry promptly
		}
		s.log.Info("reconnecting", "in", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, s.timing.ReconnectMax)
	}
}

// dial opens the serial line to the panel, over raw TCP or the bridge's encrypted ESPHome API.
func (s *Service) dial(ctx context.Context, addr string) (net.Conn, error) {
	if s.cfg.Bridge.Transport != config.TransportESPHomeAPI {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	key, err := base64.StdEncoding.DecodeString(s.sec.ESPHomeAPIKey)
	if err != nil {
		return nil, fmt.Errorf("ESPHOME_API_KEY: %w", err)
	}
	return esphomeapi.Dial(ctx, addr, key, s.cfg.Bridge.SerialProxy)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) session(ctx context.Context, conn net.Conn) error {
	if err := sleepCtx(ctx, s.timing.Settle); err != nil {
		conn.Close()
		return err
	}
	l := link.New(conn, s.timing.Link, s.onFrame)
	defer l.Close()
	s.mu.Lock()
	s.link = l
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.link = nil
		s.mu.Unlock()
	}()
	if err := s.setup(ctx, l); err != nil {
		return err
	}
	s.mu.Lock()
	s.alive = true
	s.publishAvailability()
	s.log.Info("session up: listening for events", "zones", len(s.zoneDetails))
	s.mu.Unlock()
	return s.driver(ctx, l)
}

func (s *Service) setup(ctx context.Context, l *link.Link) error {
	ok, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte(s.sec.UDLPassword))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("login refused: check the UDL password")
	}
	data, err := l.Request(ctx, link.Normal, connect.CmdGetPanelIdentification, nil)
	if err != nil {
		return err
	}
	info := connect.ParseIdentification(data)
	s.mu.Lock()
	s.info = &info
	s.areaBytes = max(areaBytes[info.Zones], 1)
	size := s.areaBytes
	known := len(s.zoneDetails) > 0
	s.mu.Unlock()
	s.log.Info("panel", "model", info.Model, "zones", info.Zones, "firmware", info.Firmware)
	events := connect.EventsZone | connect.EventsArea | connect.EventsOutput | connect.EventsUser | connect.EventsLog
	if ok, err := l.Acked(ctx, link.Normal, connect.CmdSetEventMessages, []byte{byte(events), byte(events >> 8)}); err != nil {
		return err
	} else if !ok {
		return errors.New("panel refused the event subscription")
	}
	if !known { // names and types only change in engineer programming
		details := map[int]connect.ZoneDetails{}
		for z := 1; z <= min(info.Zones, 255); z++ {
			data, err := l.Request(ctx, link.Normal, connect.CmdGetZoneDetails, []byte{byte(z)})
			if err != nil {
				return err
			}
			if d := connect.ParseZoneDetails(data, size); d.Used() {
				details[z] = d
				s.log.Info("zone", "zone", z, "name", d.Name, "type", connect.ZoneTypes[d.Type])
			}
		}
		s.mu.Lock()
		s.zoneDetails = details
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.announceAll()
	s.mu.Unlock()
	if err := s.refreshZones(ctx, l); err != nil {
		return err
	}
	if err := s.refreshAreas(ctx, l); err != nil {
		return err
	}
	s.refreshOutputs(ctx, l)
	return s.refreshPower(ctx, l)
}

// OutputLocations are the panel's own output locations (Connect's numbering, as
// OutputLocationName): panel and digi outputs, digi channels, Redcare, custom outputs 1-4, X-10.
const OutputLocations = 10

// refreshOutputs reads each of the panel's own output locations with Get Outputs, so they're
// known before the first OUTPUT message. In the firmware, Get Outputs' location numbers are the
// ten output bytes in the same order as OutputLocationName's names (checked on the panel
// 2026-12-09: a fresh read matched the last OUTPUT messages). A location the panel won't
// read stays unknown; nothing here stops the session.
func (s *Service) refreshOutputs(ctx context.Context, l *link.Link) {
	for loc := range OutputLocations {
		data, err := l.Request(ctx, link.Normal, connect.CmdGetOutputs, []byte{byte(loc)})
		// The firmware never NAKs locations 0-9, so a one-byte reply is always the state.
		if err != nil || len(data) != 1 {
			s.log.Debug("couldn't read an output location", "location", loc, "err", err, "reply", fmt.Sprintf("% x", data))
			continue
		}
		s.mu.Lock()
		if old, ok := s.outputs[loc]; !ok || old.Source != "message" || time.Since(old.At) > time.Minute {
			s.outputs[loc] = OutputState{loc, connect.OutputLocationName(loc), data[0], time.Now(), "read"}
		}
		s.mu.Unlock()
	}
}

func (s *Service) fetchUser(l *link.Link, user int) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := l.Request(ctx, link.Normal, connect.CmdGetUser, []byte{byte(user)})
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.fetching, user)
	if err != nil {
		s.log.Debug("couldn't read a user's name", "user", user, "err", err) // try again next time
		return
	}
	s.users[user] = connect.ParseUserName(data)
	s.log.Info("user name", "user", user, "name", s.users[user])
}

func (s *Service) refreshZones(ctx context.Context, l *link.Link) error {
	s.mu.Lock()
	n := min(s.info.Zones, 168) // the panel returns at most 168 per request
	s.mu.Unlock()
	states, err := l.Request(ctx, link.Normal, connect.CmdGetZoneState, []byte{1, byte(n)})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, raw := range states[:min(n, len(states))] {
		s.polledZone(i+1, connect.ZoneState(raw))
	}
	return nil
}

// refreshAreas reads the area states from the flags, in case an event was missed, and "ready".
func (s *Service) refreshAreas(ctx context.Context, l *link.Link) error {
	data, err := l.Request(ctx, link.Normal, connect.CmdGetAreaFlags, []byte{0, connect.AreaFlagCount})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	flags := connect.AreaFlags{Data: data, Size: s.areaBytes}
	if !flags.Complete() {
		s.log.Debug("short area flags reply: ignored", "bytes", len(data))
		return nil
	}
	s.areaFlags = &flags
	now := time.Now()
	for n := range s.areaState {
		if now.Sub(s.areaEventAt[n]) >= s.timing.EventPriority {
			s.setArea(n, flags.State(n), "flags")
		}
		ready := flags.Has(connect.FlagReady, n)
		if old, known := s.areaReady[n]; !known || old != ready {
			s.areaReady[n] = ready
			s.pub(fmt.Sprintf("%s/area/%d/ready", s.base, n), onOff(ready), true)
		}
	}
	return nil
}

func (s *Service) refreshPower(ctx context.Context, l *link.Link) error {
	data, err := l.Request(ctx, link.Normal, connect.CmdGetSystemPower, nil)
	if err != nil {
		return err
	}
	p, err := connect.ParsePower(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.power = &p
	s.powerRaw, s.powerAt = data, time.Now()
	s.pub(s.base+"/power", p, true)
	s.onPower(p)
	s.emit(Event{"type": "power", "panel_voltage": p.PanelVoltage, "battery_voltage": p.BatteryVoltage,
		"panel_current_ma": p.PanelCurrentMA, "battery_current_ma": p.BatteryCurrentMA, "mains": s.mains})
	return nil
}

func (s *Service) runCommand(ctx context.Context, l *link.Link, cmd Command) error {
	s.mu.Lock()
	delete(s.queued, cmd)
	now := time.Now()
	var last *done
	if d, ok := s.lastDone[cmd.Area]; ok {
		last = &d
	}
	if IsDuplicate(last, cmd.Action, now, s.timing.Duplicate) {
		s.log.Info("dropped: it already succeeded", "action", cmd.Action, "area", cmd.Area, "ago", now.Sub(last.at))
		s.mu.Unlock()
		return nil
	}
	mask := connect.AreaBitmap(cmd.Area, s.areaBytes)
	// Marked before sending: the panel's area event can arrive in the same read as its ACK.
	s.lastOwn[cmd.Area], s.ownBy[cmd.Area] = now, "Home Assistant"
	needsReset := s.areaState[cmd.Area] == "triggered" ||
		(s.areaFlags != nil && s.areaFlags.Has(connect.FlagResetRequired, cmd.Area))
	s.mu.Unlock()

	var ok bool
	var err error
	if cmd.Action == "arm_away" {
		ok, err = l.Acked(ctx, link.High, connect.CmdArmAreas, append([]byte{connect.ArmFull}, mask...))
	} else {
		// After an alarm the panel wants a reset before it will disarm.
		if needsReset {
			if r, err := l.Acked(ctx, link.High, connect.CmdResetAreas, mask); err != nil {
				return err
			} else if !r {
				s.log.Warn("reset refused; trying the disarm anyway", "area", cmd.Area)
			}
		}
		ok, err = l.Acked(ctx, link.High, connect.CmdDisarmAreas, mask)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok {
		s.log.Info("accepted", "action", cmd.Action, "area", cmd.Area)
		s.lastDone[cmd.Area] = done{cmd.Action, time.Now()}
	} else {
		delete(s.lastOwn, cmd.Area)
		s.log.Error("refused by the panel (a zone open, or already in that state?)", "action", cmd.Action, "area", cmd.Area)
	}
	return nil
}

// driver runs queued commands, re-reads the flags after events, and otherwise keeps the session
// alive and re-checks state every Idle.
func (s *Service) driver(ctx context.Context, l *link.Link) error {
	nextIdle := time.Now().Add(s.timing.Idle)
	nextPower := time.Now().Add(s.timing.Power)
	zonesNext := true
	for {
		s.mu.Lock()
		wakeAt := nextIdle
		if !s.flagsDue.IsZero() && s.flagsDue.Before(wakeAt) {
			wakeAt = s.flagsDue
		}
		s.mu.Unlock()
		timer := time.NewTimer(max(time.Until(wakeAt), 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-l.Done():
			timer.Stop()
			return l.Err()
		case cmd := <-s.commands:
			timer.Stop()
			if err := s.runCommand(ctx, l, cmd); err != nil {
				return err
			}
			nextIdle = time.Now().Add(s.timing.Idle)
			continue
		case <-s.wake:
			timer.Stop()
			continue
		case <-timer.C:
		}
		s.mu.Lock()
		flagsDue := !s.flagsDue.IsZero() && !time.Now().Before(s.flagsDue)
		if flagsDue {
			s.flagsDue = time.Time{}
		}
		s.mu.Unlock()
		var err error
		switch {
		case flagsDue:
			err = s.refreshAreas(ctx, l)
		case !time.Now().Before(nextIdle):
			if zonesNext {
				err = s.refreshZones(ctx, l)
			} else {
				err = s.refreshAreas(ctx, l)
			}
			zonesNext = !zonesNext
			if err == nil && !time.Now().Before(nextPower) {
				err = s.refreshPower(ctx, l)
				nextPower = time.Now().Add(s.timing.Power)
			}
			nextIdle = time.Now().Add(s.timing.Idle)
		}
		if err != nil {
			return err
		}
	}
}
