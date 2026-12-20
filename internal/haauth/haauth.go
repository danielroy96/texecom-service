// Package haauth checks a Home Assistant user's access token with Home Assistant itself, so the
// gateway can tell who is asking for a change and refuse anyone who isn't a Home Assistant admin.
//
// The app sends the signed-in user's own access token with every request that changes the panel.
// The gateway asks Home Assistant whose it is, over Home Assistant's websocket API
// (auth/current_user, the one place it says whether a user is an admin). The gateway token alone
// is then no longer enough to change the panel: whoever holds it also needs a person's sign-in.
//
// Home Assistant counts a token it rejects as a failed login from this machine, and with
// login_attempts_threshold set it bans the address. On a lab where this machine is also Home
// Assistant's reverse proxy, a ban would cut off Home Assistant's web access, so the checker
// keeps rejections rare:
//
//   - A token that isn't a well-formed access token, or whose expiry has passed, is refused here
//     without asking Home Assistant. A stale token, the everyday case, never counts.
//   - Home Assistant's answer is kept: a user for GoodFor (never past the token's expiry), a
//     rejected token for BadFor, so each bad token is asked about once.
//   - At most MaxRejected rejections are risked in any Window. After that, tokens not already
//     known are refused here until the window has passed (PausedError).
package haauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// User is a Home Assistant user, as Home Assistant describes them.
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Admin bool   `json:"is_admin"`
}

// Options sets up a Checker.
type Options struct {
	// URL is Home Assistant as this service reaches it ("http://192.168.0.11").
	URL string
	// Users, if any, are the only Home Assistant users (by name or user ID, any case) allowed to
	// change the panel. Empty: every admin.
	Users []string
	// GoodFor is how long Home Assistant's answer about a token is kept. It bounds how long a
	// user who loses admin, or whose sign-in is revoked, can go on.
	GoodFor time.Duration
	// BadFor is how long a token Home Assistant rejected is refused without asking again.
	BadFor time.Duration
	// MaxRejected rejections are risked in each Window; past that, unknown tokens are refused here.
	MaxRejected int
	Window      time.Duration
	// Timeout is how long Home Assistant has to answer.
	Timeout time.Duration
}

// Defaults: answers kept a minute, rejections ten minutes, and at most two rejections an hour,
// well under the five failed logins a typical login_attempts_threshold allows.
func Defaults(haURL string, users []string) Options {
	return Options{URL: haURL, Users: users, GoodFor: time.Minute, BadFor: 10 * time.Minute,
		MaxRejected: 2, Window: time.Hour, Timeout: 5 * time.Second}
}

var (
	// ErrMissing: no token was sent.
	ErrMissing = errors.New("no Home Assistant sign-in was sent")
	// ErrRejected: the token isn't one, has expired, or Home Assistant doesn't accept it.
	ErrRejected = errors.New("Home Assistant doesn't accept this sign-in")
	// ErrUnreachable wraps a failure to get an answer from Home Assistant.
	ErrUnreachable = errors.New("couldn't check the sign-in with Home Assistant")
)

// NotAdminError: the user is signed in but isn't a Home Assistant admin.
type NotAdminError struct{ User User }

func (e NotAdminError) Error() string { return e.User.Name + " isn't a Home Assistant admin" }

// NotAllowedError: the user is an admin but not one of Options.Users.
type NotAllowedError struct{ User User }

func (e NotAllowedError) Error() string {
	return e.User.Name + " isn't one of the Home Assistant users allowed to change the alarm"
}

// PausedError: Home Assistant has rejected too many tokens lately, so new ones aren't checked
// until Wait has passed.
type PausedError struct{ Wait time.Duration }

func (e PausedError) Error() string {
	return "sign-in checks are paused after too many rejected sign-ins"
}

// Checker checks tokens. It's safe for concurrent use.
type Checker struct {
	opts  Options
	ws    string // the websocket URL
	allow map[string]bool
	log   *slog.Logger

	mu       sync.Mutex
	now      func() time.Time
	good     map[[32]byte]goodEntry
	bad      map[[32]byte]time.Time // rejected tokens, until when they're refused
	rejected []time.Time            // when Home Assistant rejected a token, within Window
	calls    map[[32]byte]*call     // checks under way, so a token is asked about once at a time

	// ask is how Home Assistant is asked (tests replace it). It returns (nil, nil) for a
	// token Home Assistant rejects.
	ask func(ctx context.Context, token string) (*User, error)
}

type goodEntry struct {
	user  User
	until time.Time
}

type call struct {
	done chan struct{}
	user *User
	err  error
}

// New makes a checker for Home Assistant at opts.URL.
func New(opts Options) (*Checker, error) {
	u, err := url.Parse(opts.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("home_assistant.url %q: want http://host[:port] or https://…", opts.URL)
	}
	u.Scheme = map[string]string{"http": "ws", "https": "wss"}[u.Scheme]
	u.Path = strings.TrimSuffix(u.Path, "/") + "/api/websocket"
	if opts.MaxRejected < 1 {
		opts.MaxRejected = 1
	}
	c := &Checker{opts: opts, ws: u.String(), allow: map[string]bool{}, log: slog.With("component", "haauth"),
		now: time.Now, good: map[[32]byte]goodEntry{}, bad: map[[32]byte]time.Time{}, calls: map[[32]byte]*call{}}
	for _, name := range opts.Users {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			c.allow[name] = true
		}
	}
	c.ask = c.askHA
	return c, nil
}

