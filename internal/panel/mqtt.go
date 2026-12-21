// Home Assistant over MQTT: discovery, commands from its alarm panels and clock button, and alerts.

package panel

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/codeguard"
)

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
	for _, z := range s.usedZones() {
		s.announceZone(z)
	}
	s.announcePanel()
}

// usedZones are the zones Home Assistant gets: the panel's zones in use, and config.yml's.
func (s *Service) usedZones() []int {
	zones := map[int]bool{}
	for z := range s.cfg.Zones {
		zones[z] = true
	}
	for z := range s.zoneDetails {
		zones[z] = true
	}
	return slices.Sorted(maps.Keys(zones))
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
	s.announceWireless(z)
}

// A wireless device's own faults, each with an entity: the panel log's code, the object ID's
// suffix, what its name adds to the zone's, and the device class.
type wirelessEntity struct {
	code                int
	suffix, name, class string
}

var wirelessEntities = []wirelessEntity{
	{99, "battery", "battery", "battery"}, // on = low
	{97, "supervision", "supervision fault", "problem"},
}

// announceWireless gives a zone's wireless device its battery and supervision entities, or takes
// them away once it's known to have no device. They follow the conditions topic, which is
// retained, so a fault still shows after a restart.
func (s *Service) announceWireless(z int) {
	if !s.wireless[z] {
		if s.wirelessKnown {
			s.forgetWireless(z)
		}
		return
	}
	name, entityID := s.zoneName(z), s.cfg.Zones[z].EntityID
	for _, e := range wirelessEntities {
		cfg := map[string]any{
			"name": name + " " + e.name, "unique_id": fmt.Sprintf("texecom_zone_%03d_%s", z, e.suffix),
			"state_topic":    s.base + "/conditions",
			"value_template": fmt.Sprintf("{{ 'ON' if %d in value_json.wireless.%s else 'OFF' }}", z, e.suffix),
			"payload_on":     "ON", "payload_off": "OFF", "device_class": e.class, "entity_category": "diagnostic",
		}
		if entityID != "" {
			cfg["default_entity_id"] = entityID + "_" + e.suffix
		}
		s.entity("binary_sensor", fmt.Sprintf("zone_%03d_%s", z, e.suffix), cfg)
	}
}

func (s *Service) forgetWireless(z int) {
	for _, e := range wirelessEntities {
		s.broker.Publish(fmt.Sprintf("%s/binary_sensor/texecom/zone_%03d_%s/config", s.disco, z, e.suffix), nil, true)
	}
}

// SetWirelessZones says which zones have a wireless device, from the panel's settings.
func (s *Service) SetWirelessZones(zones []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := map[int]bool{}
	for _, z := range zones {
		set[z] = true
	}
	if s.wirelessKnown && maps.Equal(set, s.wireless) {
		return
	}
	s.wireless, s.wirelessKnown = set, true
	s.log.Info("wireless devices", "zones", zones)
	for _, z := range s.usedZones() {
		s.announceWireless(z)
	}
}

// forgetZone takes a zone that's no longer used off Home Assistant (unless config.yml names it).
func (s *Service) forgetZone(z int) {
	if _, named := s.cfg.Zones[z]; named {
		return
	}
	for _, id := range []string{"zone_%03d", "zone_%03d_tamper", "zone_%03d_fault"} {
		s.broker.Publish(fmt.Sprintf("%s/binary_sensor/texecom/%s/config", s.disco, fmt.Sprintf(id, z)), nil, true)
	}
	s.forgetWireless(z)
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
	s.entity("event", "code_lockout", map[string]any{
		"name": "Code lockout", "unique_id": "texecom_code_lockout",
		"default_entity_id": "event.alarm_code_lockout", "state_topic": s.base + "/security",
		"event_types": []string{"code_lockout"}, "icon": "mdi:lock-alert",
	})
	s.entity("event", "panel_log", map[string]any{
		"name": "Panel event", "unique_id": "texecom_panel_log",
		"default_entity_id": "event.alarm_panel_event", "state_topic": s.base + "/event",
		"event_types": EventTypes,
	})
	if s.SetClock == nil {
		// Removes the button if an earlier run announced it.
		s.pub(fmt.Sprintf("%s/button/texecom/set_clock/config", s.disco), "", true)
	} else {
		s.entity("button", "set_clock", map[string]any{
			"name": "Set panel clock", "unique_id": "texecom_set_clock",
			"default_entity_id": "button.alarm_set_clock", "command_topic": s.base + "/clock/set",
			"icon": "mdi:clock-check-outline", "entity_category": "config",
		})
	}
}

// CodeLockout reports that too many wrong codes have locked codes out: to Home Assistant (the
// Code lockout event entity, for an automation to notify someone) and on the gateway's events.
func (s *Service) CodeLockout(l codeguard.Lockout) {
	s.pub(s.base+"/security", map[string]any{"event_type": "code_lockout", "source": l.Name,
		"lockouts": l.Count, "seconds": int(l.For.Seconds()), "until": l.Until.UTC()}, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emit(Event{"type": "security", "what": "code_lockout", "source": l.Name, "lockouts": l.Count,
		"seconds": int(l.For.Seconds()), "until": l.Until.UTC()})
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
	if s.SetClock != nil {
		s.broker.Subscribe(s.base + "/clock/set")
	}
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
			// Missing from a copy an older version left.
			Wireless map[string][]int `json:"wireless"`
		}
		if json.Unmarshal(payload, &saved) == nil {
			s.RestoreConditions(saved.Mains, saved.Tampers, saved.Faults, saved.Wireless)
		}
		return
	}
	if topic == s.base+"/clock/set" {
		s.pressSetClock()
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
		if s.sec.AlarmCode == "" {
			s.log.Warn("disarm refused: ALARM_CODE isn't set", "area", area)
			return
		}
		res, _ := s.Guard.Check(func() (bool, error) {
			return subtle.ConstantTimeCompare([]byte(code), []byte(s.sec.AlarmCode)) == 1, nil
		})
		if !res.OK {
			s.log.Warn("disarm refused: wrong or missing code", "area", area, "locked_out", res.Locked)
			return
		}
	}
	s.Enqueue(Command{area, action})
}

// pressSetClock handles a press of Home Assistant's Set panel clock button: in the background,
// since setting the clock waits for a whole second and the MQTT client shouldn't, and one press
// at a time. SetClock itself refuses while any area is armed, arming, in entry or in alarm.
func (s *Service) pressSetClock() {
	if s.SetClock == nil {
		return
	}
	if !s.clockBusy.CompareAndSwap(false, true) {
		s.log.Info("already setting the panel's clock: ignoring the repeat press")
		return
	}
	go func() {
		defer s.clockBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.log.Info("Home Assistant asked to set the panel's clock")
		if err := s.SetClock(ctx); err != nil {
			s.log.Warn("couldn't set the panel's clock for Home Assistant", "err", err)
		}
	}()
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
