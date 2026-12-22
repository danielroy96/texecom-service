// Package api is the panel gateway: an HTTP API for texecom-dashboard.
//
// Every request except /healthz needs "Authorization: Bearer <GATEWAY_TOKEN>". With
// gateway.home_assistant set, every request but a GET also needs the signed-in Home Assistant
// user's own access token in X-Home-Assistant-Token: the service asks Home Assistant whose it is,
// lets only admins (and gateway.home_assistant.users, if set) through, and takes who asked from
// it, never from the body's "by" (signin.go).
//
//	GET   /healthz                  {"ok": true, "link": bool}
//	GET   /v1/panel                 identity, link and UDL status, the memory map in use
//	GET   /v1/state                 areas, zones, users, power, conditions (Connect)
//	GET   /v1/events                server-sent events: zone, area, user, log, power, config
//	GET   /v1/schema                the memory map: resources, fields, options, writability
//	GET   /v1/config/{res}          every item of a resource, decoded, with read_at: cached for a
//	                                minute; ?fresh=1 reads the panel; ?stale=1 answers at once from
//	                                the cache however old, reads again behind it ("checking") and
//	                                says so with a "config" event (configcache.go)
//	GET   /v1/config/{res}/{n}      one item, the same way
//	PATCH /v1/config/{res}/{n}      {"values": {...}, "expect": {...}}: change verified fields
//	GET   /v1/display               what the keypad shows: {"lines": [...], "raw", "source", "at"}
//	GET   /v1/display/stream        server-sent "display" events, read every second while watched
//	POST  /v1/keypad                {"key": "yes"}: press a key (gateway.keypad); Connect by default,
//	                                or "via": "udl" (with "keypad") for Wintex's way
//	GET   /v1/log[?log=key]         one of the panel's logs (schema "logs"), newest first: from the
//	                                archive when data_dir is set (?from, ?to, ?limit, ?cursor; ?fresh=1
//	                                reads the panel first), else straight from the panel; entries
//	                                for the service's own commands have from_app and app_user
//	GET   /v1/writes                the write journal: every write's old and new bytes (data_dir)
//	POST  /v1/writes/{id}/undo      {"by": "<who>"}: put a write's old bytes back, if nothing's changed since
//	POST  /v1/writes/undo-group     {"group": "...", "by": "<who>"}: undo a restore's writes, newest first
//	GET   /v1/snapshots             config snapshots, newest first (data_dir)
//	POST  /v1/snapshots             take one now
//	GET   /v1/snapshots/{a}/diff/{b} what changed between two, decoded through the memory map
//	GET   /v1/snapshots/{id}/wintex  one as a Wintex account (zip), codes and UDL password included
//	POST  /v1/backups/compare        a Wintex file (body) or ?snapshot=N against the panel, and the plan to put it back
//	POST  /v1/backups/restore        {"plan": [...], "confirm_risk": bool}: put back what the compare planned
//	GET   /v1/alerts                what the keypad's SYSTEM ALERTS would show: alarms, faults, resets
//	POST  /v1/areas/{n}/reset       reset an area after an alarm, never an engineer reset (gateway.reset)
//	POST  /v1/areas/{n}/arm         {"mode": "full"|"part1".."part3"}: set an area (gateway.control)
//	POST  /v1/areas/{n}/disarm      {"code": "…"}: unset it, with a panel user's code (gateway.control)
//	POST  /v1/zones/{n}/omit        {"code": "…"}: omit a zone, at the virtual keypad (gateway.control)
//	POST  /v1/zones/{n}/reinstate   {"code": "…"}: bring an omitted zone back (gateway.control)
//	GET   /v1/chime                 whether chime is on, per area (once its place is mapped)
//	POST  /v1/areas/{n}/chime       {"on": true}: turn chime on or off with the Chime key (gateway.chime)
//	GET   /v1/outputs               the outputs and which are on, from Connect's output messages
//	POST  /v1/outputs/pc/{n}        {"on": bool}: switch PC control output n (gateway.control)
//	POST  /v1/timers/{n}            {"on": bool}: switch control timer n (gateway.control)
//	POST  /v1/keypad/message        {"text": "…"}: show a message on the keypad (gateway.keypad)
//	GET   /v1/diagnostics/devices   power, keypads and expanders
//	GET   /v1/diagnostics/zones     each zone's state, activations and last activity
//	GET   /v1/diagnostics/wireless  wireless devices and zones: last heard, supervision, battery
//	GET   /v1/diagnostics/wireless/history  each device's signal and temperature over time (?days=)
//	GET   /v1/clock                 the panel's clock and its drift from the server's
//	POST  /v1/clock                 set the panel's clock to the server's time (gateway.clock)
//	POST  /v1/raw/read              {"region", "address", "length"}: bytes, gateway.protected zeroed
//
// Safety: answers hold the panel's codes, tags and passwords, so that a backup is complete: anyone
// with the gateway token can read them. Fields of kind "secret" and journal entries marked "secret"
// are for apps to hide until asked. They're never logged. gateway.protected ranges are never read
// out or written, nor are digits being typed at a keypad. Writes need gateway.writes, go only to verified
// fields, and only when every area is disarmed; "expect" makes them conditional on what the
// panel holds, and every write is read back.
package api

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielroy96/texecom-service/internal/codeguard"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/display"
	"github.com/danielroy96/texecom-service/internal/haauth"
	"github.com/danielroy96/texecom-service/internal/history"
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
	Status() panel.Event
	Subscribe() (<-chan panel.Event, func())
	PanelIdle(ctx context.Context) (bool, error)
	AreaFlagsNow(ctx context.Context, p link.Priority) (connect.AreaFlags, error)
	AreaCount() int
	ResetArea(ctx context.Context, area int) (bool, error)
	ArmArea(ctx context.Context, area int, mode, by string) (bool, error)
	DisarmArea(ctx context.Context, area int, by string) (bool, error)
	NoteCommand(c panel.Sent)
	SentBy(ev connect.LogEvent) (by string, ok bool)
	Zones() (map[int]connect.ZoneDetails, map[int]connect.ZoneState)
	ZoneStateNow(ctx context.Context, zone int) (connect.ZoneState, error)
	ZoneCommand(ctx context.Context, cmd byte, zone int) (bool, error)
	PCOutputs(ctx context.Context, p link.Priority) (byte, error)
	SetPCOutput(ctx context.Context, n int, on bool) (bool, error)
	Outputs() map[int]panel.OutputState
	Power() (*connect.Power, []byte, time.Time)
}

