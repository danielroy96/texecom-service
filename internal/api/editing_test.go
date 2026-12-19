package api_test

import "testing"

func TestEditingMetadataAndSchedule(t *testing.T) {
	r := start(t, true)
	_, schema := r.get(t, "/v1/schema")
	types := schema["walk_types"].([]any)
	if len(types) != 4 {
		t.Fatalf("unexpected walk types %v", types)
	}
	for i, v := range types {
		if v != float64(i+1) {
			t.Fatalf("unexpected walk types %v", types)
		}
	}
	for _, n := range []string{"0", "1", "2", "3", "4", "5"} {
		_, item := r.get(t, "/v1/config/users/"+n)
		if item["available"] != (n == "5") {
			t.Errorf("unexpected availability for user %s", n)
		}
	}
	for _, test := range []struct {
		path   string
		values map[string]any
		want   int
	}{
		{"zones/9", map[string]any{"wiring": 1}, 400},
		{"zones/9", map[string]any{"type": 15, "attributes_1": []int{1}}, 400},
		{"control_timers/1", map[string]any{"a_on": 1265}, 400},
		{"control_timers/1", map[string]any{"a_on": 0, "a_off": 905, "b_on": 2359}, 200},
		{"holidays/1", map[string]any{"day": 29, "month": 2, "year": 27}, 400},
		{"holidays/1", map[string]any{"day": 29, "month": 2, "year": 28}, 200},
		{"holidays/1", map[string]any{"year": 27}, 400},
		{"holidays/1", map[string]any{"day": 0, "month": 0, "year": 0}, 200},
	} {
		code, resp := r.call(t, "PATCH", "/v1/config/"+test.path, map[string]any{"values": test.values}, token)
		if code != test.want {
			t.Errorf("%s %v returned %d, want %d (%v)", test.path, test.values, code, test.want, resp["error"])
		}
	}
}
