package ttssrv

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// TestTTSWakeRateLimit — the button sits in front of somebody watching a 70-second cold
// start, and there is nothing else to do while waiting. Per member, so one impatient
// person cannot exhaust it for everyone.
func TestTTSWakeRateLimit(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	st := testSettingsStore(t)
	a := New(Options{VoicevoxURL: srv.URL, Settings: st, Audit: st, Engine: &fakeEngine{state: "running", desired: 1}}).wake
	now := time.Date(2026, 9, 7, 10, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	for i := 0; i < ttsWakeBurst; i++ {
		if rec, _ := wakePost(t, a, "u1"); rec.Code != http.StatusOK {
			t.Fatalf("press %d = %d, want 200", i+1, rec.Code)
		}
	}
	if rec, _ := wakePost(t, a, "u1"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("press %d = %d, want 429", ttsWakeBurst+1, rec.Code)
	}
	// Another member is unaffected — the limit is per person, not per deployment.
	if rec, _ := wakePost(t, a, "u2"); rec.Code != http.StatusOK {
		t.Errorf("another member = %d, want 200", rec.Code)
	}
	// And the window rolls.
	now = now.Add(ttsWakeWindow + time.Second)
	if rec, _ := wakePost(t, a, "u1"); rec.Code != http.StatusOK {
		t.Errorf("after the window = %d, want 200", rec.Code)
	}
}

func wakePost(t *testing.T, a *wakeAPI, who string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	a.post(rec, httptest.NewRequest("POST", "/api/tts/wake", nil), store.Identity{ID: who})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}