type Server struct {
	panel Panel
	mem   *panelmem.Memory
	token string
	// gw is config.yml's gateway section: which features are on (writes, keypad, reset, clock,
	// control, chime, tests, codes), the keypads' names and the protected ranges.
	gw config.Gateway
	// cache reads settings again behind stale answers, and says what changed (configcache.go).
	cache *configCache
	// actions is held by anything that changes the panel or drives its virtual keypad (action.go).
	actions    *actionLock
	keyMu      sync.Mutex
	lastKey    time.Time
	udlRetryAt time.Time    // keypresses: no UDL login attempt before then (guarded by keyMu)
	display    *display.Hub // the virtual keypad; nil when the panel can't be read (tests with a stub panel)
	wiredMu    sync.Mutex
	leds       *display.LEDReader   // the keypad's lights, read alongside the screens
	wired      map[int]*display.Hub // the wired keypads' screens, by live memory address
	testMu     sync.Mutex
	testRun    *testRun    // the test running now, if any (guarded by testMu)
	testRuns   []TestRun   // recent runs, newest last, when there's no data_dir (guarded by testMu)
	leftover   atomic.Bool // a panel test is still being stopped: from before a restart, or one whose stop failed (retryStop)
	log        *slog.Logger
	// Guard counts wrong panel codes given to the app (disarm, omit, tests, setting codes).
	// New gives one kept in memory; main replaces it with one kept in data_dir that raises alerts.
	Guard *codeguard.Guard
	// KeepAlive is the SSE comment interval.
	KeepAlive time.Duration
	// History is the log archive and config snapshots; nil when data_dir isn't set.
	History *history.Keeper
	// Location is the zone the panel's clock is in (config panel_time_zone).
	Location *time.Location
	// Activity counts zone activations from live events, for diagnostics; nil turns that off.
	Activity *history.Activity
	// Wireless keeps the wireless devices' signal and temperature over time; nil without data_dir.
	Wireless *history.Wireless
	// ZoneNames are config.yml's zone names, which the service's fault names use.
	ZoneNames map[int]string
	// Users checks the Home Assistant sign-in that every change needs (gateway.home_assistant);
	// nil: the gateway token is enough.
	Users *haauth.Checker
	// UserGuards count each signed-in person's own wrong codes, as well as Guard's count for
	// everyone. New keeps them in memory; main keeps them in data_dir.
	UserGuards *codeguard.Set
	// OnLockout is told of a lockout a person's own guard starts that Guard didn't (Guard reports
	// its own); nil: not reported.
	OnLockout func(codeguard.Lockout)
}

func New(p Panel, mem *panelmem.Memory, token string, gw config.Gateway) *Server {
	s := &Server{panel: p, mem: mem, token: token, gw: gw, actions: newActionLock(), wired: map[int]*display.Hub{}, cache: newConfigCache(),
		log: slog.With("component", "api"), KeepAlive: 15 * time.Second, Location: time.UTC,
		Guard: codeguard.New(codeguard.Defaults("app", "")), UserGuards: codeguard.NewSet(codeguard.Defaults("app", ""), nil)}
	if l, ok := p.(display.Linker); ok {
		addr := func() int {
			if info, ok := p.Info(); ok {
				if m := memmap.For(info.Model, info.Firmware); m != nil {
					return m.Display
				}
			}
			return 0
		}
		s.leds = display.NewLEDReader(mem, func() int {
			if info, ok := p.Info(); ok {
				if m := memmap.For(info.Model, info.Firmware); m != nil {
					return m.KeypadLEDs
				}
			}
			return 0
		})
		reader := display.NewReader(l, mem, addr)
		reader.LEDs = s.leds
		reader.Live = func() int {
			if info, ok := p.Info(); ok {
				st, _ := memmap.LiveStateFor(info.Model, info.Firmware)
				return st.Screen
			}
			return 0
		}
		s.display = display.NewHub(reader, time.Second)
	}
	return s
}

