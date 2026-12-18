// Matching the panel's log to the commands this service sent it.

package panel

import (
	"sync"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
)

// The panel logs a remote arm, part arm or unset without a user: Connect logs in with the UDL
// password, not as one of the panel's users. So the service remembers each command it sends,
// and a log entry of the right kind, for the same area (or zone), that comes within SentWindow
// of one counts as that command. An arm's last entry ("Armed") comes after the exit delay, so
// once an arm's first entry matches, the area's "Armed" entries match it too until the area is
// unset, set again or MaxExit has passed.
//
// A keypad user's arm or unset logs the user's number, so it isn't taken for the app's. What
// can't be told apart: the engineer (user 0) arming or unsetting the same area at a keypad, an
// omit of the same zone, or a reset or clock change at a keypad, all within the window.

// Actions of a Sent command.
const (
	SentArm       = "arm" // a full or part arm
	SentDisarm    = "disarm"
	SentReset     = "reset"
	SentOmit      = "omit"
	SentReinstate = "reinstate"
	SentClock     = "clock"
	SentOutput    = "output" // a PC output
)

const (
	// SentWindow is how soon after a command the entries it causes must come.
	SentWindow = 10 * time.Second
	// MaxExit is how long after an arm its "Armed" entry may still come (the exit delay).
	MaxExit = 10 * time.Minute
	// sentEarly allows for the panel's whole seconds when an entry's time is worked out from the
	// panel's clock.
	sentEarly = 2 * time.Second
	sentKeep  = 24 * time.Hour // commands are kept this long, for reads of the panel's log
	sentMax   = 500
)

// Sent is a command this service sent the panel.
type Sent struct {
	Action string
	Areas  int // bitmap, area 1 = bit 0; 0 for commands not about an area
	Zone   int // omit and reinstate
	// By is who asked: the user signed in to the app, "Home Assistant", or "" when not known.
	By string
	At time.Time
}

// sentLog keeps the commands sent and matches log entries to them. It has its own lock, so it
// can be used with Service.mu held.
type sentLog struct {
	mu     sync.Mutex
	sent   []Sent       // oldest first
	arming map[int]Sent // per area: the arm whose first entry matched, until it's unset
	// offset is the panel's clock (read as if UTC) less the server's, from the last live entry;
	// it turns the panel time of an entry read from the panel's log into server time.
	offset      time.Duration
	offsetKnown bool
}

func newSentLog() *sentLog { return &sentLog{arming: map[int]Sent{}} }

func (l *sentLog) note(c Sent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c.At.IsZero() {
		c.At = time.Now()
	}
	l.sent = append(l.sent, c)
	cut := 0
	for cut < len(l.sent) && (len(l.sent)-cut > sentMax || c.At.Sub(l.sent[cut].At) > sentKeep) {
		cut++
	}
	l.sent = l.sent[cut:]
}

// entry kinds, by what can cause them.
type sentKind int

const (
	kindNone      sentKind = iota
	kindRemote             // Remote Command (113): logged with every remote command
	kindArmStart           // Exit Started
	kindArmed              // an arm's outcome: Open/Close, Part Armed, Part Arm n
	kindRemoteArm          // Remote Open/Close or Remote Part Arm n, armed: at the start or the end
	kindArmFail            // Exit Error, Arm Failed
	kindDisarm             // any of those, disarmed
	kindReset              // Reset After Alarm
	kindOmit
	kindReinstate
	kindClock // Date Changed, Time Changed
)

// userLogs are the codes whose parameter is a user (the dashboard's USER_EVENTS). A remote
// command logs 0 there, a keypad user their number.
var userLogs = map[int]bool{31: true, 37: true, 38: true, 41: true, 42: true, 77: true, 78: true, 79: true,
	80: true, 83: true, 84: true}

// Log groups (connect.LogGroupWords).
const (
	groupDisarmed   = 5
	groupArmed      = 6
	groupOmitted    = 7
	groupReinstated = 8
)

// byUser says whether a user's number is logged with the entry: a keypad, tag or keyfob's doing.
func byUser(ev connect.LogEvent) bool { return userLogs[ev.Code] && ev.Parameter != 0 }

func kindOf(ev connect.LogEvent) sentKind {
	remote := ev.Code == 42 || (ev.Code >= 207 && ev.Code <= 209)
	armCode := remote || ev.Code == 37 || ev.Code == 38 || ev.Code == 41 || (ev.Code >= 78 && ev.Code <= 80)
	switch {
	case ev.Code == 113:
		return kindRemote
	case ev.Code == 32:
		return kindArmStart
	case ev.Code == 33 || ev.Code == 85:
		return kindArmFail
	case ev.Code == 45:
		return kindReset
	case ev.Code == 56 || ev.Code == 57:
		return kindClock
	case armCode && ev.Group == groupDisarmed:
		return kindDisarm
	case remote && ev.Group == groupArmed:
		return kindRemoteArm
	case armCode && ev.Code != 41 && ev.Group == groupArmed:
		return kindArmed
	case connect.IsZoneLog(ev.Code) && ev.Group == groupOmitted:
		return kindOmit
	case connect.IsZoneLog(ev.Code) && ev.Group == groupReinstated:
		return kindReinstate
	}
	return kindNone
}

