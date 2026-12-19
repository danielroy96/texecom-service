package api

import "testing"

func TestNeverOfferAnOccupiedOrUnknownSlot(t *testing.T) {
	v := map[string]any{"name": "", "code": false, "tag": false, "keyfob": false}
	if !availableUser(5, v) || availableUser(1, v) {
		t.Fatal("unexpected empty slot status")
	}
	for _, field := range []string{"code", "tag", "keyfob"} {
		v[field] = true
		if availableUser(5, v) {
			t.Errorf("ignored %s", field)
		}
		delete(v, field)
		if availableUser(5, v) {
			t.Errorf("unknown %s status", field)
		}
		v[field] = false
	}
}
