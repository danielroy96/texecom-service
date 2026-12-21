// Package panel is the service's core: one Connect session with the panel, kept alive and
// re-established, published to Home Assistant over MQTT, and offered to the gateway API.
//
// The service holds one logged-in Connect session. It subscribes to zone, area, user and log
// events, and sends a command at least every 25 s because the panel drops an idle session after
// 60 s. Those idle commands also re-read zone states and the area flags, so a missed event
// corrects itself.
//
// Home Assistant gets, all on one "Texecom alarm" device:
//   - an alarm panel per configured area, with "ready to arm" and "last changed by" sensors;
//   - per used zone: a binary sensor, plus tamper and fault binary sensors;
//   - per wireless device: battery (low or not) and supervision fault binary sensors;
//   - panel conditions: mains power, battery low, panel tamper and panel fault binary sensors
//     (kept across restarts in a retained topic), power readings, and an event entity for the
//     panel's log;
//   - a Set panel clock button, when the gateway sets the clock (SetClock).
package panel

import (
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielroy96/texecom-service/internal/codeguard"
	"github.com/danielroy96/texecom-service/internal/config"
	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
)

// Broker is the MQTT client, as the service uses it.
type Broker interface {
	Publish(topic string, payload []byte, retain bool)
	Subscribe(topic string)
	Unsubscribe(topic string)
}

// Timing holds the service's intervals, so tests can shorten them.
type Timing struct {
	Idle            time.Duration // keep-alive and re-check; the panel drops a session after 60 s idle
	Power           time.Duration
	Settle          time.Duration // early bytes get lost while the bridge sets up; Texecom asks for >= 0.5 s
	ReconnectMax    time.Duration
	Duplicate       time.Duration // a repeat of an area's last successful command is dropped (a double tap)
	EventPriority   time.Duration // a flag read doesn't override an area event this recent
	FlagsAfterEvent time.Duration // re-read the area flags this soon after an event, for "ready to arm"
	ChangedBy       time.Duration // who changed an area: our command, or a user's code/tag, this recently
	Link            link.Options
}

func DefaultTiming() Timing {
	return Timing{Idle: 25 * time.Second, Power: 60 * time.Second, Settle: 2 * time.Second,
		ReconnectMax: 60 * time.Second, Duplicate: 60 * time.Second, EventPriority: 5 * time.Second,
		FlagsAfterEvent: time.Second, ChangedBy: 30 * time.Second}
}

// Mains from the power readings (the panel logs mains failing, not coming back). With mains
// about 300 mA flows at 13.6 V; on battery the current reads 0 and the voltage drops under 13 V.
// One reading can be wrong, so "on battery" takes two in a row (after metaljay/ha-texecom).
const (
	mainsVoltage    = 13.3
	batteryReadings = 2
)

// Bytes per area bitmap, and areas, by panel size (zones).
var (
	areaBytes = map[int]int{12: 1, 24: 1, 48: 1, 64: 1, 88: 1, 168: 2, 640: 8}
	areaCount = map[int]int{12: 2, 24: 2, 48: 4, 64: 4, 88: 8, 168: 16, 640: 64}
)

// Default HA device class by zone type, when config.yml doesn't say.
var zoneDeviceClass = map[int]string{1: "door", 2: "door", 3: "motion", 4: "window", 9: "smoke", 11: "gas"}

// Command is an arm or disarm request for an area.
type Command struct {
	Area   int
	Action string // arm_away | disarm
}

// Event is one item on the gateway's event stream.
type Event map[string]any

type done struct {
	action string
	at     time.Time
}

type seen struct {
	user int
	at   time.Time
}

