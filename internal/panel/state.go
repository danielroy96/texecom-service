// The panel's state as Connect reports it (conditions, areas, zones, the log), published to
// Home Assistant.

package panel

import (
	"fmt"
	"slices"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

// ---------------------------------------------------------------------------- conditions

// RestoreConditions applies our retained copy, from before a restart, if nothing newer is known.
func (s *Service) RestoreConditions(mains *bool, tampers, faults []string, wireless map[string][]int) {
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
	for _, e := range wirelessEntities {
		for _, z := range wireless[e.suffix] {
			s.wirelessFaults[wirelessFault{e.code, z}] = true
		}
	}
	if s.mains == nil && mains != nil {
		s.mains = mains
	}
	s.log.Info("restored conditions", "tampers", sortedKeys(s.tampers), "faults", sortedKeys(s.faults))
	s.publishConditions()
}

func (s *Service) conditions() map[string]any {
	wireless := map[string][]int{} // the zones with each wireless fault, by number: names can change or repeat
	for _, e := range wirelessEntities {
		zones := []int{}
		for f := range s.wirelessFaults {
			if f.code == e.code {
				zones = append(zones, f.zone)
			}
		}
		slices.Sort(zones)
		wireless[e.suffix] = zones
	}
	return map[string]any{"mains": s.mains, "tampers": sortedKeys(s.tampers), "faults": sortedKeys(s.faults), "wireless": wireless}
}

func (s *Service) publishConditions() {
	s.pub(s.base+"/conditions", s.conditions(), true)
	if s.alive {
		s.emit(s.statusLocked())
	}
}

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

// wirelessFault is a fault only a wireless device logs (wirelessEntities), and its zone.
type wirelessFault struct{ code, zone int }

// onWirelessFault keeps a wireless device's fault by its zone.
func (s *Service) onWirelessFault(code, zone int, active bool) {
	// Its zone has a wireless device, then, even if the settings haven't said.
	if !s.wireless[zone] {
		s.wireless[zone] = true
		s.announceWireless(zone)
	}
	f := wirelessFault{code, zone}
	if s.wirelessFaults[f] == active {
		return
	}
	if active {
		s.wirelessFaults[f] = true
	} else {
		delete(s.wirelessFaults, f)
	}
	s.conditionsRestored = true // as setCondition
	s.publishConditions()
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
			if slices.ContainsFunc(wirelessEntities, func(e wirelessEntity) bool { return e.code == m.Code }) {
				s.onWirelessFault(m.Code, m.Parameter, active)
			}
		}
		if m.Code == 47 && active { // AC Fail; mains coming back shows in the power readings
			f := false
			s.mains = &f
		}
		s.setCondition(s.faults, name, active)
	}
}
