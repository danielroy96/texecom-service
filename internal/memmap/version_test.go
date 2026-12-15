package memmap_test

import (
	"testing"

	"github.com/danielroy96/texecom-service/internal/memmap"
)

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in          string
		ok          bool
		maj, mi, pa int
		lang        string
	}{
		{"V6.06.02LS1", true, 6, 6, 2, "LS1"},
		{"V6.06.03LS1", true, 6, 6, 3, "LS1"},
		{"V6.06.02", true, 6, 6, 2, ""},
		{"v6.06.02", true, 6, 6, 2, ""},
		{"6.06.02", true, 6, 6, 2, ""},
		{"V10.5", true, 10, 5, 0, ""},
		{"", false, 0, 0, 0, ""},
		{"V6", false, 0, 0, 0, ""},
		{"Elite", false, 0, 0, 0, ""},
	}
	for _, c := range cases {
		v, ok := memmap.ParseVersion(c.in)
		if ok != c.ok {
			t.Errorf("ParseVersion(%q) ok = %v, want %v", c.in, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if v.Major != c.maj || v.Minor != c.mi || v.Patch != c.pa || v.LanguageSet != c.lang {
			t.Errorf("ParseVersion(%q) = %+v, want %d.%d.%d %q", c.in, v, c.maj, c.mi, c.pa, c.lang)
		}
	}
}

func TestVersionCompareAndSeries(t *testing.T) {
	v662 := memmap.Version{Major: 6, Minor: 6, Patch: 2}
	v663 := memmap.Version{Major: 6, Minor: 6, Patch: 3}
	v670 := memmap.Version{Major: 6, Minor: 7, Patch: 0}
	v500 := memmap.Version{Major: 5, Minor: 0, Patch: 0}

	if v662.Compare(v663) >= 0 || v663.Compare(v662) <= 0 {
		t.Error("V6.06.02 should order before V6.06.03")
	}
	if v662.Compare(v662) != 0 {
		t.Error("equal versions should compare 0")
	}
	if v662.Compare(v500) <= 0 {
		t.Error("V6 should order after V5")
	}
	if !v662.SameSeries(v663) {
		t.Error("V6.06.02 and V6.06.03 should be the same series")
	}
	if v662.SameSeries(v670) {
		t.Error("V6.06 and V6.07 should not be the same series")
	}
	// The language set does not affect comparison.
	a := memmap.Version{6, 6, 2, "LS1"}
	b := memmap.Version{6, 6, 2, "LS2"}
	if a.Compare(b) != 0 || !a.SameSeries(b) {
		t.Error("language set should not affect ordering")
	}
}

func TestVersionString(t *testing.T) {
	v, _ := memmap.ParseVersion("V6.06.02LS1")
	if got := v.String(); got != "V6.06.02LS1" {
		t.Errorf("String() = %q, want V6.06.02LS1", got)
	}
}

func TestResolveAndFor(t *testing.T) {
	// The Elite 64 map is registered and verified on V6.06.02.
	model := memmap.Elite64.Panel

	// Same series (the patch the map was read from) is an exact match.
	if m, q := memmap.Resolve(model, "V6.06.03LS1"); q != memmap.MatchExact || m != memmap.Elite64 {
		t.Errorf("V6.06.03 should resolve exact to Elite64, got %v %v", m, q)
	}
	if memmap.For(model, "V6.06.02LS1") != memmap.Elite64 {
		t.Error("For should serve Elite64 on its verified series")
	}

	// A different series is same-model-but-unverified: compatible from Resolve, nil from For.
	m, q := memmap.Resolve(model, "V6.07.00")
	if q != memmap.MatchCompatible || m != memmap.Elite64 {
		t.Errorf("V6.07.00 should resolve compatible to Elite64, got %v %v", m, q)
	}
	if memmap.For(model, "V6.07.00") != nil {
		t.Error("For should withhold a map on an unverified firmware series")
	}

	// An unknown model has no map.
	if m, q := memmap.Resolve("Elite 128", "V6.06.02"); q != memmap.MatchNone || m != nil {
		t.Errorf("unknown model should resolve to none, got %v %v", m, q)
	}
	if memmap.For("Elite 128", "V6.06.02") != nil {
		t.Error("For should return nil for an unknown model")
	}
}
