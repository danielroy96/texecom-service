package memmap

import "testing"

func TestFinishLinksAndRefs(t *testing.T) {
	for _, m := range Registered() {
		missing := 0
		for _, res := range m.Resources {
			for _, f := range res.Fields {
				if f.Ref == "" {
					missing++
					t.Errorf("%s: %s.%s has no manual reference", m.Panel, res.Key, f.Key)
				}
			}
		}
		zones, _ := m.Resource("zones")
		areasField, _ := zones.Field("areas")
		_, hasAreas := m.Resource("areas")
		if l := areasField.OptionNames[1]; hasAreas && l != (Link{"areas", 1, "name"}) {
			t.Errorf("%s: zone areas option A names %v", m.Panel, l)
		}
		attrs, _ := zones.Field("attributes_1")
		if attrs.OptionNames[4].Field != "part_arm_2" || attrs.OptionHelp[1] == "" {
			t.Errorf("%s: zone attributes 1 links %v", m.Panel, attrs.OptionNames)
		}
		areas, _ := m.Resource("areas")
		bell, _ := areas.Field("bell_delay")
		if hasAreas && bell.UsedIf == nil || bell.UsedIf.Field != "bell_timers" || bell.UsedIf.Equals != 0 || bell.Ref != "Area timers 5" {
			t.Errorf("%s: area bell delay used_if %v, ref %q", m.Panel, bell.UsedIf, bell.Ref)
		}
		typ, _ := zones.Field("type")
		for _, o := range typ.Options {
			if typ.OptionHelp[o.Value] == "" {
				t.Errorf("%s: zone type %d has no help", m.Panel, o.Value)
			}
		}
	}
}

// Each user preset reads back as its own user type.
func TestUserPresetsAreTheirTypes(t *testing.T) {
	users, _ := Elite64.Resource("users")
	if len(users.Presets) != 7 {
		t.Fatalf("%d presets", len(users.Presets))
	}
	for _, p := range users.Presets {
		if got := userType(p.Values); got != p.Name {
			t.Errorf("preset %s reads as %v", p.Name, got)
		}
	}
}

func TestKeypadMappingsFollowModel(t *testing.T) {
	for _, m := range Registered() {
		zones, _ := m.Resource("zones")
		keypads, _ := m.Resource("keypads")
		for _, key := range []string{"zone_1", "zone_2"} {
			f, ok := keypads.Field(key)
			if m.Panel == "Elite 640" {
				if ok {
					t.Errorf("%s: unexpected %s", m.Panel, key)
				}
				continue
			}
			if !ok || len(f.Options) != zones.Count+1 || len(f.OptionNames) != zones.Count || f.Options[0] != (Option{0, "Not mapped"}) {
				t.Errorf("%s: %s does not match %d zones", m.Panel, key, zones.Count)
				continue
			}
			if _, ok := f.OptionNames[0]; ok {
				t.Errorf("%s: zero has a zone link", m.Panel)
			}
			for n, opt := range f.Options[1:] {
				if opt.Value != n+1 || f.OptionNames[opt.Value] != (Link{"zones", n + 1, "name"}) {
					t.Errorf("%s: %s bad zone link for %v", m.Panel, key, opt)
				}
			}
		}
		for _, target := range [][2]string{{"keypads", "options"}, {"expanders", "aux_input"}} {
			r, _ := m.Resource(target[0])
			f, ok := r.Field(target[1])
			if !ok {
				t.Errorf("%s: missing %v", m.Panel, target)
				continue
			}
			for _, o := range f.Options {
				if f.OptionHelp[o.Value] == "" {
					t.Errorf("%s: %v missing help for %s", m.Panel, target, o.Label)
				}
			}
		}
	}
}

func TestPanelSettingsGuidance(t *testing.T) {
	for _, m := range Registered() {
		config, _ := m.Resource("system_config")
		for k, other := range map[string]string{"fob_pa_sound": "fob_pa", "fob_second_step": "fob_arming"} {
			f, ok := config.Field(k)
			if !ok {
				continue
			}
			if _, ok := config.Field(other); !ok || f.UsedWhen == nil || f.UsedWhen.Field != other || len(f.UsedWhen.In) != 1 || f.UsedWhen.In[0] != 1 {
				t.Errorf("%s: %s should depend on %s being enabled", m.Panel, k, other)
			}
		}
		options, _ := m.Resource("system_options")
		monitor, _ := options.Field("monitor_hardware")
		for _, o := range monitor.Options {
			if monitor.OptionHelp[o.Value] == "" {
				t.Errorf("%s: %s lacks a monitoring description", m.Panel, o.Label)
			}
		}
	}
	for k, want := range map[string]string{"part_arm_banner": "System text (5.3)", "location": "System text (5.3)", "part_arm_1": "Part arm text (5.3)", "custom_output_3": "Custom O/P text (5.3)", "pc_output_1": "PC output text (5.3)"} {
		if got := sectionRef("messages", k); got != want {
			t.Errorf("%s text menu: %q, want %q", k, got, want)
		}
	}
}
