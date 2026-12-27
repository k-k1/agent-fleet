package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/ttssrv"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// fakeVoicevox stands up a minimal VOICEVOX engine: /audio_query returns a params
// JSON, /synthesis echoes the received speedScale into fake WAV bytes so the test can
// assert the speed override round-trips, /version returns 200.
func fakeVoicevox(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var gotSpeaker string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /audio_query", func(w http.ResponseWriter, r *http.Request) {
		gotSpeaker = r.URL.Query().Get("speaker")
		if r.URL.Query().Get("text") == "" {
			http.Error(w, "no text", http.StatusBadRequest)
			return
		}
		// accent_phrases carries one pause_mora (the comma equivalent) so that
		// scalePauseMoras' injection is testable, plus a null pause_mora (no break)
		// that has to be ignored.
		writeJSON(w, http.StatusOK, map[string]any{
			"speedScale": 1.0,
			"kana":       "テスト",
			"accent_phrases": []map[string]any{
				{"pause_mora": nil},
				{"pause_mora": map[string]any{"text": "、", "vowel": "pau", "vowel_length": 0.2}},
			},
		})
	})
	mux.HandleFunc("POST /synthesis", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		ss, _ := m["speedScale"].(float64)
		pre, _ := m["prePhonemeLength"].(float64)
		post, _ := m["postPhonemeLength"].(float64)
		pauseLen := -1.0 // -1 is the test sentinel for "no pause_mora found"
		if phrases, ok := m["accent_phrases"].([]any); ok {
			for _, p := range phrases {
				if phrase, ok := p.(map[string]any); ok {
					if pause, ok := phrase["pause_mora"].(map[string]any); ok {
						pauseLen, _ = pause["vowel_length"].(float64)
					}
				}
			}
		}
		w.Header().Set("Content-Type", "audio/wav")
		// Encode the overridden params back into the "WAV" so the caller can verify injection.
		_, _ = w.Write([]byte("WAVspeed=" + trimFloat(ss) + ",pre=" + trimFloat(pre) + ",post=" + trimFloat(post) + ",pause=" + trimFloat(pauseLen)))
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0.14.0"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &gotSpeaker
}

// clearTTSEnv detaches the test from the host's AWS/TTS env so provider readiness
// is deterministic (polly not-ready, no ECS engine control).
func clearTTSEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AF_POLLY_REGION", "AF_ECS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION",
		"AF_TTS_ECS_SERVICE", "AF_TTS_ECS_CLUSTER", "AF_TTS_ECS_REGION",
	} {
		t.Setenv(k, "")
	}
}

func trimFloat(f float64) string {
	b, _ := json.Marshal(f)
	return strings.TrimRight(strings.TrimRight(string(b), "0"), ".")
}

// newWakeServer is the read-aloud server over a fake ECS service. Wake and AdminPut are called
// directly: the route wrappers only resolve the caller's identity, which is tested elsewhere.
func newWakeServer(t *testing.T, svc *ecstypes.Service, engineURL string) (*ttssrv.Server, *fakeTTSECS, store.Store) {
	t.Helper()
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: svc}
	eng := &engineECS{API: f, Cluster: "c", Service: "voicevox"}
	tts := newTTSServer(engineURL, eng, st)
	newTTSController(eng, tts, enginectl.NewDemand(st, ttsEngineSettings().DemandAt, 5*time.Minute), st, nil, testControlCfg())
	return tts, f, st
}

func wakePost(t *testing.T, a *ttssrv.Server, who string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	a.Wake(rec, httptest.NewRequest("POST", "/api/tts/wake", nil), store.Identity{ID: who})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// TestTTSWakeStarts — the explicit trigger of ADR 0070 decision 4. A member who wants the
// voice for their own notifications never accumulates 2,000 characters in five minutes,
// so without this they could never have it at all.
func TestTTSWakeStarts(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	a, f, st := newWakeServer(t, &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}, srv.URL)

	rec, out := wakePost(t, a, "u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("wake = %d (%s)", rec.Code, rec.Body.String())
	}
	if out["started"] != true {
		t.Errorf("started = %v, want true", out["started"])
	}
	if len(f.desired) != 1 || f.desired[0] != 1 {
		t.Errorf("desired calls = %v, want a single start", f.desired)
	}
	// The press is what says "somebody is listening": without the stamp the controller's
	// very next tick reads a stale demand mark and stops what was just started.
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().DemandAt); v == "" {
		t.Error("wake must refresh the demand clock")
	}
	// It spends money, so it is in the ledger.
	logs, err := st.ListAuditByTenant(t.Context(), "", 10)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	found := false
	for _, l := range logs {
		if l.Action == "tts.engine.wake" && l.Target == "start" && l.ActorID == "u1" {
			found = true
		}
	}
	if !found {
		t.Errorf("no tts.engine.wake audit row: %+v", logs)
	}
}

