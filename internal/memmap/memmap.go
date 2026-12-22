// Package memmap describes where the panel keeps its settings in config memory, and turns
// those bytes into typed values and back.
//
// Every field has a status:
//   - verified: its address and meaning were checked against the real panel (by matching what
//     Connect reports, or text read on the keypad).
//   - derived: reused from a verified map for another model in the same layout family, where the
//     Wintex defaults put the field at the same address, but not checked on this model's panel.
//   - inferred: from the Elite 24 V4 layout in pialarm's Wintex captures, or from a pattern in
//     the dump that fits. Shown read-only until checked.
//
// Verified and derived fields can be written; inferred fields are read-only. A field with a Risk
// (the settings once kept no-touch) is written only when the change confirms it. Derived fields let the
// community exercise a model we can't test here, flagged in the schema as unverified.
//
// The schema is served at /v1/schema, so the dashboard builds its forms from it.
package memmap

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Kind string

const (
	Text    Kind = "text"    // ASCII, padded with spaces
	Enum    Kind = "enum"    // one of Options
	Int     Kind = "int"     // a number from Min to Max, little-endian
	Bool    Kind = "bool"    // one bit (Mask)
	Bitmask Kind = "bitmask" // a set of Options, one bit each (value = bit number + 1)
	Secret  Kind = "secret"  // a code, ID or password, as text ("" when none is set): apps hide it until asked
)

type Status string

const (
	Verified Status = "verified"
	Derived  Status = "derived"
	Inferred Status = "inferred"
)

type Option struct {
	Value int    `json:"value"`
	Label string `json:"label"`
}

type Field struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Help    string   `json:"help,omitempty"`
	Kind    Kind     `json:"kind"`
	Base    int      `json:"-"`
	Stride  int      `json:"-"`
	Size    int      `json:"size"` // bytes (text: characters)
	Mask    uint16   `json:"-"`    // Enum, Int, Bool within the bytes; 0 = all of them
	Options []Option `json:"options,omitempty"`
	Min     int      `json:"min,omitempty"`
	Max     int      `json:"max,omitempty"`
	Unit    string   `json:"unit,omitempty"`
	// Offset is added to an Int's stored value to give what the keypad shows (volume is stored
	// 0-7 and shown 1-8). Min and Max are in the shown values.
	Offset int    `json:"-"`
	Status Status `json:"status"`
	// Ref is where the manual (INS176) and the keypad menu describe the setting, with its option
	// number: "Area options 05", "System config 37".
	Ref string `json:"ref,omitempty"`
	// Section groups fields in the dashboard's editor ("Delays", "Bells"...).
	Section string `json:"section,omitempty"`
	// Addrs gives each item's address when they aren't evenly spaced (output banks), instead of
	// Base + i*Stride.
	Addrs []int `json:"-"`
	// DecodeFn decodes fields whose bytes need more than a mask (an output's function). Such
	// fields are read-only.
	DecodeFn func([]byte) any `json:"-"`
	// Derive computes a read-only value from the item's other fields (a user's type from their
	// options). Derived fields have no bytes of their own (Size 0) and are decoded last.
	Derive func(values map[string]any) any `json:"-"`
	// When limits the field to items where another field has a value: wiring only applies to
	// wired zones, device mode only to wireless ones.
	When *Condition `json:"when,omitempty"`
	// ExcludeWhen suppresses settings whose option meanings differ for these types.
	ExcludeWhen *OneOf `json:"exclude_when,omitempty"`
	// UsedWhen marks a field the panel only uses while another field of the same item has one of
	// some values (an area's exit delay with Timed exit or Deferred arming). Unlike When, the
	// field still shows and can be set: the app says it isn't used just now.
	UsedWhen *OneOf `json:"used_when,omitempty"`
	// Secret is how a Secret's bytes read and write as text.
	Secret *SecretText `json:"-"`
	// PanelLogin marks the password this service itself logs in to the panel with: a restore
	// writes it last, and only over the password in use now.
	PanelLogin bool `json:"-"`
	// ReadOnly keeps a verified field from being written: for settings whose change needs a
	// decision first.
	ReadOnly bool `json:"-"`
	// Risk says what a change could do that's hard to see or undo (cut remote access, lock out the
	// engineer, raise a tamper, start dialling). A write that changes a field with a Risk must
	// confirm it (the API's confirm_risk), so the app asks first and no script does it unasked.
	Risk string `json:"risk,omitempty"`
	// OptionHelp says what each option means, by value: a zone type's behaviour, an attribute's.
	OptionHelp map[int]string `json:"option_help,omitempty"`
	// OptionNames link options to the setting that names what they stand for, by value: area 1's
	// text for option A, part arm 2's text for Part 2 omit. The app shows the name with the label.
	OptionNames map[int]Link `json:"option_names,omitempty"`
	// UsedIf is a setting elsewhere that decides whether this one is used at all: an area's bell
	// delay only while System config 05 is Area bell time. The app says so beside the field.
	UsedIf *Elsewhere `json:"used_if,omitempty"`
	// Detail marks a field few people need (a record of what the keypad was last told): the app
	// keeps it out of the way.
	Detail bool `json:"detail,omitempty"`
}

