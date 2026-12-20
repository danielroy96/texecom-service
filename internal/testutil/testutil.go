// Package testutil has the shared test helpers: an in-memory MQTT broker and a polling wait.
package testutil

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"
)

// Broker records what the service publishes.
type Broker struct {
	mu        sync.Mutex
	published map[string]string
	Log       [][2]string
	subs      map[string]bool
}

func NewBroker() *Broker { return &Broker{published: map[string]string{}, subs: map[string]bool{}} }

func (b *Broker) Publish(topic string, payload []byte, retain bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.published[topic] = string(payload)
	b.Log = append(b.Log, [2]string{topic, string(payload)})
}

func (b *Broker) Subscribe(topic string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[topic] = true
}

func (b *Broker) Unsubscribe(topic string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.subs, topic)
}

// Get is the last payload published to topic, and whether there was one.
func (b *Broker) Get(topic string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.published[topic]
	return v, ok
}

// JSON decodes the last payload on topic (nil if none).
func (b *Broker) JSON(topic string) map[string]any {
	v, ok := b.Get(topic)
	if !ok {
		return nil
	}
	var m map[string]any
	json.Unmarshal([]byte(v), &m)
	return m
}

// Published is every message published, in order: topic and payload.
func (b *Broker) Published() [][2]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.Log)
}

// History is every payload published to topic, in order.
func (b *Broker) History(topic string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, e := range b.Log {
		if e[0] == topic {
			out = append(out, e[1])
		}
	}
	return out
}

// Eventually waits for cond, failing the test after timeout.
func Eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