// fits says whether a command of this action can cause an entry of this kind.
func fits(k sentKind, action string) bool {
	switch k {
	case kindRemote:
		return true
	case kindArmStart, kindArmed, kindRemoteArm, kindArmFail:
		return action == SentArm
	case kindDisarm:
		return action == SentDisarm
	case kindReset:
		return action == SentReset || action == SentDisarm // an unset after an alarm resets first
	case kindOmit:
		return action == SentOmit
	case kindReinstate:
		return action == SentReinstate
	case kindClock:
		return action == SentClock
	}
	return false
}

// recent finds the newest command that fits an entry of kind k at server time at (l.mu held).
func (l *sentLog) recent(ev connect.LogEvent, k sentKind, at time.Time) (Sent, bool) {
	for i := len(l.sent) - 1; i >= 0; i-- {
		c := l.sent[i]
		if at.Before(c.At.Add(-sentEarly)) || at.After(c.At.Add(SentWindow)) || !fits(k, c.Action) {
			continue
		}
		switch k {
		case kindOmit, kindReinstate:
			if ev.Parameter != c.Zone {
				continue
			}
		case kindRemote, kindClock:
		default:
			if ev.Areas != 0 && c.Areas != 0 && ev.Areas&c.Areas == 0 {
				continue
			}
		}
		return c, true
	}
	return Sent{}, false
}

// live matches an entry Connect pushed as it happened (at is when it arrived), and follows the
// areas' arms so that an "Armed" after the exit delay is matched too. Entries must come in order.
func (l *sentLog) live(ev connect.LogEvent, at time.Time) (Sent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, err := time.Parse(time.DateTime, ev.Timestamp); err == nil {
		l.offset, l.offsetKnown = t.Sub(at), true
	}
	k := kindOf(ev)
	if k == kindNone {
		return Sent{}, false
	}
	user := byUser(ev)
	var c Sent
	ok := false
	if !user {
		c, ok = l.recent(ev, k, at)
	}
	areas := func(f func(a int)) {
		for a := 1; a <= 64; a++ {
			if ev.Areas>>(a-1)&1 == 1 {
				f(a)
			}
		}
	}
	switch k {
	case kindArmStart, kindRemoteArm:
		if ok {
			areas(func(a int) { l.arming[a] = c })
			return c, true
		}
		if k == kindArmStart || user {
			areas(func(a int) { delete(l.arming, a) }) // someone else's arm
			return Sent{}, false
		}
		return l.armedBy(ev, at, areas)
	case kindArmed:
		if ok {
			return c, true
		}
		if user {
			areas(func(a int) { delete(l.arming, a) })
			return Sent{}, false
		}
		return l.armedBy(ev, at, areas)
	case kindArmFail, kindDisarm:
		areas(func(a int) { delete(l.arming, a) })
	}
	return c, ok
}

// armedBy matches an "Armed" entry to the arm whose exit delay is running in its areas.
func (l *sentLog) armedBy(ev connect.LogEvent, at time.Time, areas func(func(int))) (Sent, bool) {
	var found Sent
	ok := false
	areas(func(a int) {
		if c, has := l.arming[a]; has && !ok {
			if at.Sub(c.At) <= MaxExit {
				found, ok = c, true
			} else {
				delete(l.arming, a)
			}
		}
	})
	return found, ok
}

// read matches an entry read from the panel's log, by its panel time. It can't follow an arm
// through its exit delay, so an "Armed" read this way matches only within SentWindow; nor can it
// match before a live entry has shown how the panel's clock compares with the server's.
func (l *sentLog) read(ev connect.LogEvent) (Sent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := kindOf(ev)
	t, err := time.Parse(time.DateTime, ev.Timestamp)
	if k == kindNone || byUser(ev) || err != nil || !l.offsetKnown {
		return Sent{}, false
	}
	return l.recent(ev, k, t.Add(-l.offset))
}

// NoteCommand records a command just before it's sent (its log entries can come before the
// panel's ACK), so the panel's log entries for it can say who sent it (SentBy, and the from_app
// and app_user of a live log event). A command the panel refuses is kept: what it logs, such as
// Arm Failed, is still the app's.
func (s *Service) NoteCommand(c Sent) {
	s.sent.note(c)
}

// SentBy says whether a log entry read from the panel's log records a command this service sent,
// and who asked for it ("" when not known).
func (s *Service) SentBy(ev connect.LogEvent) (by string, ok bool) {
	c, ok := s.sent.read(ev)
	return c.By, ok
}

// AreaBit is the bitmap of one area, for Sent.Areas.
func AreaBit(area int) int {
	if area < 1 || area > 64 {
		return 0
	}
	return 1 << (area - 1)
}
