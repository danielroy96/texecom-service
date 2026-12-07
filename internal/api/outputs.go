package api

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielroy96/texecom-service/internal/panel"
)

// The outputs and which are on (alarm roadmap 13): Wintex's "Zones & Outputs" status.
//
//	GET /v1/outputs
//
// The panel pushes an OUTPUT message (Connect message type 3) when an output location's outputs
// change: a bit per output. At the start of each session the service also reads the panel's own
// ten locations with Connect's Get Outputs (20, found in the firmware), so they're known before
// any message; each location says which ("source": "read" or "message"). Each output in the settings (its
// type from the outputs resource) is matched to its location and bit through the memory map's
// OutputBits, which are inferred. Switching PC Control outputs isn't built: their place in live
// memory on the Elite 64 isn't known.

type outputRow struct {
	Number   int        `json:"number"`
	Name     string     `json:"name"`
	Function any        `json:"function"`
	Group    any        `json:"group"`
	Location *int       `json:"location"`
	Bit      *int       `json:"bit"`
	On       *bool      `json:"on"`
	At       *time.Time `json:"at"`
}

type outputLocation struct {
	panel.OutputState
	Bits []int `json:"bits"` // which bits are on
}

func (s *Server) getOutputs(w http.ResponseWriter, r *http.Request) error {
	seen := s.panel.Outputs()
	locations := []outputLocation{}
	for _, o := range seen {
		var bits []int
		for b := range 8 {
			if o.State>>b&1 == 1 {
				bits = append(bits, b)
			}
		}
		locations = append(locations, outputLocation{o, bits})
	}
	slices.SortFunc(locations, func(a, b outputLocation) int { return a.Location - b.Location })
	out := map[string]any{"locations": locations, "outputs": []outputRow{}, "config_error": nil,
		"bits_mapped": false, "pc_control": false}

	m, err := s.memmap()
	if err != nil {
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	res, ok := m.Resource("outputs")
	if !ok {
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	items, err := s.configItems(r.Context(), "outputs")
	if err != nil {
		out["config_error"] = errText(err) // the states still show, without each output's type
	}
	rows := []outputRow{}
	for i := range res.Count {
		row := outputRow{Number: res.First + i, Name: "Output " + strconv.Itoa(res.First+i)}
		if i < len(res.Names) {
			row.Name = res.Names[i]
		}
		if v, ok := items[row.Number]; ok {
			row.Function, row.Group = v["function"], v["group"]
		}
		if i < len(m.OutputBits) && m.OutputBits[i].Location >= 0 {
			loc, bit := m.OutputBits[i].Location, m.OutputBits[i].Bit
			row.Location, row.Bit = &loc, &bit
			if o, ok := seen[loc]; ok {
				on, at := o.State>>bit&1 == 1, o.At
				row.On, row.At = &on, &at
			}
		}
		rows = append(rows, row)
	}
	out["outputs"] = rows
	writeJSON(w, http.StatusOK, out)
	return nil
}
