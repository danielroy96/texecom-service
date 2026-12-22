// What the gateway API asks of the panel: its state and events, and commands from the app.

package panel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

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
		ev := Event{"type": "log", "code": m.Code, "name": m.Name, "group": m.Group,
			"parameter": m.Parameter, "areas": m.Areas, "panel_time": m.Timestamp}
		if c, ok := s.sent.live(m, time.Now()); ok { // a command this service sent
			ev["from_app"] = true
			if c.By != "" {
				ev["app_user"] = c.By
			}
		}
		return ev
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

// areaSnapshot is shared by state reads and status events. The caller holds s.mu.
func (s *Service) areaSnapshot() map[int]any {
	areas := map[int]any{}
	for n := 1; n <= s.areaCountLocked(); n++ {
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
	return areas
}

// Status is the initial reading for a client following the link, readiness and faults.
// A connection to the gateway can outlive the panel connection itself.
func (s *Service) Status() Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *Service) statusLocked() Event {
	return Event{"type": "status", "link": s.alive, "areas": s.areaSnapshot(), "conditions": s.conditions()}
}

// Snapshot is everything the service knows about the panel, for GET /v1/state.
func (s *Service) Snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	return map[string]any{"link": s.alive, "panel": s.info, "areas": s.areaSnapshot(), "zones": zones,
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
	return s.areaCountLocked()
}

func (s *Service) areaCountLocked() int {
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

// EngineerResetDue reports whether an area is waiting for an engineer or anti-code reset: its
// Reset Required (area flag 36, RAM 0x15B8). The panel sets that only from the engineer reset area
// options (alarms, confirmed, tamper, faults, No ATS and AC fail engineer reset: firmware 0xB86E2,
// 0xBCECA, 0xE4788, 0xE4D2E and others), and a code at a keypad resets only areas without it
// (0xC0FD5). Connect's reset doesn't check it (see ResetArea), so the service never sends one for
// such an area: that reset is for an engineer code or the anti-code at a keypad.
func EngineerResetDue(flags connect.AreaFlags, area int) bool {
	return flags.Has(connect.FlagResetRequired, area)
}

// Resettable reports whether a user may reset an area now, as a code at a keypad would: it's in
// alarm (the Alarm flag; a tamper or PA alarm, say, while unset) but not set, arming or in entry,
// and no engineer reset is due.
func Resettable(flags connect.AreaFlags, area int) bool {
	for _, f := range []int{connect.FlagEntry, connect.FlagSecondEntry, connect.FlagExit, connect.FlagArmed,
		connect.FlagFullArmed, connect.FlagPartArmed, connect.FlagPartArming, connect.FlagForceArmed} {
		if flags.Has(f, area) {
			return false
		}
	}
	return flags.Has(connect.FlagAlarm, area) && !EngineerResetDue(flags, area)
}

// ResetArea resets an area after an alarm (Connect's reset, as Home Assistant's disarm uses),
// returning whether the panel ACKed it. Callers check Resettable first. From the firmware, the
// handler (0xF9278) ACKs any non-empty area mask and calls the reset routine (0xF1306, source 7),
// which resets those areas that aren't armed and clears their Reset Required, logging the reset.
// Nothing checks for an engineer or anti-code reset, so this would reset an area waiting for one:
// callers check Resettable, which refuses those (EngineerResetDue).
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

// DisarmArea disarms one area for the gateway (after a reset if the area is in alarm, unless an
// engineer reset is due), as Home Assistant's disarm does. The caller has checked the user's code.
func (s *Service) DisarmArea(ctx context.Context, area int, by string) (bool, error) {
	return s.control(ctx, area, by, "disarm", func(l *link.Link, mask []byte) (bool, error) {
		if s.resetFirst(ctx, area) {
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

// PCOutputs reads the PC control outputs with Connect's command 18: bit n-1 is PC output n.
func (s *Service) PCOutputs(ctx context.Context, p link.Priority) (byte, error) {
	l := s.Link()
	if l == nil {
		return 0, ErrNoSession
	}
	data, err := l.Request(ctx, p, connect.CmdGetPCOutputs, nil)
	if err != nil {
		return 0, err
	}
	if len(data) != 2 { // a NAK is one byte
		return 0, fmt.Errorf("PC outputs reply % x", data)
	}
	return data[0], nil
}

// SetPCOutput turns PC control output n (1-8) on or off with Connect's command 19, leaving the
// others and the X-10 outputs alone, and reports whether the panel ACKed.
func (s *Service) SetPCOutput(ctx context.Context, n int, on bool) (bool, error) {
	l := s.Link()
	if l == nil {
		return false, ErrNoSession
	}
	if n < 1 || n > connect.PCOutputs {
		return false, fmt.Errorf("no such PC output %d", n)
	}
	return l.Acked(ctx, link.High, connect.CmdSetPCOutputs, connect.PCOutputsBody(n, on))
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

// resetFirst reports whether a disarm should send Connect's reset first: the area is in alarm
// and no engineer reset is due, as a code at a keypad resets on unsetting. Reset Required is read
// fresh, since Connect's reset would clear an engineer reset; if it can't be read, no reset (the
// firmware's disarm, command 8, doesn't need one). Called without s.mu held.
func (s *Service) resetFirst(ctx context.Context, area int) bool {
	s.mu.Lock()
	triggered := s.areaState[area] == "triggered"
	s.mu.Unlock()
	if !triggered {
		return false
	}
	flags, err := s.AreaFlagsNow(ctx, link.High)
	if err != nil {
		s.log.Warn("disarming without a reset: area flags unreadable", "area", area, "err", err)
		return false
	}
	if EngineerResetDue(flags, area) {
		s.log.Info("disarming without a reset: an engineer reset is due", "area", area)
		return false
	}
	return true
}
