// Package api is the panel gateway: an HTTP API for texecom-dashboard.
//
// Every request except /healthz needs "Authorization: Bearer <GATEWAY_TOKEN>".
//
//	GET   /healthz                  {"ok": true, "link": bool}
//	GET   /v1/panel                 identity, link and UDL status, the memory map in use
//	GET   /v1/state                 areas, zones, users, power, conditions (Connect)
//	GET   /v1/events                server-sent events: zone, area, user, log, power
//	GET   /v1/schema                the memory map: resources, fields, options, writability
//	GET   /v1/config/{res}          every item of a resource, decoded (?fresh=1 skips the cache)
//	GET   /v1/config/{res}/{n}      one item
//	PATCH /v1/config/{res}/{n}      {"values": {...}, "expect": {...}}: change verified fields
//	GET   /v1/display               what the keypad shows: {"lines": [...], "raw", "source", "at"}
//	GET   /v1/display/stream        server-sent "display" events, read every second while watched
//	POST  /v1/keypad                {"key": "yes"}: press a key (gateway.keypad); Connect by default,
//	                                or "via": "udl" (with "keypad") for Wintex's way
//	GET   /v1/log[?log=key]         one of the panel's stored logs (schema "logs"), newest first
//	POST  /v1/raw/read              {"region", "address", "length"}: bytes, secrets zeroed
//
// Safety: secrets never leave the service (secret fields decode to "is it set"; raw reads zero
// them and the configured protected ranges). Writes need gateway.writes, go only to verified
// fields, and only when every area is disarmed; "expect" makes them conditional on what the
// panel holds, and every write is read back.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/display"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/panelmem"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// CacheAge is how long decoded config is served from the cache. Writes, and the panel logging
// a programming session or a site data change, clear it.
const CacheAge = time.Minute

// Panel is what the API needs from the panel service.
type Panel interface {
	Alive() bool
	Info() (connect.PanelInfo, bool)
	Snapshot() map[string]any
	Subscribe() (<-chan panel.Event, func())
	PanelIdle(ctx context.Context) (bool, error)
}

type Server struct {
	panel       Panel
	mem         *panelmem.Memory
	token       string
	writes      bool
	protected   [][2]int
	writeMu     sync.Mutex
	keypad      bool
	keyMu       sync.Mutex
	lastKey     time.Time
	udlRetryAt  time.Time    // keypresses: no UDL login attempt before then (guarded by keyMu)
	display     *display.Hub // the virtual keypad; nil when the panel can't be read (tests with a stub panel)
	keypadNames []string
	wiredMu     sync.Mutex
	wired       map[int]*display.Hub // the wired keypads' screens, by live memory address
	log         *slog.Logger
	// KeepAlive is the SSE comment interval.
	KeepAlive time.Duration
}

func New(p Panel, mem *panelmem.Memory, token string, gw config.Gateway) *Server {
	s := &Server{panel: p, mem: mem, token: token, writes: gw.Writes, keypad: gw.Keypad, protected: gw.Protected,
		keypadNames: gw.KeypadNames, wired: map[int]*display.Hub{},
		log: slog.With("component", "api"), KeepAlive: 15 * time.Second}
	if l, ok := p.(display.Linker); ok {
		addr := func() int {
			if info, ok := p.Info(); ok {
				if m := memmap.For(info.Model); m != nil {
					return m.Display
				}
			}
			return 0
		}
		s.display = display.NewHub(display.NewReader(l, mem, addr), time.Second)
	}
	return s
}

