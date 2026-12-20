package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielroy96/texecom-service/internal/haauth"
)

// UserTokenHeader carries the signed-in Home Assistant user's own access token, on every request
// that changes anything, when gateway.home_assistant is set. The gateway token (Authorization)
// says the request came through the app; this says which person sent it, and Home Assistant
// decides whether they're an admin. Without it the gateway token alone can't change the panel.
const UserTokenHeader = "X-Home-Assistant-Token"

type userKey struct{}

// needsSignIn: every request but a read needs a person's sign-in, read-only POSTs (a backup
// compare, a raw read) included, so the rule has no list to keep up to date.
func needsSignIn(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

// signIn checks the request's Home Assistant sign-in, when the gateway checks them, and returns
// the request with the user in its context.
func (s *Server) signIn(r *http.Request) (*http.Request, error) {
	if s.Users == nil || !needsSignIn(r) {
		return r, nil
	}
	u, err := s.Users.Check(r.Context(), r.Header.Get(UserTokenHeader))
	var (
		notAdmin   haauth.NotAdminError
		notAllowed haauth.NotAllowedError
		paused     haauth.PausedError
	)
	switch {
	case err == nil:
		return r.WithContext(context.WithValue(r.Context(), userKey{}, u)), nil
	case errors.Is(err, haauth.ErrMissing), errors.Is(err, haauth.ErrRejected):
		s.log.Warn("change refused: no good Home Assistant sign-in", "method", r.Method, "path", r.URL.Path, "why", err)
		return nil, httpError{http.StatusUnauthorized, "sign in to Home Assistant again", map[string]any{"code": CodeSignInRequired}}
	case errors.As(err, &notAdmin):
		s.log.Warn("change refused: not a Home Assistant admin", "method", r.Method, "path", r.URL.Path, "user", u.Name, "user_id", u.ID)
		return nil, httpError{http.StatusForbidden, err.Error(), map[string]any{"code": CodeNotAdmin}}
	case errors.As(err, &notAllowed):
		s.log.Warn("change refused: not an allowed Home Assistant user", "method", r.Method, "path", r.URL.Path, "user", u.Name, "user_id", u.ID)
		return nil, httpError{http.StatusForbidden, err.Error(), map[string]any{"code": CodeNotAllowed}}
	case errors.As(err, &paused):
		s.log.Warn("change refused: sign-in checks paused after rejected sign-ins", "method", r.Method, "path", r.URL.Path, "for", paused.Wait.String())
		return nil, httpError{http.StatusServiceUnavailable, "too many sign-ins were rejected lately: try again later",
			map[string]any{"code": CodeSignInPaused, "retry_after": seconds(paused.Wait)}}
	default:
		s.log.Error("change refused: couldn't check the sign-in with Home Assistant", "method", r.Method, "path", r.URL.Path, "err", err)
		return nil, httpError{http.StatusServiceUnavailable, "couldn't check your sign-in with Home Assistant", map[string]any{"code": CodeSignInUnavailable}}
	}
}

// signedIn is the Home Assistant user the gateway checked for this request, if it checks them.
func signedIn(r *http.Request) (haauth.User, bool) {
	u, ok := r.Context().Value(userKey{}).(haauth.User)
	return u, ok
}

// who is who asked, for the log and the write journal: the Home Assistant user the gateway
// checked, else the name the app passed (its signed-in user, on the app's word), tidied.
func who(r *http.Request, by string) string {
	if u, ok := signedIn(r); ok {
		by = u.Name
	}
	if len(by) > 64 {
		by = by[:64]
	}
	if by == "" {
		return "the app"
	}
	return by
}

// whoID is the checked Home Assistant user's ID, for the write journal; "" when the gateway
// doesn't check sign-ins.
func whoID(r *http.Request) string {
	u, _ := signedIn(r)
	return u.ID
}

// sender is who asked for a command, for the log's app_user: the person signed in to the app,
// else for a command that took a panel code that code's user, else "".
func sender(r *http.Request, by, codeUser string) string {
	if u, ok := signedIn(r); ok {
		by = u.Name
	}
	if len(by) > 64 {
		by = by[:64]
	}
	if by == "" {
		return codeUser
	}
	return by
}
