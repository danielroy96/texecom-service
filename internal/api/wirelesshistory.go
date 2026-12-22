package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
)

// WirelessTiming is how often the wireless devices' signal and temperature are recorded.
type WirelessTiming struct {
	Check time.Duration // look whether a sample is due this often
	// Every is the time between samples while UDL is logged in anyway (someone has the dashboard
	// open, or a snapshot is being taken).
	Every time.Duration
	// Longest is the most time between samples: after it, one is taken even though it takes a UDL
	// login of its own, which can add a "Download Start" to the panel's log.
	Longest time.Duration
}

func DefaultWirelessTiming() WirelessTiming {
	return WirelessTiming{Check: time.Minute, Every: time.Hour, Longest: 6 * time.Hour}
}

// wirelessZones are the zones with a wireless device, from the zones' settings.
func wirelessZones(zones map[int]map[string]any) []int {
	var out []int
	for z := range zones {
		if wl, _ := zones[z]["wireless"].(bool); wl && z > 8 { // the first eight are always wired
			out = append(out, z)
		}
	}
	slices.Sort(out)
	return out
}

// RecordWireless keeps the wireless devices' signal and temperature over time until ctx ends. The
// reads are small (a few hundred bytes) and low priority, so nothing waits on them.
func (s *Server) RecordWireless(ctx context.Context, t WirelessTiming) {
	if s.Wireless == nil {
		return
	}
	tick := time.NewTicker(t.Check)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		wait := t.Longest
		if up, _ := s.mem.Status(); up {
			wait = t.Every
		}
		if time.Since(s.Wireless.Last()) < wait || !s.panel.Alive() {
			continue
		}
		if err := s.sampleWireless(ctx); err != nil && !errors.Is(err, context.Canceled) {
			s.log.Debug("no wireless sample: will try again", "err", err)
		}
	}
}

// sampleWireless reads every wireless device's signal and temperature now, and keeps them.
func (s *Server) sampleWireless(ctx context.Context) error {
	m, err := s.memmap()
	if err != nil {
		return err
	}
	if m.Ricochet.Devices.Stride == 0 {
		return nil // where this model keeps them isn't known
	}
	settings, err := s.shownItems(ctx, "zones")
	if err != nil {
		return err
	}
	zones := wirelessZones(settings)
	if len(zones) == 0 {
		return nil
	}
	blocks, _, err := s.receivers(ctx, m, link.Low)
	if err != nil {
		return err
	}
	radio, err := s.ricochet(ctx, m, zones, blocks, link.Low)
	if err != nil {
		return err
	}
	var reports []byte
	tbl, first, last := m.WirelessDiagnostics, zones[0], zones[len(zones)-1]
	if tbl.Stride > 0 {
		if reports, err = s.mem.Read(ctx, link.Low, tbl.Base+tbl.Stride*(first-9), tbl.Stride*(last-first+1), 0); err != nil {
			return err
		}
	}
	sample := history.WirelessSample{At: time.Now().UTC().Truncate(time.Second), Zones: map[int]history.WirelessReading{}}
	for _, z := range zones {
		st, ok := radio[z]
		// A device that's been silent for over an hour has nothing new to say: a gap, not its last
		// reading over again.
		if !ok || st.OverAnHour || st.LastMessageSeconds == nil {
			continue
		}
		var r history.WirelessReading
		if len(st.Signal) > 0 {
			weakest := slices.Min(st.Signal)
			r.Signal = &weakest
		}
		if at := tbl.Stride * (z - first); tbl.Stride > 0 && len(reports) >= at+tbl.Stride {
			r.Temperature = memmap.ReportTemperature(reports[at : at+tbl.Stride])
		}
		sample.Zones[z] = r
	}
	return s.Wireless.Add(sample)
}

// maxWirelessDays is the longest history one request gives: as long as it's kept.
const maxWirelessDays = int(history.WirelessKeep / (24 * time.Hour))

// wirelessHistory is GET /v1/diagnostics/wireless/history?days=30.
func (s *Server) wirelessHistory(w http.ResponseWriter, r *http.Request) error {
	days := 30
	if q := r.URL.Query().Get("days"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > maxWirelessDays {
			return httpError{http.StatusBadRequest, "days must be a number from 1 to " + strconv.Itoa(maxWirelessDays), nil}
		}
		days = n
	}
	out := map[string]any{"kept": s.Wireless != nil, "samples": []history.WirelessSample{}}
	if s.Wireless != nil {
		out["samples"] = s.Wireless.Since(time.Now().AddDate(0, 0, -days))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