// WatchChanges marks the config cache stale when the panel logs that its settings may have
// changed, and reads again the settings someone has looked at lately, while a dashboard is open.
// It also warms the cache from the latest snapshot at startup, and reads again behind stale
// answers (RunConfigCache).
func (s *Server) WatchChanges(ctx context.Context) {
	events, stop := s.panel.Subscribe()
	defer stop()
	go s.warmCache(ctx)
	go s.RunConfigCache(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			if code, ok := ev["code"].(int); ok && ev["type"] == "log" && s.rules().StaleConfig(code) {
				s.mem.Invalidate()
				for _, key := range s.cache.recent(RecentWithin) {
					s.cache.queue(key)
				}
			}
			if ev["type"] == "area" && s.gw.Control && (ev["state"] == "arming" || ev["state"] == "armed_away" || ev["state"] == "armed_home") {
				go s.primeCodes() // a disarm from the app will want them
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
			r, err := s.signIn(r)
			if err != nil {
				s.fail(w, err)
				return
			}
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
	mux.HandleFunc("GET /v1/snapshots", auth(s.listSnapshots))
	mux.HandleFunc("GET /v1/writes", auth(s.listWrites))
	mux.HandleFunc("POST /v1/writes/{id}/undo", auth(s.undoWrite))
	mux.HandleFunc("POST /v1/writes/undo-group", auth(s.undoGroup))
	mux.HandleFunc("POST /v1/snapshots", auth(s.takeSnapshot))
	mux.HandleFunc("GET /v1/snapshots/{a}/diff/{b}", auth(s.diffSnapshots))
	mux.HandleFunc("GET /v1/snapshots/{id}/wintex", auth(s.exportWintex))
	mux.HandleFunc("POST /v1/backups/compare", auth(s.compareBackup))
	mux.HandleFunc("POST /v1/backups/restore", auth(s.restoreBackup))
	mux.HandleFunc("GET /v1/alerts", auth(s.getAlerts))
	mux.HandleFunc("POST /v1/areas/{n}/reset", auth(s.resetArea))
	mux.HandleFunc("POST /v1/areas/{n}/arm", auth(s.armArea))
	mux.HandleFunc("POST /v1/areas/{n}/disarm", auth(s.disarmArea))
	mux.HandleFunc("POST /v1/zones/{n}/omit", auth(s.omitZone(true)))
	mux.HandleFunc("POST /v1/zones/{n}/reinstate", auth(s.omitZone(false)))
	mux.HandleFunc("GET /v1/chime", auth(s.getChime))
	mux.HandleFunc("POST /v1/areas/{n}/chime", auth(s.setChime))
	mux.HandleFunc("GET /v1/outputs", auth(s.getOutputs))
	mux.HandleFunc("POST /v1/outputs/pc/{n}", auth(s.setPCOutput))
	mux.HandleFunc("POST /v1/timers/{n}", auth(s.setTimer))
	mux.HandleFunc("POST /v1/keypad/message", auth(s.keypadMessage))
	mux.HandleFunc("GET /v1/diagnostics/devices", auth(s.diagDevices))
	mux.HandleFunc("GET /v1/diagnostics/zones", auth(s.diagZones))
	mux.HandleFunc("GET /v1/diagnostics/wireless", auth(s.diagWireless))
	mux.HandleFunc("GET /v1/diagnostics/wireless/history", auth(s.wirelessHistory))
	mux.HandleFunc("GET /v1/clock", auth(s.getClock))
	mux.HandleFunc("POST /v1/clock", auth(s.setClock))
	mux.HandleFunc("GET /v1/tests", auth(s.getTests))
	mux.HandleFunc("POST /v1/tests/{test}/start", auth(s.startTest))
	mux.HandleFunc("POST /v1/tests/stop", auth(s.stopTest))
	mux.HandleFunc("POST /v1/users/{n}/code", auth(s.setUserCode))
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
	case errors.Is(err, panelmem.ErrBusy):
		retry := 15
		if until := s.mem.BusyUntil(); !until.IsZero() {
			retry = max(1, int(time.Until(until).Seconds()+0.999))
		}
		he = httpError{http.StatusServiceUnavailable, err.Error(), map[string]any{"code": CodeUDLBusy, "retry_after": retry}}
	case errors.Is(err, panelmem.ErrLoginRefused), errors.Is(err, panelmem.ErrLoginPaused):
		extra := map[string]any{"code": CodeUDLRefused}
		if until := s.mem.PausedUntil(); !until.IsZero() {
			extra["retry_after"] = max(1, int(time.Until(until).Seconds()+0.999))
		}
		he = httpError{http.StatusServiceUnavailable, err.Error(), extra}
	case errors.Is(err, panel.ErrNoSession), errors.Is(err, panelmem.ErrNoSession), errors.Is(err, display.ErrNoSession),
		errors.Is(err, panelmem.ErrNotAcked), errors.Is(err, link.ErrTimeout), errors.Is(err, link.ErrHangup), errors.Is(err, link.ErrClosed):
		he = httpError{http.StatusServiceUnavailable, err.Error(), nil}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		he = httpError{http.StatusServiceUnavailable, err.Error(), nil}
	default:
		s.log.Error("request failed", "err", err)
		he = httpError{http.StatusInternalServerError, err.Error(), nil}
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

// memmap is the connected panel's memory map: one verified for its firmware series, or (read-only,
// see writable) one for the same model on another firmware.
func (s *Server) memmap() (*memmap.Map, error) {
	m, _, err := s.mapMatch()
	return m, err
}

func (s *Server) mapMatch() (*memmap.Map, memmap.Match, error) {
	info, ok := s.panel.Info()
	if !ok {
		return nil, memmap.MatchNone, panel.ErrNoSession
	}
	m, match := memmap.Resolve(info.Model, info.Firmware)
	if m == nil {
		return nil, match, httpError{http.StatusNotImplemented, fmt.Sprintf("no memory map for a %q yet", info.Model), nil}
	}
	return m, match, nil
}

func (s *Server) getPanel(w http.ResponseWriter, r *http.Request) error {
	info, known := s.panel.Info()
	loggedIn, banner := s.mem.Status()
	out := map[string]any{
		"link": s.panel.Alive(), "panel": nil, "memory_map": nil, "time_zone": s.Location.String(),
		"udl":         map[string]any{"logged_in": loggedIn, "banner": banner, "busy_until": nil},
		"writes":      s.gw.Writes,
		"controls":    map[string]bool{"keypad": s.gw.Keypad, "reset": s.gw.Reset, "clock": s.gw.Clock, "control": s.gw.Control, "chime": s.gw.Chime, "tests": s.gw.Tests, "codes": s.gw.Codes},
		"history":     s.History != nil,
		"config_size": s.configSize(), "live_size": udl.LiveSize,
	}
	if until := s.mem.BusyUntil(); !until.IsZero() {
		out["udl"].(map[string]any)["busy_until"] = until.UTC()
	}
	if known {
		out["panel"] = info
		if m, match := memmap.Resolve(info.Model, info.Firmware); m != nil {
			out["memory_map"] = map[string]string{"panel": m.Panel, "firmware": m.Firmware, "match": matchName(match)}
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
	configEvents, stopConfig := s.cache.subscribe()
	defer stopConfig()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	// Status updates are readings, not log entries. Older clients treat every
	// event as activity, so only send them when requested.
	status := r.URL.Query().Get("status") == "1"
	if status {
		data, _ := json.Marshal(s.panel.Status())
		fmt.Fprintf(w, "event: status\ndata: %s\n\n", data)
	}
	flusher.Flush()
	tick := time.NewTicker(s.KeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case ev := <-events:
			if ev["type"] == "status" && !status {
				continue
			}
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
		case ev := <-configEvents:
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
	m, match, err := s.mapMatch()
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
			// Keep Connect records intact. Add the UK setup names only to the
			// profile checked against INS176 and the panel keypad.
			if m == memmap.Elite64 && res.Key == "zones" && f.Key == "type" {
				f.Options = slices.Clone(f.Options)
				for i, option := range f.Options {
					switch option.Value {
					case 3:
						f.Options[i].Label = "Guard (Interior)"
					case 4:
						f.Options[i].Label = "Guard Access (Perimeter)"
					}
				}
			}
			rr.Fields = append(rr.Fields, field{f, s.gw.Writes && s.writable(f)})
		}
		out = append(out, rr)
	}
	logs := []map[string]any{}
	for _, l := range m.Logs {
		logs = append(logs, map[string]any{"key": l.Key, "label": l.Label, "capacity": l.Entries})
	}
	rules := memmap.RulesFor(m)
	walkTypes := append(slices.Clone(rules.ExitRouteZoneTypes), rules.DetectionZoneTypes...)
	writeJSON(w, http.StatusOK, map[string]any{"panel": m.Panel, "firmware": m.Firmware, "match": matchName(match), "walk_types": walkTypes,
		"writes": s.gw.Writes, "writes_unverified": s.gw.WritesUnverified, "resources": out, "logs": logs})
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

// Never offer an unnamed user with access credentials as a new user.
// Unknown credential status on other models is not evidence of a vacant slot.
func availableUser(number int, values map[string]any) bool {
	unset := func(key string) bool { return values[key] == "" || values[key] == false } // false: in gateway.protected
	return number > 1 && values["name"] == "" && unset("code") && unset("tag") && unset("keyfob")
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) error {
	res, err := s.resource(r)
	if err != nil {
		return err
	}
	// Every item's fields in one planned read: only their own bytes, in as few requests as can be.
	age := readMode(r)
	items, info, err := s.readItems(r.Context(), res, allIndexes(res.Count), age, link.Normal)
	if err != nil {
		return err
	}
	out := s.freshness(res, info, age)
	out["resource"], out["items"] = res.Key, items
	writeJSON(w, http.StatusOK, out)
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
	age := readMode(r)
	items, info, err := s.readItems(r.Context(), res, []int{i}, age, link.Normal)
	if err != nil {
		return err
	}
	item := items[0]
	maps.Copy(item, s.freshness(res, info, age))
	writeJSON(w, http.StatusOK, item)
	return nil
}

func (s *Server) overlapsProtected(addr, size int) bool {
	for _, p := range s.gw.Protected {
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
	var body itemChange
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.By, body.byID = who(r, body.By), whoID(r)
	release, err := s.actions.try(r.Context(), "changing a setting", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	if err := s.checkWritable(ctx); err != nil {
		return err
	}
	item, err := s.applyItem(ctx, res, i, body)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, item)
	return nil
}

// itemChange is a change to one item's fields: PATCH /v1/config's body, and one step of a restore.
type itemChange struct {
	Values map[string]any `json:"values"`
	Expect map[string]any `json:"expect"`
	By     string         `json:"by"` // who asked, for the write journal
	// ConfirmRisk accepts the risk of changing fields that carry one (memmap.Field.Risk).
	ConfirmRisk bool   `json:"confirm_risk"`
	group       string // the journal group (a restore's): set by the service, never by a request
	byID        string // the signed-in Home Assistant user's ID: set by the service, never by a request
	restore     bool   // a restore, which may put secrets back too: set by the service, never by a request
}

// checkWritable is what every config write needs first: writes on, and no area armed, arming, in
// entry or in alarm. Hold the action lock.
func (s *Server) checkWritable(ctx context.Context) error {
	if !s.gw.Writes {
		return httpError{http.StatusForbidden, "writes are turned off (gateway.writes in config.yml)", nil}
	}
	idle, err := s.panel.PanelIdle(ctx)
	if err != nil {
		return err
	}
	if !idle {
		return httpError{http.StatusLocked, "an area is armed, arming, in entry or in alarm", nil}
	}
	return nil
}

// applyItem changes one item's fields: only writable ones, from the values the caller expects,
// risky ones only when confirmed, each write journalled first and read back. Hold the action lock, after
// checkWritable.
func (s *Server) applyItem(ctx context.Context, res memmap.Resource, i int, body itemChange) (map[string]any, error) {
	if len(body.Values) == 0 {
		return nil, httpError{http.StatusBadRequest, "nothing to change: values is empty", nil}
	}
	fields := map[string]memmap.Field{}
	for key := range body.Values {
		f, ok := res.Field(key)
		if !ok {
			return nil, httpError{http.StatusBadRequest, fmt.Sprintf("%s has no field %q", res.Key, key), nil}
		}
		if !(s.writable(f) || body.restore && s.restorable(f)) || s.overlapsProtected(f.Addr(i), f.Size) {
			return nil, httpError{http.StatusForbidden, fmt.Sprintf("%s can't be changed (%s)", key, f.Status), nil}
		}
		fields[key] = f
	}
	for key := range body.Expect {
		if _, ok := fields[key]; !ok {
			return nil, httpError{http.StatusBadRequest, fmt.Sprintf("expect has %q, which isn't being changed", key), nil}
		}
	}
	current, err := s.readItem(ctx, res, i, 0, link.High) // always fresh before writing
	if err != nil {
		return nil, err
	}
	values := current["values"].(map[string]any)
	for key, want := range body.Expect {
		if !memmap.Equal(values[key], want) {
			return nil, httpError{http.StatusConflict, "the panel no longer holds the expected values", map[string]any{"current": current}}
		}
	}
	for key, f := range fields {
		// The password the service logs in with must be where the map says before it's written over:
		// a wrong address here would cost the only way in.
		if now, _ := values[key].(string); f.PanelLogin && !memmap.Equal(values[key], body.Values[key]) && !s.mem.LogsInWith(now) {
			return nil, httpError{http.StatusConflict, "the panel doesn't hold the UDL password this service logs in with, so it wasn't changed. Change it at a keypad", nil}
		}
	}
	if res.Key == "holidays" {
		date := func(key string) int {
			v, ok := body.Values[key]
			if !ok {
				v = values[key]
			}
			switch n := v.(type) {
			case int:
				return n
			case float64:
				return int(n)
			}
			return -1
		}
		d, mo, y := date("day"), date("month"), date("year")
		got := time.Date(2000+y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
		if (d != 0 || mo != 0 || y != 0) && (got.Day() != d || int(got.Month()) != mo || got.Year() != 2000+y) {
			return nil, httpError{http.StatusBadRequest, "Choose a complete holiday date or clear the date.", nil}
		}
	}
	if !body.ConfirmRisk {
		risks := map[string]string{}
		for key, v := range body.Values {
			if f := fields[key]; f.Risk != "" && !memmap.Equal(values[key], v) {
				risks[key] = f.Risk
			}
		}
		if len(risks) > 0 {
			return nil, httpError{http.StatusPreconditionRequired, "a risky setting would change: confirm it (confirm_risk)",
				map[string]any{"code": CodeConfirmRisk, "risks": risks}}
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
				return nil, err
			}
			p = &pending{old, old}
			work[addr] = p
			order = append(order, addr)
		}
		if len(p.data) != f.Size {
			return nil, httpError{http.StatusBadRequest, fmt.Sprintf("%s overlaps another field being changed", key), nil}
		}
		data, err := f.Encode(p.data, body.Values[key])
		if err != nil {
			return nil, err
		}
		p.data = data
	}
	// A field shown only for some value of another (an output's type picker, per group) must hold
	// one of its own options once the change is made: changing an output's group without its type
	// would leave the old type's number to mean something else.
	after := maps.Clone(values)
	for k, v := range body.Values {
		after[k] = v
	}
	for key, f := range fields {
		if !f.Applies(after) {
			return nil, httpError{http.StatusBadRequest, f.Label + " does not apply to this configuration. Read the item again.", map[string]any{"field": key}}
		}
	}
	for _, f := range res.Fields {
		if f.When == nil || f.Kind != memmap.Enum || !s.writable(f) || !memmap.Equal(after[f.When.Field], f.When.Equals) {
			continue
		}
		b := []byte(nil)
		if p, ok := work[f.Addr(i)]; ok && len(p.data) == f.Size {
			b = p.data
		} else if b, err = s.mem.Read(ctx, link.High, f.Addr(i), f.Size, time.Minute); err != nil {
			return nil, err
		}
		if v, _ := f.Decode(b).(int); !slices.ContainsFunc(f.Options, func(o memmap.Option) bool { return o.Value == v }) {
			return nil, httpError{http.StatusBadRequest, fmt.Sprintf("pick the %s too", strings.ToLower(f.Label)), map[string]any{"field": f.Key}}
		}
	}
	// The service's own login last, so everything else is in before it changes.
	isLogin := func(addr int) bool {
		for _, f := range fields {
			if f.PanelLogin && f.Addr(i) == addr {
				return true
			}
		}
		return false
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if isLogin(a) == isLogin(b) {
			return 0
		} else if isLogin(b) {
			return -1
		}
		return 1
	})
	changed := 0
	var written []string // fields already sent, when one address of several fails
	for _, addr := range order {
		p := work[addr]
		if string(p.data) == string(p.old) {
			continue
		}
		changed++
		var journalID int64
		// Journal it first (with data_dir): a write that couldn't be undone isn't sent.
		if s.History != nil && s.History.Writes != nil {
			var keys []string
			secret := false
			for _, key := range sortedKeys(body.Values) {
				if fields[key].Addr(i) == addr {
					keys = append(keys, key)
					secret = secret || fields[key].Kind == memmap.Secret
				}
			}
			e, err := s.History.Writes.Add(history.Write{Resource: res.Key, Number: res.First + i, Fields: keys,
				Address: addr, Old: fmt.Sprintf("%x", p.old), New: fmt.Sprintf("%x", p.data), By: body.By, ByID: body.byID, Group: body.group, Secret: secret})
			if err != nil {
				return nil, partWritten(httpError{http.StatusInternalServerError, "couldn't record the write, so it wasn't sent: " + err.Error(), nil}, written)
			}
			s.log.Info("write journalled", "id", e.ID)
			journalID = e.ID
		}
		s.log.Info("writing", "resource", res.Key, "number", res.First+i, "address", fmt.Sprintf("%#06x", addr), "bytes", len(p.data))
		if err := s.sendWrite(ctx, addr, p.data, journalID, fmt.Sprintf("the panel didn't keep the write at %#06x", addr)); err != nil {
			return nil, partWritten(err, written)
		}
		for _, key := range sortedKeys(body.Values) {
			if fields[key].Addr(i) == addr {
				written = append(written, key)
			}
		}
	}
	item, err := s.readItem(ctx, res, i, time.Minute, link.High)
	if err != nil {
		return nil, partWritten(err, written)
	}
	item["changed"] = changed > 0
	if changed > 0 { // other dashboards open on it read it again
		s.cache.publish(panel.Event{"type": "config", "resource": res.Key, "items": []int{res.First + i}})
	}
	return item, nil
}

// writable: a field the app may change on this panel (memmap.Field.Writable).
// Only with a map verified for the panel's firmware series, and for fields only derived from
// Wintex (not checked on this model) only with gateway.writes_unverified.
func (s *Server) writable(f memmap.Field) bool { return f.Writable() && s.mapAllows(f) }

// restorable: a field a restore (or its undo) may write: any the app may change, and with
// gateway.codes, secrets (codes, tags, the UDL password).
func (s *Server) restorable(f memmap.Field) bool {
	return f.Restorable() && s.mapAllows(f) && (f.Kind != memmap.Secret || s.gw.Codes)
}

// mapAllows: the map says where f is on this panel well enough to write there.
func (s *Server) mapAllows(f memmap.Field) bool {
	if _, match, err := s.mapMatch(); err != nil || match != memmap.MatchExact {
		return false
	}
	return f.Status != memmap.Derived || s.gw.WritesUnverified
}

// partWritten is an item write's error once some of its fields (at other addresses) have gone in:
// it says which, so they can be checked or undone from the journal.
func partWritten(err error, written []string) error {
	if len(written) == 0 {
		return err
	}
	he, ok := err.(httpError)
	if !ok {
		he = httpError{http.StatusBadGateway, err.Error(), nil}
	}
	extra := map[string]any{"written": written}
	for k, v := range he.extra {
		extra[k] = v
	}
	return httpError{he.status, he.msg + " (" + strings.Join(written, ", ") + " had already gone in: undo them from Settings history if need be)", extra}
}

// sendWrite writes data at addr in config memory and reads it back, and records the result
// against journal entry journalID (0: none). notKept is the error when the panel holds something
// else afterwards.
func (s *Server) sendWrite(ctx context.Context, addr int, data []byte, journalID int64, notKept string) error {
	err := s.mem.Write(ctx, addr, data)
	if err == nil {
		var after []byte
		if after, err = s.mem.Read(ctx, link.High, addr, len(data), 0); err == nil && subtle.ConstantTimeCompare(after, data) != 1 {
			err = httpError{http.StatusInternalServerError, notKept, nil}
		}
	}
	if journalID != 0 && s.History != nil && s.History.Writes != nil {
		if jerr := s.History.Writes.Finish(journalID, err); jerr != nil {
			s.log.Warn("couldn't record the write's result", "id", journalID, "err", jerr)
		}
	}
	return err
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
	addr  int
}

// screens lists the virtual keypad, then the wired keypads the memory map knows.
func (s *Server) screens() []screenInfo {
	if s.display == nil {
		return nil
	}
	out := []screenInfo{{ID: "app", Label: "This app", Keys: s.gw.Keypad}}
	m, err := s.memmap()
	if err != nil {
		return out
	}
	for i, addr := range m.WiredKeypads {
		label := fmt.Sprintf("Keypad %d", i+1)
		if i < len(s.gw.KeypadNames) && s.gw.KeypadNames[i] != "" {
			label = s.gw.KeypadNames[i]
		}
		out = append(out, screenInfo{ID: fmt.Sprintf("keypad%d", i+1), Label: label, addr: addr})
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
				h = display.NewHub(display.MemoryReader{Mem: s.mem, Addr: sc.addr, LEDs: s.leds}, time.Second)
				s.wired[sc.addr] = h
			}
			return h, nil
		}
	}
	return nil, httpError{http.StatusNotFound, "no such keypad", nil}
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
		return fmt.Errorf("couldn't read the keypad screen: %w", err)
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
	if !s.gw.Keypad {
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
	// A press waits for nothing: while another action (a test's or a code's key sequence, a write)
	// is under way, it's refused rather than landing in the middle of it.
	release, err := s.actions.try(r.Context(), "pressing a key", 0)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if body.Via == "udl" {
		err = s.pressKeys(ctx, []byte{code}, func(ctx context.Context, k byte) error { return s.mem.Key(ctx, byte(keypad), k) })
	} else {
		err = s.pressKeys(ctx, []byte{code}, nil)
	}
	if err != nil {
		return httpError{http.StatusServiceUnavailable, "couldn't press the key: " + err.Error(), nil}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// pressKeys presses keys on the virtual keypad, one at a time and spaced out (so a stuck client
// can't hammer the panel), with Connect's Send Key Press unless `press` says otherwise. Keys are
// never logged: digits are codes.
func (s *Server) pressKeys(ctx context.Context, keys []byte, press func(context.Context, byte) error) error {
	if press == nil {
		press = func(ctx context.Context, k byte) error { return s.connectKey(ctx, []byte{k}) }
	}
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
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
	for _, k := range keys {
		if wait := KeyGap - time.Since(s.lastKey); wait > 0 {
			time.Sleep(wait)
		}
		err := press(ctx, k)
		s.lastKey = time.Now()
		if err != nil {
			return err
		}
	}
	s.log.Info("keypad press") // never which keys, nor how many (that would give a code's length)
	if s.display != nil {
		s.display.Poke()
	}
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
	q := r.URL.Query()
	key := q.Get("log")
	if key == "" {
		key = m.Logs[0].Key
	}
	lg, ok := m.Log(key)
	if !ok {
		return httpError{http.StatusNotFound, "no such log", nil}
	}
	if s.History == nil {
		age := CacheAge // logs are never shown stale: ?stale=1 doesn't apply
		if q.Get("fresh") != "" {
			age = 0
		}
		records, err := history.ReadLog(r.Context(), s.logSource(), s.mem, lg, link.Low, age)
		if err != nil {
			return err
		}
		entries := []map[string]any{}
		for _, rec := range slices.Backward(records) { // newest first
			e := rec.LogEvent
			entry := map[string]any{"slot": rec.Slot, "code": e.Code, "name": e.Name,
				"group": e.Group, "group_word": connect.LogGroupWords[e.Group], "parameter": e.Parameter, "areas": e.Areas, "panel_time": e.Timestamp}
			if by, ok := s.panel.SentBy(e); ok {
				entry["from_app"] = true
				if by != "" {
					entry["app_user"] = by
				}
			}
			entries = append(entries, entry)
		}
		writeJSON(w, http.StatusOK, map[string]any{"log": lg.Key, "label": lg.Label, "ordered": lg.Pointer != 0,
			"capacity": lg.Entries, "archive": false, "entries": entries})
		return nil
	}
	if q.Get("fresh") != "" {
		if err := s.History.SyncLog(r.Context(), lg, link.Normal); err != nil {
			return err
		}
	}
	limit := 200
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			return httpError{http.StatusBadRequest, "limit must be 1 to 10000", nil}
		}
		limit = n
	}
	for _, k := range []string{"from", "to"} {
		if v := q.Get(k); v != "" && !validPanelTime(v) {
			return httpError{http.StatusBadRequest, k + " must be YYYY-MM-DD or YYYY-MM-DD HH:MM:SS", nil}
		}
	}
	page := s.History.Logs.Find(history.Query{Log: lg.Key, From: q.Get("from"), To: q.Get("to"),
		Cursor: q.Get("cursor"), Limit: limit})
	var readAt any
	if t := s.History.Logs.ReadAt(lg.Key); !t.IsZero() {
		readAt = t.UTC()
	}
	// Sorted by panel time, so "ordered" for every log, the alarm log included.
	writeJSON(w, http.StatusOK, map[string]any{"log": lg.Key, "label": lg.Label, "ordered": true,
		"capacity": lg.Entries, "archive": true, "read_at": readAt, "entries": page.Entries,
		"next": page.Next, "total": page.Total})
	return nil
}

func validPanelTime(v string) bool {
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05"} {
		if _, err := time.Parse(layout, v); err == nil {
			return true
		}
	}
	return false
}

// ----------------------------------------------------------------------------- writes

// listWrites is the write journal, newest first: each write's old and new bytes, and (where the
// memory map can decode them) its fields' old and new values, so the app can say "15 → 10". An
// empty journal is an empty list, never null.
func (s *Server) listWrites(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	m, _ := s.memmap() // no map (no session yet): bytes only
	out := []writeView{}
	for _, wr := range h.Writes.List() {
		out = append(out, writeView{Write: wr, Values: decodeWrite(m, wr)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"writes": out})
	return nil
}

// writeView is a journalled write with its fields decoded.
type writeView struct {
	history.Write
	Values map[string]fieldValues `json:"values,omitempty"`
}

type fieldValues struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// decodeWrite decodes the fields a write covers whole from its old and new bytes. A field only
// partly in the write is left out, as is a code whose bytes weren't kept (history.Write.Secret).
func decodeWrite(m *memmap.Map, wr history.Write) map[string]fieldValues {
	if m == nil || wr.New == "" {
		return nil
	}
	res, ok := m.Resource(wr.Resource)
	if !ok {
		return nil
	}
	oldB, err1 := hex.DecodeString(wr.Old)
	newB, err2 := hex.DecodeString(wr.New)
	if err1 != nil || err2 != nil || len(oldB) != len(newB) {
		return nil
	}
	i := wr.Number - res.First
	if i < 0 || i >= res.Count {
		return nil
	}
	out := map[string]fieldValues{}
	for _, f := range res.Fields {
		if !f.Stored() || !slices.Contains(wr.Fields, f.Key) {
			continue
		}
		lo := f.Addr(i) - wr.Address
		if lo < 0 || lo+f.Size > len(oldB) {
			continue
		}
		out[f.Key] = fieldValues{Old: f.Decode(oldB[lo : lo+f.Size]), New: f.Decode(newB[lo : lo+f.Size])}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// undoWrite puts back the bytes a journalled write replaced, with the same checks as a PATCH:
// writes on, every area disarmed, the fields still writable, and the panel still holding exactly
// what that write sent (so a later change, from the app or the keypad, is never overwritten).
// The undo is journalled too.
func (s *Server) undoWrite(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	if !s.gw.Writes {
		return httpError{http.StatusForbidden, "writes are turned off (gateway.writes in config.yml)", nil}
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return httpError{http.StatusBadRequest, "bad write id", nil}
	}
	e, ok := h.Writes.Get(id)
	if !ok {
		return httpError{http.StatusNotFound, "no such write", nil}
	}
	var body struct {
		By string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if err := s.canUndo(e); err != nil {
		return err
	}
	release, err := s.actions.try(r.Context(), "undoing a change", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	if err := s.checkIdle(ctx); err != nil {
		return err
	}
	if e.Resource == "users" && slices.Contains(e.Fields, "code") {
		// Someone else may have been given the old code since. (A whole restore's undo needn't
		// check: it puts back codes that were all in use together.)
		m, err := s.memmap()
		if err != nil {
			return err
		}
		res, _ := m.Resource(e.Resource)
		i, _ := res.Index(e.Number)
		old, _ := hex.DecodeString(e.Old)
		if err := s.codesFree(ctx, res, map[int]string{i: memmap.CodeDigits(old)}, nil); err != nil {
			return err
		}
	}
	u, err := s.undoOne(ctx, h, e, who(r, body.By), whoID(r))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "undo": u})
	return nil
}

// undoGroup undoes every write of a journal group (a restore), newest first, with undoWrite's
// checks on each. It stops at the first that can't be undone, and says what it had undone.
func (s *Server) undoGroup(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	if !s.gw.Writes {
		return httpError{http.StatusForbidden, "writes are turned off (gateway.writes in config.yml)", nil}
	}
	var body struct {
		Group string `json:"group"`
		By    string `json:"by"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Group == "" {
		return httpError{http.StatusBadRequest, `say which "group"`, nil}
	}
	all := h.Writes.List()
	undone := map[int64]bool{}
	for _, e := range all {
		// Undo is journalled before sending. A refused attempt leaves
		// the original write to be checked again on the next try.
		if e.UndoOf != 0 && e.Result != history.Failed {
			undone[e.UndoOf] = true
		}
	}
	var todo []history.Write
	for _, e := range all {
		if e.Group == body.Group && e.UndoOf == 0 && e.Result != history.Failed && !undone[e.ID] {
			todo = append(todo, e)
		}
	}
	if len(todo) == 0 {
		return httpError{http.StatusNotFound, "nothing in that group to undo", nil}
	}
	slices.SortFunc(todo, func(a, b history.Write) int { return cmp.Compare(b.ID, a.ID) }) // newest first
	for _, e := range todo {
		if err := s.canUndo(e); err != nil {
			return err
		}
	}
	release, err := s.actions.try(r.Context(), "undoing a restore", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	if err := s.checkIdle(ctx); err != nil {
		return err
	}
	done := []int64{}
	for n, e := range todo {
		if _, err := s.undoOne(ctx, h, e, who(r, body.By), whoID(r)); err != nil {
			return stoppedAt(err, n, []map[string]any{{"undone": done}})
		}
		done = append(done, e.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "undone": done})
	return nil
}

// canUndo checks a journal entry can be undone at all: it reached the panel, its bytes were kept,
// and its fields may still be written.
func (s *Server) canUndo(e history.Write) error {
	if e.Result == history.Failed {
		return httpError{http.StatusConflict, "that write didn't reach the panel, so there's nothing to undo", map[string]any{"code": CodeNotSent}}
	}
	if e.Secret && e.New == "" {
		return httpError{http.StatusConflict, "the code before that change wasn't kept, so it can't be undone: set the code again", map[string]any{"code": CodeSecret}}
	}
	old, err1 := hex.DecodeString(e.Old)
	sent, err2 := hex.DecodeString(e.New)
	if err1 != nil || err2 != nil || len(old) != len(sent) || len(old) == 0 {
		return httpError{http.StatusInternalServerError, "that journal entry can't be read", nil}
	}
	m, err := s.memmap()
	if err != nil {
		return err
	}
	res, ok := m.Resource(e.Resource)
	if !ok {
		return httpError{http.StatusConflict, "the memory map no longer has " + e.Resource, nil}
	}
	i, ok := res.Index(e.Number)
	if !ok {
		return httpError{http.StatusConflict, "the memory map no longer has that item", nil}
	}
	for _, key := range e.Fields {
		f, ok := res.Field(key)
		if !ok || !s.restorable(f) || f.Addr(i) > e.Address || f.Addr(i)+f.Size < e.Address+len(old) {
			return httpError{http.StatusForbidden, key + " can't be changed now", nil}
		}
	}
	if s.overlapsProtected(e.Address, len(old)) {
		return httpError{http.StatusForbidden, "that address is protected", nil}
	}
	return nil
}

// checkIdle refuses while any area is armed, arming, in entry or in alarm.
func (s *Server) checkIdle(ctx context.Context) error {
	idle, err := s.panel.PanelIdle(ctx)
	if err != nil {
		return err
	}
	if !idle {
		return httpError{http.StatusLocked, "an area is armed, arming, in entry or in alarm", nil}
	}
	return nil
}

// undoOne puts one write's old bytes back, if the panel still holds what it sent. Hold the action
// lock, after canUndo and checkIdle.
func (s *Server) undoOne(ctx context.Context, h *history.Keeper, e history.Write, by, byID string) (history.Write, error) {
	old, _ := hex.DecodeString(e.Old)
	sent, _ := hex.DecodeString(e.New)
	current, err := s.mem.Read(ctx, link.High, e.Address, len(old), 0)
	if err != nil {
		return history.Write{}, err
	}
	if string(current) != string(sent) {
		return history.Write{}, httpError{http.StatusConflict, "the panel has changed since that write, so it wasn't undone",
			map[string]any{"code": CodeChangedSince, "current": fmt.Sprintf("%x", current)}}
	}
	u, err := h.Writes.Add(history.Write{Resource: e.Resource, Number: e.Number, Fields: e.Fields,
		Address: e.Address, Old: e.New, New: e.Old, By: by, ByID: byID, UndoOf: e.ID, Secret: e.Secret})
	if err != nil {
		return history.Write{}, httpError{http.StatusInternalServerError, "couldn't record the undo, so it wasn't sent: " + err.Error(), nil}
	}
	s.log.Info("undoing a write", "id", e.ID, "as", u.ID, "resource", e.Resource, "number", e.Number, "by", u.By, "by_id", u.ByID)
	if err := s.sendWrite(ctx, e.Address, old, u.ID, fmt.Sprintf("the panel didn't keep the undo at %#06x", e.Address)); err != nil {
		return history.Write{}, err
	}
	return u, nil
}

// ----------------------------------------------------------------------------- snapshots

func (s *Server) history() (*history.Keeper, error) {
	if s.History == nil {
		return nil, httpError{http.StatusNotImplemented, "snapshots are off: set data_dir in config.yml", nil}
	}
	return s.History, nil
}

func (s *Server) listSnapshots(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": h.Snapshots.List()})
	return nil
}

func (s *Server) takeSnapshot(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	snap, added, err := h.Snapshot(r.Context(), "taken by hand")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshot": snap, "new": added})
	return nil
}

func (s *Server) diffSnapshots(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	a, errA := strconv.Atoi(r.PathValue("a"))
	b, errB := strconv.Atoi(r.PathValue("b"))
	if errA != nil || errB != nil {
		return httpError{http.StatusNotFound, "no such snapshot", nil}
	}
	sa, sb, diff, err := h.Diff(a, b)
	if errors.Is(err, history.ErrNoSnapshot) {
		return httpError{http.StatusNotFound, "no such snapshot", nil}
	}
	if err != nil {
		return httpError{http.StatusUnprocessableEntity, err.Error(), nil}
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": sa, "to": sb, "changes": diff.Changes, "unmapped": diff.Unmapped})
	return nil
}

// -------------------------------------------------------------------------------- alerts

// Log codes the alerts look for.
var (
	codeResetAfterAlarm = 45
	codesArmFailed      = []int{33, 85}                                 // exit error, arm failed
	codesArming         = []int{32, 33, 35, 37, 38, 43, 78, 79, 80, 85} // any arming attempt or outcome
)

func (s *Server) getAlerts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	flags, err := s.areaFlagsShown(ctx)
	if err != nil {
		return err
	}
	snap := s.panel.Snapshot()
	areas := []map[string]any{}
	needed := false
	for n := 1; n <= s.panel.AreaCount(); n++ {
		alarm, rr := flags.Has(connect.FlagAlarm, n), flags.Has(connect.FlagResetRequired, n)
		areas = append(areas, map[string]any{"area": n, "state": flags.State(n), "alarm": alarm,
			"reset_required": rr, "resettable": panel.Resettable(flags, n)})
		needed = needed || alarm || rr
	}
	out := map[string]any{"areas": areas, "conditions": snap["conditions"], "alarms": []map[string]any{},
		"alarms_error": nil, "last_reset": nil, "arm_failed": nil, "system_flags": nil, "system": nil, "reset": s.gw.Reset,
		"area_flags": hex.EncodeToString(flags.Data)} // all 72 flags, raw: for mapping ones we don't decode (chime?)

	// The panel-wide conditions (connect.SystemFlags, from the firmware): those set, each with
	// what it means for whoever looks after the alarm. "system" stays null when they can't be read.
	if data, err := s.systemFlagsShown(ctx); err == nil && len(data) > 1 {
		out["system_flags"] = hex.EncodeToString(data)
		system := []map[string]any{}
		for _, n := range connect.SystemFlagsSet(data) {
			system = append(system, map[string]any{"flag": n, "name": connect.SystemFlags[n], "kind": connect.SystemFlagKind(n)})
		}
		out["system"] = system
	}

	lastReset := ""
	if s.History != nil {
		if p := s.History.Logs.Find(history.Query{Log: "system", Codes: []int{codeResetAfterAlarm}, Limit: 1}); len(p.Entries) > 0 {
			lastReset = p.Entries[0].PanelTime
		}
		if p := s.History.Logs.Find(history.Query{Log: "system", Codes: codesArming, Limit: 1}); len(p.Entries) > 0 &&
			slices.Contains(codesArmFailed, p.Entries[0].Code) {
			out["arm_failed"] = p.Entries[0]
		}
	}
	if needed {
		alarms, last, err := s.alarmsSinceReset(ctx, lastReset)
		if err != nil {
			out["alarms_error"] = err.Error()
			if errors.Is(err, panelmem.ErrBusy) {
				out["alarms_error_code"] = CodeUDLBusy
			}
		} else {
			out["alarms"] = alarms
			lastReset = last
		}
	}
	if lastReset != "" {
		out["last_reset"] = lastReset
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// logSource reads the system log over Connect, when the panel service can.
func (s *Server) logSource() history.LogSource {
	src, _ := s.panel.(history.LogSource)
	return src
}

// alarmsSinceReset reads the panel's alarm log (20 entries) and keeps those after the last
// "Reset After Alarm", newest first. Without the archive, the system log is read to find it.
func (s *Server) alarmsSinceReset(ctx context.Context, lastReset string) ([]map[string]any, string, error) {
	m, err := s.memmap()
	if err != nil {
		return nil, "", err
	}
	if lastReset == "" && s.History == nil {
		records, err := history.ReadLog(ctx, s.logSource(), s.mem, m.Logs[0], link.Normal, CacheAge)
		if err != nil {
			return nil, "", err
		}
		for _, rec := range records {
			if rec.Code == codeResetAfterAlarm && rec.Timestamp > lastReset {
				lastReset = rec.Timestamp
			}
		}
	}
	lg, ok := m.Log("alarm")
	if !ok {
		return nil, lastReset, errors.New("the memory map has no alarm log")
	}
	records, err := history.ReadPanelLog(ctx, s.mem, lg, link.Normal, 30*time.Second)
	if err != nil {
		return nil, lastReset, err
	}
	slices.SortFunc(records, func(a, b history.Record) int { return strings.Compare(b.Timestamp, a.Timestamp) })
	out := []map[string]any{}
	for _, rec := range records {
		if rec.Timestamp <= lastReset {
			continue
		}
		e := rec.LogEvent
		out = append(out, map[string]any{"code": e.Code, "name": e.Name, "group": e.Group,
			"parameter": e.Parameter, "areas": e.Areas, "panel_time": e.Timestamp})
	}
	return out, lastReset, nil
}

func (s *Server) link() *link.Link {
	if lk, ok := s.panel.(display.Linker); ok {
		return lk.Link()
	}
	return nil
}

// resetArea resets an area after an alarm, as a user's code at a keypad would: only when it's in
// alarm but not set (panel.Resettable). Never when an engineer or anti-code reset is due, which
// the panel itself doesn't check.
func (s *Server) resetArea(w http.ResponseWriter, r *http.Request) error {
	if !s.gw.Reset {
		return httpError{http.StatusForbidden, "resets are turned off (gateway.reset)", nil}
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > s.panel.AreaCount() {
		return httpError{http.StatusNotFound, "no such area", nil}
	}
	release, err := s.actions.try(r.Context(), "resetting an area", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	flags, err := s.panel.AreaFlagsNow(ctx, link.High)
	if err != nil {
		return err
	}
	// The panel would reset an area waiting for an engineer reset too (panel.EngineerResetDue).
	if panel.EngineerResetDue(flags, n) {
		return httpError{http.StatusConflict, "this area needs an engineer or anti-code reset: enter one at a keypad",
			map[string]any{"code": CodeEngineerReset}}
	}
	if !panel.Resettable(flags, n) {
		msg := "the area doesn't need a reset"
		if st := flags.State(n); st != "disarmed" && st != "triggered" {
			msg = "the area is set, arming or in entry: unset it first"
		}
		return httpError{http.StatusConflict, msg, map[string]any{"code": CodeNotReset, "state": flags.State(n)}}
	}
	s.panel.NoteCommand(panel.Sent{Action: panel.SentReset, Areas: panel.AreaBit(n), By: sender(r, "", "")})
	ok, err := s.panel.ResetArea(ctx, n)
	if err != nil {
		return err
	}
	if !ok {
		return httpError{http.StatusConflict, "the panel refused the reset", map[string]any{"code": CodeRefused}}
	}
	s.log.Info("area reset", "area", n, "by", who(r, ""))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "area": n})
	return nil
}

// --------------------------------------------------------------------------------- clock

// readClock reads the panel's clock and its drift from the server's (positive: the panel is
// ahead).
func (s *Server) readClock(ctx context.Context, read func(context.Context) ([]byte, error)) (time.Time, time.Duration, error) {
	before := time.Now()
	data, err := read(ctx)
	if err != nil {
		return time.Time{}, 0, err
	}
	mid := before.Add(time.Since(before) / 2)
	t, err := connect.ParseDateTime(data, s.Location)
	if err != nil {
		return time.Time{}, 0, err
	}
	// The panel shows whole seconds: on average it's half a second past what it says.
	return t, t.Add(500 * time.Millisecond).Sub(mid).Round(time.Second), nil
}

func (s *Server) clockJSON(t time.Time, drift time.Duration) map[string]any {
	return map[string]any{"panel_time": t.Format("2006-01-02 15:04:05"),
		"server_time":   time.Now().In(s.Location).Format("2006-01-02 15:04:05"),
		"drift_seconds": int(drift / time.Second), "time_zone": s.Location.String(), "settable": s.gw.Clock}
}

func (s *Server) getClock(w http.ResponseWriter, r *http.Request) error {
	t, drift, err := s.readClock(r.Context(), s.clockShown)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.clockJSON(t, drift))
	return nil
}

func (s *Server) setClock(w http.ResponseWriter, r *http.Request) error {
	out, err := s.SetClock(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// SetClock sets the panel's clock to the server's time (never a time a client sends: that
// avoids time zone mistakes), on a whole second, and reads it back. POST /v1/clock and Home
// Assistant's Set panel clock button both use it. Errors are httpErrors where they're refusals.
func (s *Server) SetClock(ctx context.Context) (map[string]any, error) {
	if !s.gw.Clock {
		return nil, httpError{http.StatusForbidden, "setting the clock is turned off (gateway.clock)", nil}
	}
	l := s.link()
	if l == nil {
		return nil, panel.ErrNoSession
	}
	release, err := s.actions.try(ctx, "setting the clock", time.Minute)
	if err != nil {
		return nil, err
	}
	defer release()
	idle, err := s.panel.PanelIdle(ctx)
	if err != nil {
		return nil, err
	}
	if !idle {
		return nil, httpError{http.StatusLocked, "an area is armed, arming, in entry or in alarm", nil}
	}
	now := func(ctx context.Context) ([]byte, error) { return s.clockNow(ctx, link.High) }
	_, before, err := s.readClock(ctx, now)
	if err != nil {
		return nil, err
	}
	next := time.Now().Truncate(time.Second).Add(time.Second)
	time.Sleep(time.Until(next))
	s.panel.NoteCommand(panel.Sent{Action: panel.SentClock})
	ok, err := l.Acked(ctx, link.High, connect.CmdSetDateTime, connect.DateTimeBody(next.In(s.Location)))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, httpError{http.StatusConflict, "the panel refused to set its clock (Connect command 24)", map[string]any{"code": CodeRefused}}
	}
	t, after, err := s.readClock(ctx, now)
	if err != nil {
		return nil, err
	}
	s.log.Info("panel clock set", "drift_before_s", int(before/time.Second), "drift_after_s", int(after/time.Second))
	out := s.clockJSON(t, after)
	out["drift_before_seconds"] = int(before / time.Second)
	return out, nil
}

// ----------------------------------------------------------------------------------- raw

// liveProtected are the live-memory ranges never read out (typed codes).
func (s *Server) liveProtected() [][2]int {
	if info, ok := s.panel.Info(); ok {
		if m, _ := memmap.Resolve(info.Model, info.Firmware); m != nil {
			return m.LiveProtected
		}
	}
	return nil
}

// rules are the connected panel's (memmap.Rules), or the Premier Elite's until its model is known.
func (s *Server) rules() memmap.Rules {
	m, _ := s.memmap()
	return memmap.RulesFor(m)
}

func matchName(m memmap.Match) string {
	switch m {
	case memmap.MatchExact:
		return "exact"
	case memmap.MatchCompatible:
		return "compatible" // another firmware series: settings are read-only
	}
	return "none"
}

// configSize is the connected model's config memory in bytes: its map's, or the Elite 64's 32 KB
// while the model isn't known or has no map.
func (s *Server) configSize() int {
	if info, ok := s.panel.Info(); ok {
		if m := memmap.For(info.Model, info.Firmware); m != nil {
			return m.ConfigBytes()
		}
	}
	return udl.ConfigSize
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
	if body.Region == udl.Config {
		size = s.configSize()
	}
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
	ranges := s.liveProtected()
	if body.Region == udl.Config {
		ranges = memmap.Ranges(s.gw.Protected)
	}
	for _, rg := range ranges {
		lo, hi := max(rg[0], addr), min(rg[1], addr+n)
		if lo < hi {
			clear(data[lo-addr : hi-addr])
			redacted = append(redacted, [2]int{lo, hi})
		}
	}
	secret := [][2]int{} // codes and passwords in the answer, for whoever shows it to hide
	if m, _ := s.memmap(); m != nil && body.Region == udl.Config {
		for _, rg := range memmap.Ranges(m.SecretRanges()) {
			if lo, hi := max(rg[0], addr), min(rg[1], addr+n); lo < hi {
				secret = append(secret, [2]int{lo, hi})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"region": body.Region, "address": addr, "length": n,
		"data": hex.EncodeToString(data), "redacted": redacted, "secret": secret})
	return nil
}