// TestTTSWakeIdempotent — pressing it while the engine is already coming refreshes the
// clock and nothing else. Four presses must not queue four starts.
func TestTTSWakeIdempotent(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	a, f, _ := newWakeServer(t, &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 0}, srv.URL)

	rec, out := wakePost(t, a, "u1")
	if rec.Code != http.StatusOK || out["started"] != false {
		t.Errorf("wake while starting: %d started=%v, want 200/false", rec.Code, out["started"])
	}
	if len(f.desired) != 0 {
		t.Errorf("desired calls = %v, want none (it is already on its way)", f.desired)
	}
}

// TestTTSWakeRefusals — the two answers that are not "no engine came": an engine nobody
// here can start, and speech an administrator switched off. A member cannot overrule the
// second, and starting a task whose output routing is off would buy silence.
func TestTTSWakeRefusals(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)

	a, _, st := newWakeServer(t, &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}, srv.URL)
	if err := st.SetSetting(t.Context(), ttssrv.EngineSetting, engineModeOff); err != nil {
		t.Fatalf("set setting: %v", err)
	}
	if rec, _ := wakePost(t, a, "u1"); rec.Code != http.StatusConflict {
		t.Errorf("wake while off = %d, want 409", rec.Code)
	}

	// No ECS engine at all: not this request's failure, and not something to retry.
	unmanaged := newTTSServer(srv.URL, nil, st)
	if rec, _ := wakePost(t, unmanaged, "u1"); rec.Code != http.StatusNotImplemented {
		t.Errorf("wake without a managed engine = %d, want 501", rec.Code)
	}
}

// TestTTSAdminModes — the three-valued mode (ADR 0070 decision 7) and the undo window on
// an explicit OFF. Two things are being pinned here:
//
//   - what the panel is told is the stored intent, never the desired count. Deriving it
//     from ECS is what made the toggle appear to move on its own once the engine began
//     starting and stopping itself;
//   - pressing OFF does not move the desired count. It says "stopping" and leaves the
//     stop to the controller's undo window, so OFF-then-ON costs nothing.
//
// put() is called directly: the route wrapper needs super_admin auth, which is tested
// elsewhere, and what matters here is the handler's own behaviour.
func TestTTSAdminModes(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}}
	eng := &engineECS{API: f, Cluster: "c", Service: "voicevox"}
	adm := newTTSServer(srv.URL, eng, st)
	newTTSController(eng, adm, enginectl.NewDemand(st, ttsEngineSettings().DemandAt, time.Minute), st, nil, testControlCfg())

	put := func(body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		adm.AdminPut(rec, httptest.NewRequest("PUT", "/api/admin/tts", strings.NewReader(body)), store.Identity{ID: "u1"})
		if rec.Code != http.StatusOK {
			t.Fatalf("put %s = %d (%s)", body, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("put body: %v", err)
		}
		return out
	}

	// OFF: the mode flips at once, the state says stopping, the desired count has not moved.
	out := put(`{"mode":"off"}`)
	if out["mode"] != "off" || out["enabled"] != false {
		t.Errorf("after off: mode=%v enabled=%v, want off/false", out["mode"], out["enabled"])
	}
	if state := out["engine"].(map[string]any)["state"]; state != "stopping" {
		t.Errorf("after off: state=%v, want stopping (the undo window has not run out)", state)
	}
	if len(f.desired) != 0 {
		t.Errorf("after off: desired calls = %v, want none (the controller stops it later)", f.desired)
	}
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().ModeAt); v == "" {
		t.Error("the mode change time must be stored: the undo window is measured from it")
	}

	// ON inside the window: the engine was never stopped, so this costs no cold start.
	out = put(`{"mode":"on"}`)
	if out["mode"] != "on" {
		t.Errorf("after on: mode=%v, want on", out["mode"])
	}
	if state := out["engine"].(map[string]any)["state"]; state != "running" {
		t.Errorf("after on: state=%v, want running", state)
	}
	if len(f.desired) != 1 || f.desired[0] != 1 {
		t.Errorf("after on: desired calls = %v, want a single start", f.desired)
	}

	// ondemand leaves the desired count entirely to the controller.
	out = put(`{"mode":"ondemand"}`)
	if out["mode"] != "ondemand" || len(f.desired) != 1 {
		t.Errorf("after ondemand: mode=%v desired=%v, want ondemand and no movement", out["mode"], f.desired)
	}

	// A client written before the mode existed still works.
	if out = put(`{"enabled":false}`); out["mode"] != "off" {
		t.Errorf("legacy {enabled:false}: mode=%v, want off", out["mode"])
	}
	// An unknown mode is refused rather than silently treated as one of the three.
	rec := httptest.NewRecorder()
	adm.AdminPut(rec, httptest.NewRequest("PUT", "/api/admin/tts", strings.NewReader(`{"mode":"maybe"}`)), store.Identity{ID: "u1"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown mode = %d, want 400", rec.Code)
	}

	// With no controller there is nobody to stop it later, so OFF stops it here.
	f2 := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}}
	adm2 := newTTSServer(srv.URL, &engineECS{API: f2, Cluster: "c", Service: "voicevox"}, st)
	rec = httptest.NewRecorder()
	adm2.AdminPut(rec, httptest.NewRequest("PUT", "/api/admin/tts", strings.NewReader(`{"mode":"off"}`)), store.Identity{ID: "u1"})
	if len(f2.desired) != 1 || f2.desired[0] != 0 {
		t.Errorf("off without a controller: desired calls = %v, want an immediate stop", f2.desired)
	}
}

