package memmap

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a panel firmware version. The panel reports it as the last word of its identification,
// e.g. "V6.06.02LS1" -> {Major: 6, Minor: 6, Patch: 2, LanguageSet: "LS1"}. The language-set suffix
// is kept but ignored when versions are compared.
type Version struct {
	Major, Minor, Patch int
	LanguageSet         string
}

// ParseVersion reads a firmware word like "V6.06.02LS1" or "V6.06.02". It wants at least a major
// and a minor; a missing patch is 0. ok is false when there's no version to parse.
func ParseVersion(s string) (v Version, ok bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "V")
	s = strings.TrimPrefix(s, "v")
	// Split off a trailing language-set suffix (the first char that isn't a digit or a dot).
	if i := strings.IndexFunc(s, func(r rune) bool { return r != '.' && (r < '0' || r > '9') }); i >= 0 {
		v.LanguageSet = s[i:]
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return Version{}, false
	}
	dst := []*int{&v.Major, &v.Minor, &v.Patch}
	for i := 0; i < len(parts) && i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return Version{}, false
		}
		*dst[i] = n
	}
	return v, true
}

// Compare orders versions by major, then minor, then patch (the language set is ignored).
func (v Version) Compare(o Version) int {
	switch {
	case v.Major != o.Major:
		return v.Major - o.Major
	case v.Minor != o.Minor:
		return v.Minor - o.Minor
	default:
		return v.Patch - o.Patch
	}
}

// SameSeries reports whether two versions share a major.minor (e.g. V6.06.02 and V6.06.03). A map
// verified on one patch of a series is trusted for the others: the test panel's V6.06.02 and the V6.06.03
// it was read from share their layout and protocol.
func (v Version) SameSeries(o Version) bool {
	return v.Major == o.Major && v.Minor == o.Minor
}

// String renders the version the way the panel prints it, "V6.06.02", with the language set (if
// any) appended.
func (v Version) String() string {
	return fmt.Sprintf("V%d.%02d.%02d%s", v.Major, v.Minor, v.Patch, v.LanguageSet)
}