// WatchChanges clears the config cache when the panel logs that its settings may have changed.
func (s *Server) WatchChanges(ctx context.Context) {
	events, stop := s.panel.Subscribe()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			if ev["type"] == "log" {
				switch ev["code"] {
				case 58, 59, 100: // installer programming start/end, site data changed
					s.mem.Invalidate()
				}
			}
		}
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "link": s.panel.Alive()})
	})
	auth := func(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			want := "Bearer " + s.token
			if s.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing or wrong token"})
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if err := h(w, r); err != nil {
				s.fail(w, err)
			}
		}
	}
	mux.HandleFunc("GET /v1/panel", auth(s.getPanel))
	mux.HandleFunc("GET /v1/state", auth(func(w http.ResponseWriter, r *http.Request) error {
		writeJSON(w, http.StatusOK, s.panel.Snapshot())
		return nil
	}))
	mux.HandleFunc("GET /v1/events", auth(s.events))
	mux.HandleFunc("GET /v1/schema", auth(s.schema))
	mux.HandleFunc("GET /v1/config/{res}", auth(s.listItems))
	mux.HandleFunc("GET /v1/config/{res}/{n}", auth(s.getItem))
	mux.HandleFunc("PATCH /v1/config/{res}/{n}", auth(s.patchItem))
	mux.HandleFunc("GET /v1/display", auth(s.getDisplay))
	mux.HandleFunc("GET /v1/display/stream", auth(s.displayStream))
	mux.HandleFunc("GET /v1/display/screens", auth(s.listScreens))
	mux.HandleFunc("POST /v1/keypad", auth(s.pressKey))
	mux.HandleFunc("GET /v1/log", auth(s.getLog))
	mux.HandleFunc("POST /v1/raw/read", auth(s.rawRead))
	mux.HandleFunc("/", auth(func(w http.ResponseWriter, r *http.Request) error {
		return httpError{http.StatusNotFound, "no such endpoint", nil}
	}))
	return mux
}

// ------------------------------------------------------------------------------- errors

type httpError struct {
	status int
	msg    string
	extra  map[string]any
}

func (e httpError) Error() string { return e.msg }

func (s *Server) fail(w http.ResponseWriter, err error) {
	var he httpError
	switch {
	case errors.As(err, &he):
	case errors.Is(err, memmap.ErrInvalid):
		he = httpError{http.StatusBadRequest, err.Error(), nil}
	case errors.Is(err, panel.ErrNoSession), errors.Is(err, panelmem.ErrNoSession),
		errors.Is(err, panelmem.ErrLoginRefused), errors.Is(err, panelmem.ErrLoginPaused),
		errors.Is(err, link.ErrTimeout), errors.Is(err, link.ErrHangup), errors.Is(err, link.ErrClosed):
		he = httpError{http.StatusServiceUnavailable, err.Error(), nil}
	default:
		s.log.Warn("request failed", "err", err)
		he = httpError{http.StatusServiceUnavailable, err.Error(), nil}
	}
	body := map[string]any{"error": he.msg}
	for k, v := range he.extra {
		body[k] = v
	}
	writeJSON(w, he.status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return httpError{http.StatusBadRequest, "body must be a JSON object", nil}
	}
	return nil
}

// --------------------------------------------------------------------------------- panel

func (s *Server) memmap() (*memmap.Map, error) {
	info, ok := s.panel.Info()
	if !ok {
		return nil, panel.ErrNoSession
	}
	m := memmap.For(info.Model)
	if m == nil {
		return nil, httpError{http.StatusNotImplemented, fmt.Sprintf("no memory map for a %q yet", info.Model), nil}
	}
	return m, nil
}

func (s *Server) getPanel(w http.ResponseWriter, r *http.Request) error {
	info, known := s.panel.Info()
	loggedIn, banner := s.mem.Status()
	out := map[string]any{
		"link": s.panel.Alive(), "panel": nil, "memory_map": nil,
		"udl":         map[string]any{"logged_in": loggedIn, "banner": banner},
		"writes":      s.writes,
		"config_size": udl.ConfigSize, "live_size": udl.LiveSize,
	}
	if known {
		out["panel"] = info
		if m := memmap.For(info.Model); m != nil {
			out["memory_map"] = map[string]string{"panel": m.Panel, "firmware": m.Firmware}
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return httpError{http.StatusInternalServerError, "streaming not supported", nil}
	}
	events, stop := s.panel.Subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	tick := time.NewTicker(s.KeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case ev := <-events:
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
		case <-tick.C:
			fmt.Fprint(w, ": keepalive\n\n")
		}
		flusher.Flush()
	}
}

// -------------------------------------------------------------------------------- schema

func (s *Server) schema(w http.ResponseWriter, r *http.Request) error {
	m, err := s.memmap()
	if err != nil {
		return err
	}
	type field struct {
		memmap.Field
		Writable bool `json:"writable"`
	}
	type resource struct {
		memmap.Resource
		Fields []field `json:"fields"`
	}
	out := []resource{}
	for _, res := range m.Resources {
		rr := resource{Resource: res}
		for _, f := range res.Fields {
			rr.Fields = append(rr.Fields, field{f, s.writes && f.Writable()})
		}
		out = append(out, rr)
	}
	logs := []map[string]any{}
	for _, l := range m.Logs {
		logs = append(logs, map[string]any{"key": l.Key, "label": l.Label, "capacity": l.Entries})
	}
	writeJSON(w, http.StatusOK, map[string]any{"panel": m.Panel, "firmware": m.Firmware,
		"writes": s.writes, "resources": out, "logs": logs})
	return nil
}