// SecretText turns a Secret's bytes into text and back. Text gives "" when nothing is set. Bytes
// refuses text the panel couldn't have stored.
type SecretText struct {
	Text  func([]byte) string
	Bytes func(string) ([]byte, error)
}

// Holds reports whether b is text the panel could have stored, not blanked or other bytes.
func (t *SecretText) Holds(b []byte) bool {
	_, err := t.Bytes(t.Text(b))
	return err == nil && !allZero(b)
}

// Link points at a setting by resource, item number (as the panel numbers it) and field.
type Link struct {
	Resource string `json:"resource"`
	Number   int    `json:"number"`
	Field    string `json:"field"`
}

// Elsewhere is a condition on a setting in another resource: Link's field equals Equals.
type Elsewhere struct {
	Link
	Equals any `json:"equals"`
}

type Condition struct {
	Field  string `json:"field"`
	Equals any    `json:"equals"`
}

// OneOf: another field of the same item has one of these values.
type OneOf struct {
	Field string `json:"field"`
	In    []any  `json:"in"`
}

// Applies checks the resulting configuration, including any changes to the controlling field.
func (f Field) Applies(values map[string]any) bool {
	if c := f.When; c != nil && !Equal(values[c.Field], c.Equals) {
		return false
	}
	if c := f.ExcludeWhen; c != nil {
		return !slices.ContainsFunc(c.In, func(v any) bool { return Equal(values[c.Field], v) })
	}
	return true
}

// Addr is the field's address for item i (0-based).
func (f Field) Addr(i int) int {
	if f.Addrs != nil {
		return f.Addrs[i]
	}
	return f.Base + i*f.Stride
}

// Stored reports whether the field has bytes of its own (derived fields don't).
func (f Field) Stored() bool { return f.Derive == nil }

// Span is the [start, end) of the field's bytes across every item.
func (f Field) Span(count int) (int, int) {
	lo, hi := f.Addr(0), f.Addr(0)+f.Size
	for i := 1; i < count; i++ {
		lo, hi = min(lo, f.Addr(i)), max(hi, f.Addr(i)+f.Size)
	}
	return lo, hi
}

// Writable reports whether the API may change the field (writes also need gateway.writes on).
// Secrets aren't: a code has its own path (POST /v1/users/{n}/code), and a backup puts them back
// (Restorable).
func (f Field) Writable() bool {
	return (f.Status == Verified || f.Status == Derived) && !f.ReadOnly && f.Kind != Secret && f.DecodeFn == nil && f.Derive == nil
}

// Restorable reports whether a restore may put the field back: every writable field, and secrets
// whose address is as sure as a writable field's.
func (f Field) Restorable() bool {
	if f.Kind == Secret {
		return (f.Status == Verified || f.Status == Derived) && !f.ReadOnly && f.Secret != nil
	}
	return f.Writable()
}

type Resource struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
	First int    `json:"first"` // the number of item 0 as the panel shows it (zone 1, user 0)
	// Names, when set, name each item (outputs come in banks: "Digi output 3").
	Names  []string `json:"names,omitempty"`
	Fields []Field  `json:"fields"`
	// Presets are named sets of values an item can be given in one go (the keypad's user types),
	// for the app to offer. Applying one is an ordinary write of those fields.
	Presets []Preset `json:"presets,omitempty"`
}

// Preset is a named set of field values (the manual's name and description).
type Preset struct {
	Name   string         `json:"name"`
	Help   string         `json:"help"`
	Values map[string]any `json:"values"`
}