type Service struct {
	cfg     *config.Config
	sec     config.Secrets
	broker  Broker
	timing  Timing
	log     *slog.Logger
	base    string
	disco   string
	areaCfg map[int]config.Area

	commands chan Command
	wake     chan struct{}

	mu                 sync.Mutex
	areaState          map[int]string // configured areas; "" until known
	areaEventAt        map[int]time.Time
	areaAttrs          map[int]map[string]any
	areaReady          map[int]bool
	areaFlags          *connect.AreaFlags
	flagsDue           time.Time
	zoneDetails        map[int]connect.ZoneDetails
	zoneState          map[int]connect.ZoneState
	users              map[int]string
	fetching           map[int]bool
	lastUser           *seen
	lastOwn            map[int]time.Time
	ownBy              map[int]string // who sent our last command for an area ("Home Assistant", or the app's user)
	sent               *sentLog       // the commands sent, for matching log entries to them (own lock)
	tampers            map[string]bool
	faults             map[string]bool
	mains              *bool
	conditionsRestored bool
	batteryRun         int
	info               *connect.PanelInfo
	areaBytes          int
	power              *connect.Power
	powerRaw           []byte
	powerAt            time.Time
	alive              bool
	link               *link.Link
	queued             map[Command]bool
	lastDone           map[int]done
	listeners          map[int]chan Event
	nextListener       int
	outputs            map[int]OutputState // by Connect output location, from OUTPUT messages
	wireless           map[int]bool        // zones with a wireless device (SetWirelessZones, or a log entry about one)
	wirelessFaults     map[wirelessFault]bool
	wirelessKnown      bool // SetWirelessZones has said, so the other zones have none

	// Guard counts wrong ALARM_CODEs from Home Assistant's disarm. New gives one kept in memory;
	// main replaces it with one kept in data_dir that reports lockouts (CodeLockout).
	Guard *codeguard.Guard

	// SetClock sets the panel's clock to the server's time. main sets it when the gateway can
	// (gateway.clock), before MQTT starts, and Home Assistant then gets a Set panel clock button.
	SetClock  func(context.Context) error
	clockBusy atomic.Bool // a press is being handled
}

// OutputState is one output location's state: a bit per output, when it was read or reported,
// and how: "read" (Connect's Get Outputs, at the start of each session) or "message" (an OUTPUT
// message from the panel).
type OutputState struct {
	Location int       `json:"location"`
	Name     string    `json:"name"`
	State    byte      `json:"state"`
	At       time.Time `json:"at"`
	Source   string    `json:"source"`
}

func New(cfg *config.Config, sec config.Secrets, broker Broker, timing Timing) *Service {
	s := &Service{cfg: cfg, sec: sec, broker: broker, timing: timing, log: slog.With("component", "panel"),
		base: cfg.MQTT.Topic, disco: cfg.MQTT.DiscoveryPrefix, areaCfg: map[int]config.Area{},
		commands: make(chan Command, 32), wake: make(chan struct{}, 1),
		areaState: map[int]string{}, areaEventAt: map[int]time.Time{}, areaAttrs: map[int]map[string]any{},
		areaReady: map[int]bool{}, zoneDetails: map[int]connect.ZoneDetails{},
		zoneState: map[int]connect.ZoneState{}, users: map[int]string{}, fetching: map[int]bool{},
		lastOwn: map[int]time.Time{}, ownBy: map[int]string{}, tampers: map[string]bool{}, faults: map[string]bool{},
		areaBytes: 1, queued: map[Command]bool{}, lastDone: map[int]done{}, listeners: map[int]chan Event{},
		outputs: map[int]OutputState{}, wireless: map[int]bool{}, wirelessFaults: map[wirelessFault]bool{}, sent: newSentLog(), Guard: codeguard.New(codeguard.Defaults("home_assistant", ""))}
	for _, a := range cfg.Areas {
		s.areaCfg[a.Number] = a
		s.areaState[a.Number] = ""
		s.areaAttrs[a.Number] = map[string]any{"changed_by": nil}
	}
	return s
}

// ------------------------------------------------------------------------------------ helpers

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func slug(text string) string {
	return strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(text), "_"), "_")
}

// EventTypes are the panel log's event entity types.
var EventTypes = func() []string {
	set := map[string]bool{}
	for _, name := range connect.LogEvents {
		set[slug(name)] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}()

// IsDuplicate: `action` is what last succeeded for the area, and recently. Only the most recent
// success counts, so disarm, arm, disarm within the window all run. It never looks at the
// area's state: that can be stale, and skipping a real disarm is worse than a duplicate.
func IsDuplicate(last *done, action string, now time.Time, window time.Duration) bool {
	return last != nil && last.action == action && now.Sub(last.at) < window
}

func (s *Service) pub(topic string, payload any, retain bool) {
	var data []byte
	switch p := payload.(type) {
	case string:
		data = []byte(p)
	default:
		var err error
		if data, err = json.Marshal(p); err != nil {
			s.log.Error("can't encode MQTT payload", "topic", topic, "err", err)
			return
		}
	}
	s.broker.Publish(topic, data, retain)
}

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
