package memmap

import "testing"

func TestFinishLinksAndRefs(t *testing.T) {
	for _, m := range Registered() {
		missing := 0
		for _, res := range m.Resources {
			for _, f := range res.Fields {
				if f.Ref == "" && res.Key != "messages" {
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