// --------------------------------------------------------------------------------- items

func (s *Server) resource(r *http.Request) (memmap.Resource, error) {
	m, err := s.memmap()
	if err != nil {
		return memmap.Resource{}, err
	}
	res, ok := m.Resource(r.PathValue("res"))
	if !ok {
		return memmap.Resource{}, httpError{http.StatusNotFound, "no such resource", nil}
	}
	return res, nil
}

func (s *Server) index(r *http.Request, res memmap.Resource) (int, error) {
	n, err := strconv.Atoi(r.PathValue("n"))
	i, ok := res.Index(n)
	if err != nil || !ok {
		return 0, httpError{http.StatusNotFound, fmt.Sprintf("%s are numbered %d to %d", res.Key, res.First, res.First+res.Count-1), nil}
	}
	return i, nil
}

func maxAge(r *http.Request) time.Duration {
	if r.URL.Query().Get("fresh") != "" {
		return 0
	}
	return CacheAge
}

// readItem decodes item i, reading each field's bytes (cached up to age).
func (s *Server) readItem(ctx context.Context, res memmap.Resource, i int, age time.Duration, p link.Priority) (map[string]any, error) {
	values := map[string]any{}
	for _, f := range res.Fields {
		if !f.Stored() {
			continue
		}
		b, err := s.mem.Read(ctx, p, f.Addr(i), f.Size, age)
		if err != nil {
			return nil, err
		}
		values[f.Key] = f.Decode(b)
	}
	for _, f := range res.Fields {
		if !f.Stored() {
			values[f.Key] = f.Derive(values)
		}
	}
	return map[string]any{"number": res.First + i, "values": values}, nil
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) error {
	res, err := s.resource(r)
	if err != nil {
		return err
	}
	age := maxAge(r)
	// Read each field's whole table in one go: far fewer requests than item by item.
	for _, f := range res.Fields {
		if !f.Stored() {
			continue
		}
		lo, hi := f.Span(res.Count)
		if _, err := s.mem.Read(r.Context(), link.Normal, lo, hi-lo, age); err != nil {
			return err
		}
	}
	items := make([]map[string]any, 0, res.Count)
	for i := range res.Count {
		item, err := s.readItem(r.Context(), res, i, max(age, time.Minute), link.Normal)
		if err != nil {
			return err
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"resource": res.Key, "items": items})
	return nil
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request) error {
	res, err := s.resource(r)
	if err != nil {
		return err
	}
	i, err := s.index(r, res)
	if err != nil {
		return err
	}
	item, err := s.readItem(r.Context(), res, i, maxAge(r), link.Normal)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, item)
	return nil
}

func (s *Server) overlapsProtected(addr, size int) bool {
	for _, p := range s.protected {
		if addr < p[1] && p[0] < addr+size {
			return true
		}
	}
	return false
}

