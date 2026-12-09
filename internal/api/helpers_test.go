package api_test

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
)

var fastHistory = &history.Timing{Every: time.Hour, Retry: 100 * time.Millisecond, AfterChange: 100 * time.Millisecond}

func entriesOf(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, e := range body["entries"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

func urlEscape(s string) string {
	return string(bytes.ReplaceAll(bytes.ReplaceAll([]byte(s), []byte(" "), []byte("%20")), []byte("|"), []byte("%7C")))
}

func zoneOf(t *testing.T, r *rig, z string) map[string]any {
	t.Helper()
	_, st := r.get(t, "/v1/state")
	return st["zones"].(map[string]any)[z].(map[string]any)
}

func connectKeys(r *rig) []byte {
	var keys []byte
	r.panel.Lock(func(p *fakepanel.Panel) { keys = slices.Clone(p.ConnectKeys) })
	return keys
}

// sent counts the Connect commands the fake panel received with this number.
func sent(r *rig, cmd int) int {
	n := 0
	r.panel.Lock(func(p *fakepanel.Panel) {
		for _, c := range p.Received {
			if c == cmd {
				n++
			}
		}
	})
	return n
}

// keys spells a key sequence in the virtual keypad's codes.
func keys(names ...string) []byte {
	var out []byte
	for _, n := range names {
		out = append(out, api.Keys[n])
	}
	return out
}
