package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/danielroy96/texecom-service/internal/api"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/testutil"
)

func recordWireless(t *testing.T, r *rig, timing api.WirelessTiming) *history.Wireless {
	t.Helper()
	w, err := history.OpenWireless(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.srv.Wireless = w
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.srv.RecordWireless(ctx, timing) }()
	t.Cleanup(func() { cancel(); <-done; w.Close() })
	return w
}

func TestWirelessHistory(t *testing.T) {
	r := start(t, false)
	if _, d := r.get(t, "/v1/diagnostics/wireless/history"); d["kept"] != false || len(d["samples"].([]any)) != 0 {
		t.Errorf("without data_dir: %v", d)
	}
	recordWireless(t, r, api.WirelessTiming{Check: 10 * time.Millisecond, Every: time.Hour, Longest: time.Hour})
	var samples []any
	testutil.Eventually(t, 5*time.Second, "a sample", func() bool {
		_, d := r.get(t, "/v1/diagnostics/wireless/history?days=1")
		samples = d["samples"].([]any)
		return d["kept"] == true && len(samples) > 0
	})
	zones := samples[0].(map[string]any)["zones"].(map[string]any)
	if z := zones["9"].(map[string]any); z["signal"] != 84.0 || z["temperature_c"] != 19.0 {
		t.Errorf("zone 9 %v", z)
	}
	if z := zones["11"].(map[string]any); z["signal"] != 100.0 || z["temperature_c"] != 21.0 {
		t.Errorf("zone 11 %v", z)
	}
	if z, ok := zones["12"]; ok { // over an hour since its last message
		t.Errorf("zone 12's old reading was recorded again: %v", z)
	}
	for _, q := range []string{"0", "-1", "9999", "x"} {
		if code, _ := r.get(t, "/v1/diagnostics/wireless/history?days="+q); code != 400 {
			t.Errorf("days=%s: %d", q, code)
		}
	}
}

// A login of its own can add to the panel's log, so only when it's been a long time.
func TestWirelessHistoryWaitsForALogin(t *testing.T) {
	r := start(t, false)
	w := recordWireless(t, r, api.WirelessTiming{Check: 5 * time.Millisecond, Every: 50 * time.Millisecond, Longest: time.Hour})
	if err := w.Add(history.WirelessSample{At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	logins := func() (n int) {
		r.panel.Lock(func(p *fakepanel.Panel) { n = p.UDLLogins })
		return n
	}
	// The recorder may have started before that sample was there: wait for UDL to settle either way.
	before, had := logins(), len(w.Since(time.Time{}))
	if up, _ := r.mem.Status(); !up {
		time.Sleep(100 * time.Millisecond)
		if up, _ := r.mem.Status(); !up && (logins() != before || len(w.Since(time.Time{})) != had) {
			t.Errorf("logged in for a sample that wasn't due")
		}
	}
	r.get(t, "/v1/config/zones") // someone opens the dashboard: UDL logs in anyway
	testutil.Eventually(t, 5*time.Second, "a sample over that login", func() bool {
		return len(w.Since(time.Time{})) > had
	})
}
