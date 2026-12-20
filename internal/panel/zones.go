package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Zone details (each zone's type, areas and name) take a Connect request a zone: about 0.33 s
// each on the test panel, so 21 s for an Elite 64's 64 zones, and the alarm is offline in Home
// Assistant until a session is up. They only change in engineer programming, so the last ones
// read are kept in data_dir: a session starts from them, reads them all again behind at low
// priority, and announces any change.

// ZonesFile is where the last zone details are kept, in data_dir.
const ZonesFile = "zones.json"

// savedZones is the file: the details, and the panel they were read from.
type savedZones struct {
	Model    string                      `json:"model"`
	Firmware string                      `json:"firmware"`
	Zones    int                         `json:"zones"`
	Details  map[int]connect.ZoneDetails `json:"details"`
}

func (s *Service) zonesPath() string {
	if s.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.DataDir, ZonesFile)
}

// loadZones gives the saved details, if they were read from a panel of this model, firmware and
// size; nil otherwise.
func (s *Service) loadZones(info connect.PanelInfo) map[int]connect.ZoneDetails {
	path := s.zonesPath()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("couldn't read the saved zone details", "err", err)
		}
		return nil
	}
	var saved savedZones
	if err := json.Unmarshal(data, &saved); err != nil {
		s.log.Warn("couldn't read the saved zone details", "err", err)
		return nil
	}
	if saved.Model != info.Model || saved.Firmware != info.Firmware || saved.Zones != info.Zones || saved.Details == nil {
		return nil
	}
	return saved.Details
}

func (s *Service) saveZones(info connect.PanelInfo, details map[int]connect.ZoneDetails) {
	path := s.zonesPath()
	if path == "" {
		return
	}
	data, err := json.Marshal(savedZones{Model: info.Model, Firmware: info.Firmware, Zones: info.Zones, Details: details})
	if err == nil {
		if err = os.WriteFile(path+".tmp", data, 0o600); err == nil {
			err = os.Rename(path+".tmp", path)
		}
	}
	if err != nil {
		s.log.Warn("couldn't save the zone details", "err", err)
	}
}

// readZoneDetails asks the panel for every zone's details: the zones in use.
func (s *Service) readZoneDetails(ctx context.Context, l *link.Link, p link.Priority, zones, areaBytes int) (map[int]connect.ZoneDetails, error) {
	details := map[int]connect.ZoneDetails{}
	for z := 1; z <= min(zones, 255); z++ {
		data, err := l.Request(ctx, p, connect.CmdGetZoneDetails, []byte{byte(z)})
		if err != nil {
			return nil, fmt.Errorf("zone %d details: %w", z, err)
		}
		if d := connect.ParseZoneDetails(data, areaBytes); d.Used() {
			details[z] = d
		}
	}
	return details, nil
}

// recheckZones reads the zone details again behind a session that started from saved ones, and
// announces what changed (made in programming while the service wasn't running).
func (s *Service) recheckZones(ctx context.Context, l *link.Link, info connect.PanelInfo, areaBytes int) {
	fresh, err := s.readZoneDetails(ctx, l, link.Low, info.Zones, areaBytes)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("couldn't check the saved zone details", "err", err)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if maps.Equal(fresh, s.zoneDetails) {
		return
	}
	for z := range s.zoneDetails {
		if _, used := fresh[z]; !used {
			s.forgetZone(z)
		}
	}
	s.zoneDetails = fresh
	s.logZones()
	s.announceAll()
	s.saveZones(info, fresh)
	s.log.Info("zone details changed since they were saved", "zones", len(fresh))
}

func (s *Service) logZones() {
	for z := 1; z <= 255; z++ {
		if d, ok := s.zoneDetails[z]; ok {
			s.log.Info("zone", "zone", z, "name", d.Name, "type", connect.ZoneTypes[d.Type])
		}
	}
}