func (r Resource) Field(key string) (Field, bool) {
	for _, f := range r.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// Number converts between the panel's numbering and the 0-based item index.
func (r Resource) Index(number int) (int, bool) {
	i := number - r.First
	return i, i >= 0 && i < r.Count
}

// Log is one of the panel's event logs: a ring of fixed-size records and a pointer to the next
// one to be written (so also the oldest). With no pointer (0), the records are listed in slot
// order.
type Log struct {
	Key   string
	Label string
	// Pointer is where the panel keeps the slot it writes next (0: none known). PointerSize is
	// its width in bytes; 0 means 2.
	Pointer     int
	PointerSize int
	Base        int
	Entries     int
	RecordSize  int
	// Connect: the panel's Get Log Pointer and Get Log Events (Connect 15, 16) read this log, so
	// it can be read without a UDL login.
	Connect bool
	// HighAreas is where the panel keeps each entry's second area byte, a byte a slot, when it
	// stores it apart from the 8-byte record (the Elite 168). 0: none.
	HighAreas int
}

// Map is one panel model's layout.
type Map struct {
	// Rules are what its numbers mean for the service's checks (RulesFor; PremierElite if unset).
	Rules     Rules
	Panel     string     // the model, as Connect reports it
	Firmware  string     // the firmware it was checked on
	Resources []Resource // in display order
	Logs      []Log      // the first is the main (system) log
	// Display is where live memory (UDL R) holds the keypad screen: 32 characters, two lines.
	// 0 when not known.
	Display int
	// OutputBits says, for each item of the outputs resource, which Connect OUTPUT message
	// location and bit report it. Location -1: not known.
	OutputBits []OutputBit
	// WiredKeypads are the wired keypads' own screens in live memory (UDL R), 32 bytes each, in
	// keypad order. Only ones checked on a panel are listed.
	WiredKeypads []int
	// KeypadLEDs is where live memory holds the keypad's lights (one byte; display.LEDs). 0 when
	// not known.
	KeypadLEDs int
	// ConfigSize is how many bytes of config memory (UDL O/I) the model has: 32 KB on the Elite
	// 24/48/64, 64 KB on the 88/168, 256 KB on the 640 (the Wintex V6 default images' sizes).
	// 0 means DefaultConfigSize. Read it with ConfigBytes.
	ConfigSize int
	// Protected are secrets no field covers (the encryption key, module PINs): kept in snapshots and
	// Wintex exports, never written by the service.
	Protected [][2]int
	// Volatile are config ranges the panel changes by itself (live diagnostics), so config
	// snapshots leave them out, as they do the logs.
	Volatile [][2]int
	// LiveProtected are live-memory ranges never read out: where a code being typed at a keypad
	// can show.
	LiveProtected [][2]int
	// WirelessDiagnostics is where config memory holds what the Ricochet receiver last reported
	// about each device, a record per device: a length byte, then that many bytes the panel stores
	// without reading (it only serves them to UDL). Not decoded: served raw.
	WirelessDiagnostics Table
	// Ricochet is where live memory holds each wireless device's state (ricochet.go).
	Ricochet RicochetLive
	// Network is where live memory holds the wired keypads' and expanders' status (network.go).
	Network NetworkLive
}

// OutputBit is where an output's state arrives: a Connect output location, and its bit there.
type OutputBit struct {
	Location int `json:"location"`
	Bit      int `json:"bit"`
}

// Table is a run of fixed-size records: record n (from 1) is at Base + Stride*(n-1).
type Table struct {
	Base, Stride int
}

func (m *Map) Log(key string) (Log, bool) {
	for _, l := range m.Logs {
		if l.Key == key {
			return l, true
		}
	}
	return Log{}, false
}

func (m *Map) Resource(key string) (Resource, bool) {
	for _, r := range m.Resources {
		if r.Key == key {
			return r, true
		}
	}
	return Resource{}, false
}

// DefaultConfigSize is the Elite 64's config memory: 32 KB.
const DefaultConfigSize = 0x8000

// ConfigBytes is the size of the model's config memory: what a full read (a snapshot) covers.
func (m *Map) ConfigBytes() int {
	if m == nil || m.ConfigSize <= 0 {
		return DefaultConfigSize
	}
	return m.ConfigSize
}

// SecretRanges are the [start, end) addresses of every secret: each item's secret fields, and Protected.
func (m *Map) SecretRanges() [][2]int {
	out := slices.Clone(m.Protected)
	for _, r := range m.Resources {
		for _, f := range r.Fields {
			if f.Kind == Secret {
				for i := range r.Count {
					out = append(out, [2]int{f.Addr(i), f.Addr(i) + f.Size})
				}
			}
		}
	}
	return out
}

// MissingSecrets are the secret ranges image holds only zeros in. The panel never stores a secret
// that way (no code is FF EE DD, no tag FF FF FF FF, a blank password spaces), so zeros mean the
// image was made without it: a snapshot or Wintex export from before they were kept (2026-12-22), or
// a range in gateway.protected. Taking them for "none set" would clear every code on the panel, so
// a comparison must always leave these out.
func (m *Map) MissingSecrets(image []byte) [][2]int {
	var out [][2]int
	for _, r := range m.SecretRanges() {
		if r[0] >= len(image) || allZero(image[r[0]:min(r[1], len(image))]) {
			out = append(out, r)
		}
	}
	return out
}

// HasSecrets reports whether image was made with the codes, tags and UDL password in it: whether
// sending the whole of it to a panel would keep them. Only fields whose place is certain count.
func (m *Map) HasSecrets(image []byte) bool {
	for _, r := range m.Resources {
		for _, f := range r.Fields {
			if f.Kind != Secret || !f.Restorable() {
				continue
			}
			found := false
			for i := range r.Count {
				a := f.Addr(i)
				found = found || a+f.Size <= len(image) && !allZero(image[a:a+f.Size])
			}
			if !found {
				return false
			}
		}
	}
	return true
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------- values

var ErrInvalid = errors.New("invalid value")

func (f Field) raw(b []byte) uint16 {
	var v uint16
	if f.Size == 1 {
		v = uint16(b[0])
	} else {
		v = binary.LittleEndian.Uint16(b)
	}
	return v
}

func (f Field) mask() uint16 {
	if f.Mask != 0 {
		return f.Mask
	}
	if f.Size == 1 {
		return 0xFF
	}
	return 0xFFFF
}

func shift(mask uint16) int {
	n := 0
	for mask&1 == 0 && n < 16 {
		mask >>= 1
		n++
	}
	return n
}

// Decode turns the field's bytes into a JSON value.
func (f Field) Decode(b []byte) any {
	if f.DecodeFn != nil {
		return f.DecodeFn(b)
	}
	switch f.Kind {
	case Text:
		s := strings.Map(func(r rune) rune {
			if r < 0x20 || r > 0x7E {
				return ' '
			}
			return r
		}, string(b))
		return strings.TrimRight(s, " ")
	case Secret:
		return f.Secret.Text(b)
	case Bool:
		return f.raw(b)&f.mask() != 0
	case Bitmask:
		v, set := f.raw(b)&f.mask(), []int{}
		for _, o := range f.Options {
			if v&(1<<(o.Value-1)) != 0 {
				set = append(set, o.Value)
			}
		}
		return set
	default: // Enum, Int
		m := f.mask()
		return int(f.raw(b)&m)>>shift(m) + f.Offset
	}
}

// Encode returns the field's new bytes, given its current ones (bits outside Mask are kept).
func (f Field) Encode(current []byte, value any) ([]byte, error) {
	if f.DecodeFn != nil || f.Derive != nil {
		return nil, fmt.Errorf("%w: %s can't be written", ErrInvalid, f.Key)
	}
	out := slices.Clone(current)
	put := func(v uint16) {
		m := f.mask()
		v = f.raw(current)&^m | v&m
		if f.Size == 1 {
			out[0] = byte(v)
		} else {
			binary.LittleEndian.PutUint16(out, v)
		}
	}
	switch f.Kind {
	case Text:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s must be text", ErrInvalid, f.Key)
		}
		if len(s) > f.Size {
			return nil, fmt.Errorf("%w: %s is at most %d characters", ErrInvalid, f.Key, f.Size)
		}
		for _, r := range s {
			if r < 0x20 || r > 0x7E {
				return nil, fmt.Errorf("%w: %s can only use plain ASCII letters, digits and symbols", ErrInvalid, f.Key)
			}
		}
		return []byte(s + strings.Repeat(" ", f.Size-len(s))), nil
	case Secret:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s must be text", ErrInvalid, f.Key)
		}
		b, err := f.Secret.Bytes(s)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, f.Key, err)
		}
		return b, nil
	case Bool:
		b, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("%w: %s must be true or false", ErrInvalid, f.Key)
		}
		if b {
			put(f.mask())
		} else {
			put(0)
		}
	case Bitmask:
		list, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: %s must be a list", ErrInvalid, f.Key)
		}
		var v uint16
		for _, item := range list {
			n, ok := asInt(item)
			if !ok || !f.hasOption(n) {
				return nil, fmt.Errorf("%w: %s can't include %v", ErrInvalid, f.Key, item)
			}
			v |= 1 << (n - 1)
		}
		put(v)
	case Enum, Int:
		n, ok := asInt(value)
		if !ok {
			return nil, fmt.Errorf("%w: %s must be a whole number", ErrInvalid, f.Key)
		}
		if f.Kind == Enum && !f.hasOption(n) {
			return nil, fmt.Errorf("%w: %d isn't an option for %s", ErrInvalid, n, f.Key)
		}
		if f.Unit == "hhmm" && n%100 >= 60 {
			return nil, fmt.Errorf("%w: minutes must be between 00 and 59", ErrInvalid)
		}
		if f.Kind == Int && (n < f.Min || n > f.Max) {
			return nil, fmt.Errorf("%w: %s must be %d to %d", ErrInvalid, f.Key, f.Min, f.Max)
		}
		put(uint16(n-f.Offset) << shift(f.mask()))
	default:
		return nil, fmt.Errorf("%w: %s can't be written", ErrInvalid, f.Key)
	}
	return out, nil
}

