package memmap

import (
	"fmt"
	"strings"
)

// finish fills in what every map shares once its resources are built: the manual's section for
// fields with no reference of their own, the names options stand for (areas, part arms), and the
// settings that decide whether others are used. register calls it.
func finish(m *Map) {
	zones, hasZones := m.Resource("zones")
	areaCount := 0
	if res, ok := m.Resource("areas"); ok {
		areaCount = res.Count
	}
	for ri := range m.Resources {
		res := &m.Resources[ri]
		fields := make([]Field, len(res.Fields)) // fields can be shared with the map derived from
		copy(fields, res.Fields)
		res.Fields = fields
		for fi := range res.Fields {
			f := &res.Fields[fi]
			if f.Ref == "" {
				f.Ref = sectionRef(res.Key, f.Key)
			}
			// INS176 5.4: each keypad input maps to a system zone or
			// to zero. Build these lists after deriving the panel's capacity.
			if res.Key == "keypads" && (f.Key == "zone_1" || f.Key == "zone_2") && hasZones {
				f.Options = []Option{{0, "Not mapped"}}
				f.OptionNames = make(map[int]Link, zones.Count)
				for i := range zones.Count {
					n := zones.First + i
					f.Options = append(f.Options, Option{n, fmt.Sprintf("Zone %d", n)})
					f.OptionNames[n] = Link{"zones", n, "name"}
				}
			}
			if f.OptionNames == nil && areaCount > 0 && areaLetters(f.Options, areaCount) {
				f.OptionNames = map[int]Link{}
				for _, o := range f.Options {
					f.OptionNames[o.Value] = Link{"areas", o.Value, "name"}
				}
			}
			if u, ok := usedIf[res.Key+"."+f.Key]; ok && f.UsedIf == nil {
				u := u
				f.UsedIf = &u
			}
		}
	}
}

// areaLetters: options that are the areas by letter (A, B...), as areas() makes them.
func areaLetters(opts []Option, areas int) bool {
	if len(opts) == 0 || len(opts) > areas {
		return false
	}
	for i, o := range opts {
		if o.Value != i+1 || o.Label != areaLabel(i) {
			return false
		}
	}
	return true
}

func areaLabel(i int) string { return areas(i + 1)[i].Label }

// usedIf: settings only used while another (on another page) has a value.
var usedIf = map[string]Elsewhere{
	"system_timers.test_call":            {Link{"system_config", 1, "test_call"}, 0},
	"areas.bell_delay":                   {Link{"system_config", 1, "bell_timers"}, 0},
	"areas.bell_duration":                {Link{"system_config", 1, "bell_timers"}, 0},
	"system_timers.global_bell_delay":    {Link{"system_config", 1, "bell_timers"}, 1},
	"system_timers.global_bell_duration": {Link{"system_config", 1, "bell_timers"}, 1},
}

// areaTimers are Area Programming's timers by number (INS176 5.2).
var areaTimers = map[string]int{"exit_time": 1, "entry_time": 2, "entry_2_time": 3, "second_entry_time": 4,
	"bell_delay": 5, "bell_duration": 6, "comms_delay": 7, "part_bell_delay": 8}

// manualSections: where INS176's programming chapter covers each resource, for settings with no
// option number of their own.
var manualSections = map[string]string{
	"zones": "Zone setup (5.1)", "areas": "Area programming (5.2)", "suites": "Area programming (5.2)",
	"messages": "System text (5.3)", "holidays": "Global options (5.3)", "control_timers": "Global options (5.3)",
	"keypads": "Keypad setup (5.4)", "expanders": "Expander setup (5.5)", "outputs": "System outputs (5.6)",
	"comms": "UDL & digi options (5.7)", "arcs": "UDL & digi options (5.7)",
	"zone_reports": "UDL & digi options (5.7)", "event_reports": "UDL & digi options (5.7)",
	"users": "Setup users (5.8)", "wireless": "Ricochet learn (5.11)",
}

func sectionRef(resource, field string) string {
	if n, ok := areaTimers[field]; ok && resource == "areas" {
		return fmt.Sprintf("Area timers %d", n)
	}
	if resource == "messages" {
		// INS176 §5.3. The text editors are under Global Options, even
		// where the resulting label is used in a different menu.
		switch field {
		case "part_arm_1", "part_arm_2", "part_arm_3":
			return "Part arm text (5.3)"
		}
		if strings.HasPrefix(field, "custom_") {
			return "Custom O/P text (5.3)"
		}
		if strings.HasPrefix(field, "pc_") {
			return "PC output text (5.3)"
		}
	}
	return manualSections[resource]
}
