// Package hafake is a stand-in for Home Assistant's websocket sign-in, for tests: it knows some
// access tokens and says whose they are, as auth/current_user does.
package hafake

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Token makes an access token shaped like Home Assistant's (a JWT) that expires at exp. Its
// signature is made up: only Home Assistant (here, Server) decides whether it's good.
func Token(id string, exp time.Time) string {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(map[string]any{"iss": id, "iat": exp.Add(-30 * time.Minute).Unix(), "exp": exp.Unix()})
	return head + "." + enc.EncodeToString(body) + "." + enc.EncodeToString([]byte("sig-"+id))
}

// User is who a token belongs to.
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Admin bool   `json:"is_admin"`
}

// Server is a fake Home Assistant: an httptest server with /api/websocket.
type Server struct {
	*httptest.Server
	mu     sync.Mutex
	tokens map[string]User
	// Asked counts sign-ins tried on the websocket; Rejected counts those refused.
	Asked, Rejected atomic.Int32
}

// New starts a fake Home Assistant. Close it when done.
func New() *Server {
	s := &Server{tokens: map[string]User{}}
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/websocket", func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.WriteJSON(map[string]any{"type": "auth_required", "ha_version": "2026.12.0"})
		var auth struct {
			Type        string `json:"type"`
			AccessToken string `json:"access_token"`
		}
		if conn.ReadJSON(&auth) != nil || auth.Type != "auth" {
			return
		}
		s.Asked.Add(1)
		s.mu.Lock()
		u, ok := s.tokens[auth.AccessToken]
		s.mu.Unlock()
		if !ok {
			s.Rejected.Add(1)
			conn.WriteJSON(map[string]any{"type": "auth_invalid", "message": "Invalid access token or password"})
			return
		}
		conn.WriteJSON(map[string]any{"type": "auth_ok", "ha_version": "2026.12.0"})
		var req struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		}
		if conn.ReadJSON(&req) != nil {
			return
		}
		if req.Type != "auth/current_user" {
			conn.WriteJSON(map[string]any{"id": req.ID, "type": "result", "success": false})
			return
		}
		conn.WriteJSON(map[string]any{"id": req.ID, "type": "result", "success": true, "result": u})
	})
	s.Server = httptest.NewServer(mux)
	return s
}

// Add makes a token good for a user, expiring at exp, and returns it.
func (s *Server) Add(u User, exp time.Time) string {
	t := Token(u.ID, exp)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[t] = u
	return t
}

// Revoke makes a token no good, as signing out does.
func (s *Server) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, token)
}

// String is for test names.
func (u User) String() string { return fmt.Sprintf("%s (%s)", u.Name, u.ID) }
