package memmap

// Match says how well a registered map fits the panel that's connected.
type Match int

const (
	MatchNone       Match = iota // no map for this model
	MatchCompatible              // same model, but a firmware the map wasn't verified on
	MatchExact                   // model and firmware series both verified
)

// registry holds every known map, each registered from its model's file.
var registry []*Map

func register(m *Map) {
	finish(m)
	registry = append(registry, m)
}

// Registered returns the known maps, for diagnostics and tests.
func Registered() []*Map { return registry }

// Resolve finds the best map for the model and firmware a panel reports, and how well it fits:
//   - MatchExact: a map for this model whose verified firmware is the same major.minor series.
//   - MatchCompatible: a map for this model, but a different (or unparseable) firmware series, so
//     its addresses aren't confirmed for this panel.
//   - MatchNone: no map for this model at all; the returned map is nil.
//
// An exact match is preferred over a compatible one even when the compatible map is seen first.
func Resolve(model, firmware string) (*Map, Match) {
	want, haveVer := ParseVersion(firmware)
	var compatible *Map
	for _, m := range registry {
		if m.Panel != model {
			continue
		}
		if mv, ok := ParseVersion(m.Firmware); haveVer && ok && want.SameSeries(mv) {
			return m, MatchExact
		}
		if compatible == nil {
			compatible = m
		}
	}
	if compatible != nil {
		return compatible, MatchCompatible
	}
	return nil, MatchNone
}

// For returns the map to use for a panel, or nil when none is verified for its model and firmware.
// Only an exact (verified-series) match is served: a same-model panel on an unverified firmware
// returns nil, so settings are withheld rather than decoded against addresses we haven't confirmed.
// Callers that want to serve a compatible map read-only can use Resolve and branch on the Match.
func For(model, firmware string) *Map {
	if m, q := Resolve(model, firmware); q == MatchExact {
		return m
	}
	return nil
}
