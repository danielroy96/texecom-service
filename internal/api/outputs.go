package api

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/panel"
)

// The outputs and which are on: Wintex's "Zones & Outputs" status.
//
//	GET /v1/outputs
//
// The panel pushes an OUTPUT message (Connect message type 3) when an output location's outputs
// change: a bit per output. At the start of each session the service also reads the panel's own
// ten locations with Connect's Get Outputs (20, found in the firmware), so they're known before
// any message; each location says which ("source": "read" or "message"). Each output in the settings (its
// type from the outputs resource) is matched to its location and bit through the memory map's
// OutputBits, which are inferred.
//
// PC control outputs, 1-8, are bits the panel keeps in RAM (firmware 0x394E): an output
// set to the PC control type follows its bit. "pc_outputs" reads them fresh with Connect's
// command 18, each with its name (PC output text, 1-4) and the outputs that follow it. Behind
// gateway.control:
//
//	POST /v1/outputs/pc/{n}  {"on": true, "by": "<who>"}
//
// sends command 19 for that bit alone (connect.PCOutputsBody; the link refuses any other form)
// and reads the bits back: only the panel showing the change counts. The keypad's PC output menu,
// SMS control and Wintex switch the same bits.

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
		"bits_mapped": false, "pc_control": s.gw.Control, "pc_outputs": []pcOutput{}, "pc_error": nil,
		"control_timers": []controlTimer{}, "timers_error": nil}
	pcs := make([]pcOutput, connect.PCOutputs)
	for i := range pcs {
		pcs[i] = pcOutput{Number: i + 1, Name: "PC output " + strconv.Itoa(i+1), Outputs: []int{}}
	}
	if bits, err := s.panel.PCOutputs(r.Context(), link.Normal); err != nil {
		out["pc_error"] = errText(err)
	} else {
		for i := range pcs {
			on := bits>>i&1 == 1
			pcs[i].On = &on
		}
	}
	out["pc_outputs"] = pcs // the elements are filled in below, once the settings are read
	if msgs, err := s.shownItems(r.Context(), "messages"); err == nil {
		for i := range pcs {
			if t, ok := msgs[1][fmt.Sprintf("pc_output_%d", i+1)].(string); ok && strings.TrimSpace(t) != "" {
				pcs[i].Text = strings.TrimSpace(t)
			}
		}
	}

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
	items, err := s.shownItems(r.Context(), "outputs")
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
			if f, ok := v["function"].(string); ok {
				var n int
				if _, err := fmt.Sscanf(f, "PC control %d", &n); err == nil && n >= 1 && n <= len(pcs) {
					pcs[n-1].Outputs = append(pcs[n-1].Outputs, row.Number)
				}
			}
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
	out["pc_outputs"] = pcs
	timers, cfgErr, err := s.controlTimers(r.Context(), m, items, s.shownItems) // items may be nil: then no outputs listed
	if err == nil {
		err = cfgErr
	}
	if timers != nil {
		out["control_timers"] = timers
	}
	if err != nil {
		out["timers_error"] = errText(err)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// pcOutput is one PC control output: its bit's state (null if it couldn't be read), its PC output
// text, and the outputs set to follow it.
type pcOutput struct {
	Number  int    `json:"number"`
	Name    string `json:"name"`
	Text    string `json:"text,omitempty"`
	On      *bool  `json:"on"`
	Outputs []int  `json:"outputs"`
}

func (s *Server) setPCOutput(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Control {
		return httpError{http.StatusForbidden, "switching outputs from the app is turned off (gateway.control)", nil}
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > connect.PCOutputs {
		return httpError{http.StatusNotFound, "no such PC output (1-8)", nil}
	}
	var body struct {
		On *bool  `json:"on"`
		By string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.On == nil {
		return httpError{http.StatusBadRequest, `say "on": true or false`, nil}
	}
	on, by := *body.On, who(r, body.By)
	release, err := s.actions.try(r.Context(), "switching an output", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	s.panel.NoteCommand(panel.Sent{Action: panel.SentOutput, By: sender(r, body.By, "")})
	acked, err := s.panel.SetPCOutput(ctx, n, on)
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't send the command: " + err.Error(), nil}
	}
	if !acked {
		s.log.Warn("PC output from the app: the panel refused it", "output", n, "on", on, "by", by)
		return httpError{http.StatusConflict, "the panel refused to switch the PC output", map[string]any{"code": CodeRefused}}
	}
	bits, err := s.panel.PCOutputs(ctx, link.High)
	if err != nil || bits>>(n-1)&1 == 1 != on {
		s.log.Warn("PC output from the app: the panel didn't confirm it", "output", n, "on", on, "by", by, "err", err)
		return httpError{http.StatusConflict, "the panel took the command, but didn't show the PC output changed",
			map[string]any{"code": CodeNotConfirmed}}
	}
	s.log.Info("PC output switched from the app", "output", n, "on", on, "by", by)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "number": n, "on": on})
	return nil
}
