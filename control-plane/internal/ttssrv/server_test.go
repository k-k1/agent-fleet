package ttssrv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

func testSettingsStore(t *testing.T) *store.SQL {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// mount serves the routes any member can call, as package main does behind its login.
func mount(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("POST /api/tts/synthesize", s.Synthesize)
	mux.HandleFunc("GET /api/tts/status", s.Status)
	mux.HandleFunc("GET /api/tts/speakers", s.Speakers)
	mux.HandleFunc("GET /api/tts/dict", s.Dict)
}

type fakeEngine struct {
	state   string
	desired int32
	calls   []bool
}

func (f *fakeEngine) View(context.Context) (string, int32, error) { return f.state, f.desired, nil }
func (f *fakeEngine) SetEnabled(_ context.Context, on bool) error {
	f.calls = append(f.calls, on)
	return nil
}

// An engine nothing controls: no counter and no controller to tell, on every path that would.
func TestTTSEngineWithoutAController(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	eng := &fakeEngine{state: "stopped"}
	s := New(Options{VoicevoxURL: srv.URL, Settings: testSettingsStore(t), Engine: eng})
	mux := http.NewServeMux()
	mount(mux, s)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/tts/synthesize", strings.NewReader(`{"text":"やあ。"}`)))
	if rec.Code != http.StatusOK {
		t.Errorf("synthesize = %d (%s)", rec.Code, rec.Body)
	}
	if rec, out := wakePost(t, s.wake, "u1"); rec.Code != http.StatusOK || out["started"] != true {
		t.Errorf("wake = %d (%s)", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	s.AdminPut(rec, httptest.NewRequest("PUT", "/api/admin/tts", strings.NewReader(`{"mode":"off"}`)), store.Identity{ID: "u1"})
	if rec.Code != http.StatusOK || len(eng.calls) != 2 || !eng.calls[0] || eng.calls[1] {
		t.Errorf("off = %d, calls %v; want a start by the wake and then the stop", rec.Code, eng.calls)
	}
}

// TestTTSDemandIntent — demand is what the request wanted, not what answered it.
func TestTTSDemandIntent(t *testing.T) {
	cases := []struct {
		name             string
		pref, lang, mode string
		want             bool
	}{
		{"auto Japanese", "auto", "ja", enginemode.OnDemand, true},
		{"unset provider, lang auto", "", "auto", enginemode.OnDemand, true},
		{"explicit polly never counts", "polly", "ja", enginemode.OnDemand, false},
		{"English through auto goes to Polly anyway", "auto", "en", enginemode.OnDemand, false},
		{"an explicit voicevox pin counts even in English", "voicevox", "en", enginemode.OnDemand, true},
		{"nothing counts while the mode is off", "auto", "ja", enginemode.Off, false},
		{"mode on counts the same as ondemand", "auto", "ja", enginemode.On, true},
	}
	for _, c := range cases {
		if got := ttsDemandIntent(c.pref, c.lang, c.mode); got != c.want {
			t.Errorf("%s: ttsDemandIntent(%q,%q,%q) = %v, want %v", c.name, c.pref, c.lang, c.mode, got, c.want)
		}
	}
}