func (f Field) hasOption(n int) bool {
	return slices.ContainsFunc(f.Options, func(o Option) bool { return o.Value == n })
}

// asInt accepts JSON numbers (float64) that are whole.
func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	case int:
		return n, true
	}
	return 0, false
}

// Equal compares decoded values (as they come from JSON or Decode).
func Equal(a, b any) bool {
	na, aok := asInt(a)
	nb, bok := asInt(b)
	if aok && bok {
		return na == nb
	}
	la, aok := a.([]int)
	if aok {
		lb, ok := toInts(b)
		return ok && slices.Equal(sorted(la), sorted(lb))
	}
	lb, bok := b.([]int)
	if bok {
		la, ok := toInts(a)
		return ok && slices.Equal(sorted(la), sorted(lb))
	}
	return a == b
}

func toInts(v any) ([]int, bool) {
	switch l := v.(type) {
	case []int:
		return l, true
	case []any:
		out := make([]int, 0, len(l))
		for _, x := range l {
			n, ok := asInt(x)
			if !ok {
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	}
	return nil, false
}

func sorted(l []int) []int {
	c := slices.Clone(l)
	slices.Sort(c)
	return c
}

// LogRanges are the [start, end) addresses of the logs and their pointers, and the other
// ranges the panel changes by itself (Volatile): config snapshots leave them out.
// PointerLen is the width of the log's pointer in bytes.
// EntrySize is the bytes Connect's Get Log Events returns an entry, and what a record decodes
// from: the stored record, and its second area byte where the panel keeps that apart (the Elite
// 168's firmware appends it: 9 bytes). The Elite 640 serves its 16-byte records as stored.
func (l Log) EntrySize() int {
	if l.HighAreas != 0 {
		return l.RecordSize + 1
	}
	return l.RecordSize
}

func (l Log) PointerLen() int {
	if l.PointerSize == 0 {
		return 2
	}
	return l.PointerSize
}

// codeSlots are the live-memory ranges a typed code shows in: the 8 code-entry bytes at off in
// each of n keypad sessions, stride bytes apart from base, and in the wired keypads' block straight
// after them. On the Elite 64 the sessions are at 0x0C74 (0x82 bytes each, 4 of them: the firmware
// loops over them, e.g. 0xF3048) and the wired keypads' block at 0x0E7C (main sets the session
// pointer 0x0EFE to it), so the slots are 0x0C9F (the virtual keypad's, found on the panel),
// 0x0D21, 0x0DA3, 0x0E25 and 0x0EA7. The firmware's code-entry routine (0xCB13E) reads them at +0x2B.
func codeSlots(base, stride, n, off int) [][2]int {
	out := make([][2]int, 0, n+1)
	for i := range n + 1 {
		a := base + i*stride + off
		out = append(out, [2]int{a, a + 8})
	}
	return out
}

func (m *Map) LogRanges() [][2]int {
	out := slices.Clone(m.Volatile)
	for _, l := range m.Logs {
		out = append(out, [2]int{l.Base, l.Base + l.Entries*l.RecordSize})
		if l.HighAreas != 0 {
			out = append(out, [2]int{l.HighAreas, l.HighAreas + l.Entries})
		}
		if l.Pointer != 0 {
			out = append(out, [2]int{l.Pointer, l.Pointer + l.PointerLen()})
		}
	}
	return out
}