// The routes on the real manager: who may call them, and that a CP without an engine of its own
// reports none rather than failing on it.
func TestTTSRoutesOnTheRealManager(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	st, mgr, _, _, member := networkFixture(t)
	if _, err := st.UpsertIdentity(t.Context(), "super@example.com", "super-example-com", "super_admin"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerTTSRoutes(mux, config{voicevoxURL: srv.URL, mgr: mgr})
	do := func(method, path, email, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if email != "" {
			r.Header.Set("X-Forwarded-Email", email)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/admin/tts", ""}, {"PUT", "/api/admin/tts", `{"mode":"off"}`}, {"PUT", "/api/admin/tts/dict", `{"dict":"a=b"}`},
	} {
		if w := do(c.method, c.path, member.Email, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a member: %d, want 403", c.method, c.path, w.Code)
		}
		w := do(c.method, c.path, "super@example.com", c.body)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"managed":false`) {
			t.Errorf("%s %s as super_admin: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if w := do("GET", "/api/tts/dict", member.Email, ""); !strings.Contains(w.Body.String(), `"a=b"`) {
		t.Errorf("the dictionary did not reach the settings: %s", w.Body)
	}
	if w := do("POST", "/api/tts/wake", member.Email, ""); w.Code != http.StatusNotImplemented {
		t.Errorf("wake without an engine: %d, want 501", w.Code)
	}
	logs, err := st.ListAuditByTenant(t.Context(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, l := range logs {
		seen[l.Action] = true
	}
	if !seen["tts.engine"] || !seen["tts.dict"] {
		t.Errorf("the admin changes are not in the ledger: %+v", logs)
	}
}

// A person who presses a button ends the cooldown after failed starts, by the wake and by the
// panel alike.
func TestTTSAButtonEndsTheCooldown(t *testing.T) {
	clearTTSEnv(t)
	srv, _ := fakeVoicevox(t)
	st := testSettingsStore(t)
	eng := &engineECS{API: &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE")}}, Cluster: "c", Service: "voicevox"}
	tts := newTTSServer(srv.URL, eng, st)
	c := newTTSController(eng, tts, enginectl.NewDemand(st, ttsEngineSettings().DemandAt, time.Minute), st, nil, testControlCfg())
	for name, press := range map[string]func(){
		"wake": func() { wakePost(t, tts, "u1") },
		"panel": func() {
			tts.AdminPut(httptest.NewRecorder(), httptest.NewRequest("PUT", "/api/admin/tts", strings.NewReader(`{"mode":"on"}`)), store.Identity{ID: "u1"})
		},
	} {
		for range 3 {
			c.NoteFailedStart(time.Now())
		}
		eng.Invalidate()
		press()
		if n, last := c.FailureStreak(); n != 0 || !last.IsZero() {
			t.Errorf("%s: %d failures still count against a start", name, n)
		}
	}
}
