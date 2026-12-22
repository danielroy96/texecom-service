// The Connect session: dialling the bridge, logging in, and the loop that keeps it alive.

package panel

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/esphomeapi"
	"github.com/danielroy96/texecom-service/internal/link"
)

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
			// Changes can occur during even a brief outage. A previous session's
			// event must not override the first flag reading after reconnecting.
			clear(s.areaEventAt)
			s.publishAvailability()
			s.emit(s.statusLocked())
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
	ctx, cancel := context.WithCancel(ctx) // ends what runs behind the session with it
	defer cancel()
	s.mu.Lock()
	s.link = l
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.link = nil
		s.mu.Unlock()
	}()
	recheck, err := s.setup(ctx, l)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.alive = true
	s.publishAvailability()
	s.emit(s.statusLocked())
	s.log.Info("session up: listening for events", "zones", len(s.zoneDetails))
	info, size := *s.info, s.areaBytes
	s.mu.Unlock()
	go func() { // behind the session: Home Assistant needn't wait for either
		s.refreshOutputs(ctx, l)
		if recheck {
			s.recheckZones(ctx, l, info, size)
		}
	}()
	return s.driver(ctx, l)
}

// setup logs in and reads what a session needs. recheck: the zone details came from data_dir,
// so they should be read again behind the session (recheckZones).
func (s *Service) setup(ctx context.Context, l *link.Link) (recheck bool, err error) {
	ok, err := l.Acked(ctx, link.Normal, connect.CmdLogin, []byte(s.sec.UDLPassword))
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errors.New("login refused: check the UDL password")
	}
	data, err := l.Request(ctx, link.Normal, connect.CmdGetPanelIdentification, nil)
	if err != nil {
		return false, err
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
		return false, err
	} else if !ok {
		return false, errors.New("panel refused the event subscription")
	}
	if !known { // names and types only change in engineer programming
		details := s.loadZones(info)
		if details != nil {
			recheck = true
		} else {
			if details, err = s.readZoneDetails(ctx, l, link.Normal, info.Zones, size); err != nil {
				return false, err
			}
			s.saveZones(info, details)
		}
		s.mu.Lock()
		s.zoneDetails = details
		s.logZones()
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.announceAll()
	s.mu.Unlock()
	if err := s.refreshZones(ctx, l); err != nil {
		return false, err
	}
	if err := s.refreshAreas(ctx, l); err != nil {
		return false, err
	}
	return recheck, s.refreshPower(ctx, l)
}

// OutputLocations are the panel's own output locations (Connect's numbering, as
// OutputLocationName): panel and digi outputs, digi channels, Redcare, custom outputs 1-4, X-10.
const OutputLocations = 10

// refreshOutputs reads each of the panel's own output locations with Get Outputs, so they're
// known without waiting for an OUTPUT message. It runs just after a session comes up. In the firmware, Get Outputs' location numbers are the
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
	// A detector can change readiness without changing the arming state. Use the
	// flags we already read for MQTT, including areas not configured there.
	oldFlags := s.areaFlags
	s.areaFlags = &flags
	changed := false
	now := time.Now()
	for n := range s.areaState {
		if now.Sub(s.areaEventAt[n]) >= s.timing.EventPriority {
			before := s.areaState[n]
			s.setArea(n, flags.State(n), "flags")
			changed = changed || before != s.areaState[n]
		}
		ready := flags.Has(connect.FlagReady, n)
		if old, known := s.areaReady[n]; !known || old != ready {
			s.areaReady[n] = ready
			s.pub(fmt.Sprintf("%s/area/%d/ready", s.base, n), onOff(ready), true)
		}
	}
	if s.alive && oldFlags != nil {
		for n := 1; !changed && n <= s.areaCountLocked(); n++ {
			changed = flags.Has(connect.FlagReady, n) != oldFlags.Has(connect.FlagReady, n) ||
				flags.Has(connect.FlagResetRequired, n) != oldFlags.Has(connect.FlagResetRequired, n) ||
				(s.areaState[n] == "" && flags.State(n) != oldFlags.State(n))
		}
		if changed {
			s.emit(s.statusLocked())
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
	s.mu.Unlock()
	action := SentDisarm
	if cmd.Action == "arm_away" {
		action = SentArm
	}
	s.NoteCommand(Sent{Action: action, Areas: AreaBit(cmd.Area), By: "Home Assistant", At: now})

	var ok bool
	var err error
	if cmd.Action == "arm_away" {
		ok, err = l.Acked(ctx, link.High, connect.CmdArmAreas, append([]byte{connect.ArmFull}, mask...))
	} else {
		// After an alarm, a reset before the disarm, unless an engineer reset is due.
		if s.resetFirst(ctx, cmd.Area) {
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
