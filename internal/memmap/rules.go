package memmap

import "slices"

// Rules is what the panel's numbers mean for the service's own checks: which zone types stop an
// arm, which user options let a code disarm, which log events mean the settings changed. They live
// with the map so another model or firmware changes data here, not code in the API.
type Rules struct {
	// ExitRouteZoneTypes are the way out: open ones don't stop a full arm (Entry/Exit 1 and 2).
	ExitRouteZoneTypes []int
	// DetectionZoneTypes alarm when armed, so an open one stops an arm (Guard, Guard Access).
	DetectionZoneTypes []int
	// The user options (a users field and its bit, as Bitmask values) the code checks use.
	Disarming, Omitting, SetupUsers, Duress UserOption
	// StaleConfigLogCodes are log events after which cached config may be stale: installer
	// programming started or ended, a code changed, site data changed.
	StaleConfigLogCodes []int
	// OutsideChangeLogCodes are log events meaning the settings were changed outside the app (the
	// engineer left programming, site data changed by Wintex): a snapshot is due.
	OutsideChangeLogCodes []int
}

// UserOption is one bit of a users Bitmask field.
type UserOption struct {
	Field string
	Bit   int
}

// PremierElite are the Premier Elite's rules (INS176; log codes from the Connect protocol and the
// firmware's event table). Every map uses them so far.
var PremierElite = Rules{
	ExitRouteZoneTypes:    []int{1, 2},
	DetectionZoneTypes:    []int{3, 4},
	Disarming:             UserOption{"options_1", 2},
	Omitting:              UserOption{"options_1", 3},
	SetupUsers:            UserOption{"config", 5},
	Duress:                UserOption{"options_2", 7},
	StaleConfigLogCodes:   []int{58, 59, 84, 100},
	OutsideChangeLogCodes: []int{59, 100},
}

// RulesFor are a map's rules: the Premier Elite's when m is nil (no map for the panel yet).
func RulesFor(m *Map) Rules {
	if m == nil || m.Rules.ExitRouteZoneTypes == nil {
		return PremierElite
	}
	return m.Rules
}

func (r Rules) ExitRoute(zoneType int) bool { return slices.Contains(r.ExitRouteZoneTypes, zoneType) }
func (r Rules) Detection(zoneType int) bool { return slices.Contains(r.DetectionZoneTypes, zoneType) }
func (r Rules) StaleConfig(code int) bool   { return slices.Contains(r.StaleConfigLogCodes, code) }
func (r Rules) OutsideChange(code int) bool { return slices.Contains(r.OutsideChangeLogCodes, code) }