func (s *Server) patchItem(w http.ResponseWriter, r *http.Request) error {
	res, err := s.resource(r)
	if err != nil {
		return err
	}
	i, err := s.index(r, res)
	if err != nil {
		return err
	}
	var body struct {
		Values map[string]any `json:"values"`
		Expect map[string]any `json:"expect"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if !s.writes {
		return httpError{http.StatusForbidden, "writes are turned off (gateway.writes in config.yml)", nil}
	}
	if len(body.Values) == 0 {
		return httpError{http.StatusBadRequest, "nothing to change: values is empty", nil}
	}
	fields := map[string]memmap.Field{}
	for key := range body.Values {
		f, ok := res.Field(key)
		if !ok {
			return httpError{http.StatusBadRequest, fmt.Sprintf("%s has no field %q", res.Key, key), nil}
		}
		if !f.Writable() || s.overlapsProtected(f.Addr(i), f.Size) {
			return httpError{http.StatusForbidden, fmt.Sprintf("%s can't be changed (%s)", key, f.Status), nil}
		}
		fields[key] = f
	}
	for key := range body.Expect {
		if _, ok := fields[key]; !ok {
			return httpError{http.StatusBadRequest, fmt.Sprintf("expect has %q, which isn't being changed", key), nil}
		}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx := r.Context()
	idle, err := s.panel.PanelIdle(ctx)
	if err != nil {
		return err
	}
	if !idle {
		return httpError{http.StatusLocked, "an area is armed, arming, in entry or in alarm", nil}
	}
	current, err := s.readItem(ctx, res, i, 0, link.High) // always fresh before writing
	if err != nil {
		return err
	}
	values := current["values"].(map[string]any)
	for key, want := range body.Expect {
		if !memmap.Equal(values[key], want) {
			return httpError{http.StatusConflict, "the panel no longer holds the expected values", map[string]any{"current": current}}
		}
	}
	// Encode onto a working copy per address: fields can share a byte (wiring and wireless).
	type pending struct{ old, data []byte }
	work := map[int]*pending{}
	var order []int
	for _, key := range sortedKeys(body.Values) {
		f := fields[key]
		addr := f.Addr(i)
		p, ok := work[addr]
		if !ok {
			old, err := s.mem.Read(ctx, link.High, addr, f.Size, time.Minute) // read fresh just above
			if err != nil {
				return err
			}
			p = &pending{old, old}
			work[addr] = p
			order = append(order, addr)
		}
		if len(p.data) != f.Size {
			return httpError{http.StatusBadRequest, fmt.Sprintf("%s overlaps another field being changed", key), nil}
		}
		data, err := f.Encode(p.data, body.Values[key])
		if err != nil {
			return err
		}
		p.data = data
	}
	changed := 0
	for _, addr := range order {
		p := work[addr]
		if string(p.data) == string(p.old) {
			continue
		}
		changed++
		s.log.Info("writing", "resource", res.Key, "number", res.First+i, "address", fmt.Sprintf("%#06x", addr), "bytes", len(p.data))
		if err := s.mem.Write(ctx, addr, p.data); err != nil {
			return err
		}
		after, err := s.mem.Read(ctx, link.High, addr, len(p.data), 0)
		if err != nil {
			return err
		}
		if string(after) != string(p.data) {
			return httpError{http.StatusInternalServerError, fmt.Sprintf("the panel didn't keep the write at %#06x", addr), nil}
		}
	}
	item, err := s.readItem(ctx, res, i, time.Minute, link.High)
	if err != nil {
		return err
	}
	item["changed"] = changed > 0
	writeJSON(w, http.StatusOK, item)
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ------------------------------------------------------------------------------- display

// screenInfo is one keypad whose screen the app can show.
type screenInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Keys  bool   `json:"keys"` // whether POST /v1/keypad presses its keys
	// Wired keypads are read over UDL, which the panel refuses while an area is set.
	NeedsUnset bool `json:"needs_unset"`
	addr       int
}

// screens lists the virtual keypad, then the wired keypads the memory map knows.
func (s *Server) screens() []screenInfo {
	if s.display == nil {
		return nil
	}
	out := []screenInfo{{ID: "app", Label: "This app", Keys: s.keypad}}
	m, err := s.memmap()
	if err != nil {
		return out
	}
	for i, addr := range m.WiredKeypads {
		label := fmt.Sprintf("Keypad %d", i+1)
		if i < len(s.keypadNames) && s.keypadNames[i] != "" {
			label = s.keypadNames[i]
		}
		out = append(out, screenInfo{ID: fmt.Sprintf("keypad%d", i+1), Label: label, NeedsUnset: true, addr: addr})
	}
	return out
}

func (s *Server) listScreens(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{"screens": s.screens()})
	return nil
}

// screenHub finds the hub for ?screen= (the virtual keypad when left out).
func (s *Server) screenHub(r *http.Request) (*display.Hub, error) {
	if s.display == nil {
		return nil, httpError{http.StatusNotImplemented, "the keypad screen can't be read", nil}
	}
	id := r.URL.Query().Get("screen")
	if id == "" || id == "app" {
		return s.display, nil
	}
	for _, sc := range s.screens() {
		if sc.ID == id && sc.addr != 0 {
			s.wiredMu.Lock()
			defer s.wiredMu.Unlock()
			h := s.wired[sc.addr]
			if h == nil {
				h = display.NewHub(display.MemoryReader{Mem: s.mem, Addr: sc.addr, Blocked: s.areaSet}, time.Second)
				s.wired[sc.addr] = h
			}
			return h, nil
		}
	}
	return nil, httpError{http.StatusNotFound, "no such keypad", nil}
}

// areaSet is display.ErrAreaSet while any area isn't disarmed (as last reported over Connect).
func (s *Server) areaSet() error {
	areas, _ := s.panel.Snapshot()["areas"].(map[int]any)
	for _, a := range areas {
		if m, ok := a.(map[string]any); ok {
			if st, _ := m["state"].(string); st != "" && st != "disarmed" {
				return display.ErrAreaSet
			}
		}
	}
	return nil
}

func (s *Server) getDisplay(w http.ResponseWriter, r *http.Request) error {
	hub, err := s.screenHub(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	screen, err := hub.Read(ctx)
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't read the keypad screen: " + err.Error(), nil}
	}
	writeJSON(w, http.StatusOK, screen)
	return nil
}

// displayStream sends the keypad screen as it changes. The panel is only read while at least one
// of these is open.
func (s *Server) displayStream(w http.ResponseWriter, r *http.Request) error {
	hub, err := s.screenHub(r)
	if err != nil {
		return err
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return httpError{http.StatusInternalServerError, "streaming not supported", nil}
	}
	updates, stop := hub.Watch()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	tick := time.NewTicker(s.KeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case u := <-updates:
			data, _ := json.Marshal(u)
			fmt.Fprintf(w, "event: display\ndata: %s\n\n", data)
		case <-tick.C:
			fmt.Fprint(w, ": keepalive\n\n")
		}
		flusher.Flush()
	}
}

// -------------------------------------------------------------------------------- keypad

// Keys are the virtual keypad's key codes (Wintex's on-line keypad, from pialarm's captures).
var Keys = map[string]byte{
	"1": 0x01, "2": 0x02, "3": 0x03, "4": 0x04, "5": 0x05, "6": 0x06, "7": 0x07, "8": 0x08, "9": 0x09,
	"0": 0x0A, "omit": 0x0B, "menu": 0x0C, "yes": 0x0D, "part": 0x0E, "no": 0x0F, "area": 0x10,
	"chime": 0x14, "reset": 0x15, "up": 0x16, "down": 0x17,
}

// KeyGap is the least time between keypresses.
const KeyGap = 150 * time.Millisecond

func (s *Server) pressKey(w http.ResponseWriter, r *http.Request) error {
	if !s.keypad {
		return httpError{http.StatusForbidden, "keypresses are turned off (gateway.keypad)", nil}
	}
	var body struct {
		Key    string `json:"key"`
		Via    string `json:"via"`    // "connect" (the default) or "udl"
		Keypad *int   `json:"keypad"` // UDL only: which keypad the press is for; 1 (Wintex's) when left out
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	code, ok := Keys[body.Key]
	if !ok {
		return httpError{http.StatusBadRequest, "no such key", nil}
	}
	keypad := 1
	if body.Keypad != nil {
		keypad = *body.Keypad
	}
	if keypad < 0 || keypad > 16 {
		return httpError{http.StatusBadRequest, "keypad must be 0 to 16", nil}
	}
	if body.Via == "" {
		body.Via = "connect"
	}
	if body.Via != "connect" && body.Via != "udl" {
		return httpError{http.StatusBadRequest, "via must be connect or udl", nil}
	}
	// One at a time, spaced out: a stuck client can't hammer the panel.
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if wait := KeyGap - time.Since(s.lastKey); wait > 0 {
		time.Sleep(wait)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// Be logged in to UDL first: once a key's been pressed the panel ignores new UDL logins for
	// about a minute (an existing one carries on), which would stall the settings pages and logs.
	// A login that can't happen now (someone's already typing at a keypad) doesn't stop the press,
	// and isn't tried again for a minute so it doesn't slow every key down.
	if time.Now().After(s.udlRetryAt) {
		lctx, lcancel := context.WithTimeout(ctx, 3*time.Second)
		if err := s.mem.Ensure(lctx); err != nil {
			s.log.Warn("keypad press without a UDL login", "err", err)
			s.udlRetryAt = time.Now().Add(time.Minute)
		}
		lcancel()
	}
	var err error
	if body.Via == "udl" {
		err = s.mem.Key(ctx, byte(keypad), code)
	} else {
		err = s.connectKey(ctx, []byte{code})
	}
	s.lastKey = time.Now()
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't press the key: " + err.Error(), nil}
	}
	s.log.Info("keypad press") // never which key: digits are codes
	if s.display != nil {
		s.display.Poke()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// connectKey presses a key with Connect's Send Key Press: the keypad whose screen Get LCD
// Display shows.
func (s *Server) connectKey(ctx context.Context, payload []byte) error {
	lk, ok := s.panel.(display.Linker)
	if !ok {
		return errors.New("no panel link")
	}
	l := lk.Link()
	if l == nil {
		return display.ErrNoSession
	}
	acked, err := l.Acked(ctx, link.High, connect.CmdKeyPress, payload)
	if err != nil {
		return err
	}
	if !acked {
		return errors.New("the panel refused the keypress")
	}
	return nil
}

// ----------------------------------------------------------------------------------- log

func (s *Server) getLog(w http.ResponseWriter, r *http.Request) error {
	m, err := s.memmap()
	if err != nil {
		return err
	}
	key := r.URL.Query().Get("log")
	if key == "" {
		key = m.Logs[0].Key
	}
	lg, ok := m.Log(key)
	if !ok {
		return httpError{http.StatusNotFound, "no such log", nil}
	}
	age := maxAge(r)
	next := 0
	if lg.Pointer != 0 {
		ptr, err := s.mem.Read(r.Context(), link.Normal, lg.Pointer, 2, age)
		if err != nil {
			return err
		}
		next = int(ptr[0]) | int(ptr[1])<<8
	}
	data, err := s.mem.Read(r.Context(), link.Low, lg.Base, lg.Entries*lg.RecordSize, age)
	if err != nil {
		return err
	}
	entries := []map[string]any{}
	for k := 1; k <= lg.Entries; k++ { // newest first: the one before the pointer
		i := ((next-k)%lg.Entries + lg.Entries) % lg.Entries
		if lg.Pointer == 0 {
			i = k - 1
		}
		rec := data[i*lg.RecordSize : (i+1)*lg.RecordSize]
		if blank(rec) {
			continue
		}
		e := connect.DecodeLogRecord(rec)
		entries = append(entries, map[string]any{"slot": i, "code": e.Code, "name": e.Name,
			"group": e.Group, "parameter": e.Parameter, "areas": e.Areas, "panel_time": e.Timestamp})
	}
	writeJSON(w, http.StatusOK, map[string]any{"log": lg.Key, "label": lg.Label, "ordered": lg.Pointer != 0,
		"pointer": next, "capacity": lg.Entries, "entries": entries})
	return nil
}

func blank(b []byte) bool {
	ff, zero := true, true
	for _, x := range b {
		ff = ff && x == 0xFF
		zero = zero && x == 0
	}
	return ff || zero
}

// ----------------------------------------------------------------------------------- raw

func (s *Server) secretRanges() [][2]int {
	rs := append([][2]int{}, s.protected...)
	if info, ok := s.panel.Info(); ok {
		if m := memmap.For(info.Model); m != nil {
			rs = append(rs, m.SecretRanges()...)
		}
	}
	return memmap.Ranges(rs)
}

func (s *Server) rawRead(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Region  udl.Region `json:"region"`
		Address *int       `json:"address"`
		Length  *int       `json:"length"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Region == "" {
		body.Region = udl.Config
	}
	if !body.Region.Valid() {
		return httpError{http.StatusBadRequest, "region must be config or live", nil}
	}
	size := body.Region.Size()
	if body.Address == nil || body.Length == nil || *body.Address < 0 || *body.Length < 1 || *body.Address+*body.Length > size {
		return httpError{http.StatusBadRequest, fmt.Sprintf("address and length must fit in the region (%d bytes)", size), nil}
	}
	addr, n := *body.Address, *body.Length
	p := link.Normal
	if n > 1024 {
		p = link.Low
	}
	data, err := s.mem.ReadRaw(r.Context(), p, body.Region, addr, n)
	if err != nil {
		return err
	}
	redacted := [][2]int{}
	if body.Region == udl.Config {
		for _, rg := range s.secretRanges() {
			lo, hi := max(rg[0], addr), min(rg[1], addr+n)
			if lo < hi {
				clear(data[lo-addr : hi-addr])
				redacted = append(redacted, [2]int{lo, hi})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"region": body.Region, "address": addr, "length": n,
		"data": hex.EncodeToString(data), "redacted": redacted})
	return nil
}