// SetClock replaces the checker's clock (tests).
func (c *Checker) SetClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// SetAsk replaces how Home Assistant is asked (tests).
func (c *Checker) SetAsk(ask func(ctx context.Context, token string) (*User, error)) { c.ask = ask }

// Check says whose token this is, if they may change the panel: a Home Assistant admin, and one
// of Options.Users when that's set. The errors are ErrMissing, ErrRejected, NotAdminError,
// NotAllowedError, PausedError and ErrUnreachable (wrapped).
func (c *Checker) Check(ctx context.Context, token string) (User, error) {
	user, err := c.user(ctx, token)
	if err != nil {
		return User{}, err
	}
	if !user.Admin {
		return user, NotAdminError{user}
	}
	if len(c.allow) > 0 && !c.allow[strings.ToLower(user.ID)] && !c.allow[strings.ToLower(user.Name)] {
		return user, NotAllowedError{user}
	}
	return user, nil
}

func (c *Checker) user(ctx context.Context, token string) (User, error) {
	if token == "" {
		return User{}, ErrMissing
	}
	exp, ok := expiry(token)
	c.mu.Lock()
	now := c.now()
	if !ok || !exp.After(now) {
		c.mu.Unlock()
		return User{}, ErrRejected
	}
	key := sha256.Sum256([]byte(token))
	if e, ok := c.good[key]; ok && now.Before(e.until) {
		c.mu.Unlock()
		return e.user, nil
	}
	if until, ok := c.bad[key]; ok && now.Before(until) {
		c.mu.Unlock()
		return User{}, ErrRejected
	}
	if cl, ok := c.calls[key]; ok {
		c.mu.Unlock()
		return c.wait(ctx, cl)
	}
	c.prune(now)
	if len(c.rejected) >= c.opts.MaxRejected {
		wait := c.rejected[0].Add(c.opts.Window).Sub(now)
		c.mu.Unlock()
		return User{}, PausedError{Wait: wait}
	}
	cl := &call{done: make(chan struct{})}
	c.calls[key] = cl
	c.mu.Unlock()

	go func() {
		actx, cancel := context.WithTimeout(context.Background(), c.opts.Timeout)
		defer cancel()
		u, err := c.ask(actx, token)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.calls, key)
		now := c.now()
		switch {
		case err != nil:
			cl.err = fmt.Errorf("%w: %w", ErrUnreachable, err)
		case u == nil:
			c.bad[key] = now.Add(c.opts.BadFor)
			c.rejected = append(c.rejected, now)
			cl.err = ErrRejected
			c.log.Warn("Home Assistant rejected a sign-in sent to the gateway", "rejected_this_window", len(c.rejected))
		default:
			c.good[key] = goodEntry{user: *u, until: minTime(now.Add(c.opts.GoodFor), exp)}
			cl.user = u
		}
		close(cl.done)
	}()
	return c.wait(ctx, cl)
}

func (c *Checker) wait(ctx context.Context, cl *call) (User, error) {
	select {
	case <-ctx.Done():
		return User{}, fmt.Errorf("%w: %w", ErrUnreachable, ctx.Err())
	case <-cl.done:
	}
	if cl.err != nil {
		return User{}, cl.err
	}
	return *cl.user, nil
}

// prune forgets what's past (under c.mu).
func (c *Checker) prune(now time.Time) {
	for len(c.rejected) > 0 && !now.Before(c.rejected[0].Add(c.opts.Window)) {
		c.rejected = c.rejected[1:]
	}
	for k, e := range c.good {
		if !now.Before(e.until) {
			delete(c.good, k)
		}
	}
	for k, until := range c.bad {
		if !now.Before(until) {
			delete(c.bad, k)
		}
	}
}

// expiry reads a Home Assistant access token's expiry. Access tokens are JWTs; the signature is
// Home Assistant's to check, so it's only the form and "exp" that are read here, to refuse a
// token that's plainly no good without counting a failed login against this machine.
func expiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > 4096 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == nil {
		return time.Time{}, false
	}
	return time.Unix(int64(*claims.Exp), 0), true
}

// askHA asks Home Assistant whose the token is: sign in on its websocket with the token, then
// auth/current_user. A token it rejects is (nil, nil).
func (c *Checker) askHA(ctx context.Context, token string) (*User, error) {
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, c.ws, http.Header{})
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetReadDeadline(dl)
		conn.SetWriteDeadline(dl)
	}
	type message struct {
		Type    string          `json:"type"`
		ID      int             `json:"id"`
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	for {
		var m message
		if err := conn.ReadJSON(&m); err != nil {
			return nil, err
		}
		switch m.Type {
		case "auth_required":
			if err := conn.WriteJSON(map[string]string{"type": "auth", "access_token": token}); err != nil {
				return nil, err
			}
		case "auth_invalid":
			return nil, nil
		case "auth_ok":
			if err := conn.WriteJSON(map[string]any{"id": 1, "type": "auth/current_user"}); err != nil {
				return nil, err
			}
		case "result":
			if m.ID != 1 {
				continue
			}
			var u User
			if !m.Success || json.Unmarshal(m.Result, &u) != nil || u.ID == "" {
				return nil, errors.New("Home Assistant didn't say who the user is")
			}
			return &u, nil
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
