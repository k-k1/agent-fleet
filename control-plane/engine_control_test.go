package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func testControlCfg() engineControlCfg {
	return engineControlCfg{
		Interval:   30 * time.Second,
		Window:     5 * time.Minute,
		StartUnits: 2000,
		Idle:       30 * time.Minute,
		Deadline:   5 * time.Minute,
		Cooldown:   15 * time.Minute,
		OffGrace:   time.Minute,
	}
}

// TestTTSSynthesizeRecordsDemand — the wiring, not the rule: a synthesis request that
// wanted the engine leaves a demand mark, and one pinned to Polly does not. Tested through
// the route because the failure this guards against is the handler reading the wrong field
// or not calling the counter at all, which no test of ttsDemandIntent can see.
func TestTTSSynthesizeRecordsDemand(t *testing.T) {
	clearTTSEnv(t)
	t.Setenv("AF_TTS_ECS_CONTROL_INTERVAL_SEC", "0") // no background goroutine in a test
	srv, _ := fakeVoicevox(t)
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}}
	orig := newTTSEngine
	newTTSEngine = func() *engineECS { return &engineECS{API: f, Cluster: "c", Service: "voicevox"} }
	t.Cleanup(func() { newTTSEngine = orig })

	mux := http.NewServeMux()
	registerTTSRoutes(mux, config{voicevoxURL: srv.URL, mgr: &manager{store: st}})
	post := func(body string) {
		t.Helper()
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/tts/synthesize", strings.NewReader(body)))
	}

	post(`{"text":"読み上げてほしい。","provider":"polly","pollyVoice":"Takumi"}`)
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().DemandAt); v != "" {
		t.Errorf("a request pinned to Polly recorded demand (%q); it never wanted the engine", v)
	}

	post(`{"text":"読み上げてほしい。","voice":"3"}`)
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().DemandAt); v == "" {
		t.Error("an auto request in Japanese should have recorded demand")
	}

	// The pin is not the configured provider (ADR 0070 decision 13 read through
	// decision 3). A client reading an answer that Polly started keeps sending
	// pin:"polly" until the end, and every one of those sentences still wanted the
	// engine — express the pin as provider:"polly" instead and the rest of a six-minute
	// answer stops counting, which is exactly how the idle window closes on somebody who
	// is still listening.
	if err := st.SetSetting(t.Context(), ttsEngineSettings().DemandAt, ""); err != nil {
		t.Fatalf("clear demand: %v", err)
	}
	mux2 := http.NewServeMux() // a fresh registration, so the write throttle starts clean
	registerTTSRoutes(mux2, config{voicevoxURL: srv.URL, mgr: &manager{store: st}})
	mux2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/tts/synthesize",
		strings.NewReader(`{"text":"続きも聞いています。","provider":"auto","pin":"polly"}`)))
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().DemandAt); v == "" {
		t.Error("a request pinned to polly by an auto client recorded no demand; the pinned remainder of an answer must keep counting")
	}
}

// fakeTTSAudit records what the controller wrote to the ledger.
type fakeTTSAudit struct{ logs []store.AuditLog }

func (f *fakeTTSAudit) InsertAudit(_ context.Context, l store.AuditLog) error {
	f.logs = append(f.logs, l)
	return nil
}

func testSettingsStore(t *testing.T) store.Store {
	t.Helper()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

// TestTTSControllerTick drives the shell end to end against the ECS fake and a fake
// engine: the first pass only stamps, demand starts the service, and both movements land
// in the audit ledger — an automatic charge nobody can explain is one nobody trusts.
func TestTTSControllerTick(t *testing.T) {
	srv, _ := fakeVoicevox(t)
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}}
	eng := &engineECS{API: f, Cluster: "c", Service: "voicevox"}
	now := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	eng.Now = func() time.Time { return now }
	vv := newTTSServer(srv.URL, eng, st)
	demand := enginectl.NewDemand(st, ttsEngineSettings().DemandAt, 5*time.Minute)
	demand.Now = func() time.Time { return now }
	audit := &fakeTTSAudit{}
	c := newTTSController(eng, vv, demand, st, audit, testControlCfg())
	c.Now = func() time.Time { return now }

	// Nothing stored yet: the first pass stamps and decides nothing.
	c.Tick(t.Context())
	if len(f.desired) != 0 {
		t.Fatalf("first pass moved the desired count to %v, want no movement", f.desired)
	}
	if v, _ := st.GetSetting(t.Context(), ttsEngineSettings().DemandAt); v == "" {
		t.Fatal("first pass should have stamped the demand mark")
	}

	// One answer's worth of intent, and the next tick starts the engine.
	demand.Record(t.Context(), 2100)
	now = now.Add(time.Second)
	c.Tick(t.Context())
	if len(f.desired) != 1 || f.desired[0] != 1 {
		t.Fatalf("desired calls = %v, want one start", f.desired)
	}
	if len(audit.logs) != 1 || audit.logs[0].Target != "start" || audit.logs[0].ActorKind != "system" {
		t.Fatalf("audit = %+v, want one system start", audit.logs)
	}

	// The engine comes up: the controller warms it, and only then is it Ready.
	f.svc = &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}
	eng.Invalidate()
	if vv.VoicevoxReady(t.Context()) {
		t.Error("a running but unwarmed engine must not read as ready")
	}
	now = now.Add(time.Second)
	c.Tick(t.Context())
	if !c.Warmed() {
		t.Fatal("the controller should have warmed the engine up")
	}

	// Nobody wants it for longer than the idle window: it stops, with a reason.
	now = now.Add(31 * time.Minute)
	eng.Invalidate()
	c.Tick(t.Context())
	if len(f.desired) != 2 || f.desired[1] != 0 {
		t.Fatalf("desired calls = %v, want a stop after the idle window", f.desired)
	}
	if len(audit.logs) != 2 || audit.logs[1].Target != "stop" || audit.logs[1].Detail != enginectl.ReasonIdle {
		t.Fatalf("audit = %+v, want a stop recorded as %q", audit.logs, enginectl.ReasonIdle)
	}
	if c.Warmed() {
		t.Error("a stopped engine must not stay warm")
	}
}

// TestTTSControllerReplacement — the engine dying on its own (P0 measured a 4 GiB OOM kill
// on one oversized request) must not be read as anything the controller did. It goes into
// the ledger under its own action, the warm gate drops, and the desired count is left alone
// so ECS can put the task back.
func TestTTSControllerReplacement(t *testing.T) {
	st := testSettingsStore(t)
	now := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}}
	eng := &engineECS{API: f, Cluster: "c", Service: "voicevox", Now: func() time.Time { return now }}
	demand := enginectl.NewDemand(st, ttsEngineSettings().DemandAt, 5*time.Minute)
	demand.Now = func() time.Time { return now }
	demand.Record(t.Context(), 100)
	audit := &fakeTTSAudit{}
	srv, _ := fakeVoicevox(t)
	c := newTTSController(eng, newTTSServer(srv.URL, eng, st), demand, st, audit, testControlCfg())
	c.Now = func() time.Time { return now }

	c.Tick(t.Context()) // sees it running, warms it
	if !c.Warmed() {
		t.Fatal("the engine should be warm after a tick while running")
	}

	// The task dies: desired stays 1, running drops to 0, and the deployment was updated
	// just now — the same shape as a start, which is exactly why the transition is what
	// tells them apart.
	now = now.Add(time.Minute)
	f.svc = &ecstypes.Service{
		Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 0,
		Deployments: []ecstypes.Deployment{{Status: aws.String("PRIMARY"), UpdatedAt: aws.Time(now)}},
		Events:      []ecstypes.ServiceEvent{{Message: aws.String("(service voicevox) has stopped 1 running tasks")}},
	}
	eng.Invalidate()
	c.Tick(t.Context())

	if len(f.desired) != 0 {
		t.Errorf("desired calls = %v, want none — ECS is already replacing the task", f.desired)
	}
	if len(audit.logs) != 1 || audit.logs[0].Action != "tts.engine.replaced" {
		t.Fatalf("audit = %+v, want one tts.engine.replaced", audit.logs)
	}
	if !strings.Contains(audit.logs[0].Detail, "has stopped 1 running tasks") {
		t.Errorf("audit detail = %q, want the service event that explains it", audit.logs[0].Detail)
	}
	if c.Warmed() {
		t.Error("the replacement task is cold; the readiness gate must be closed")
	}
}

// TestTTSControllerStartDeadline — a start that never becomes running is given up on, the
// failure carries the reason ECS wrote into the service events, and the cooldown then
// refuses to buy another 2 GB pull straight away.
func TestTTSControllerStartDeadline(t *testing.T) {
	st := testSettingsStore(t)
	now := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Minute)
	f := &fakeTTSECS{svc: &ecstypes.Service{
		Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 0,
		Deployments: []ecstypes.Deployment{{Status: aws.String("PRIMARY"), CreatedAt: &started}},
		Events: []ecstypes.ServiceEvent{
			{Message: aws.String("(service voicevox) failed to place a task: CannotPullContainerError")},
		},
	}}
	eng := &engineECS{API: f, Cluster: "c", Service: "voicevox", Now: func() time.Time { return now }}
	demand := enginectl.NewDemand(st, ttsEngineSettings().DemandAt, 5*time.Minute)
	demand.Now = func() time.Time { return now }
	demand.Record(t.Context(), 5000)
	audit := &fakeTTSAudit{}
	c := newTTSController(eng, newTTSServer("http://127.0.0.1:1", eng, st), demand, st, audit, testControlCfg())
	c.Now = func() time.Time { return now }

	c.Tick(t.Context())
	if len(f.desired) != 1 || f.desired[0] != 0 {
		t.Fatalf("desired calls = %v, want the failed start returned to 0", f.desired)
	}
	if len(audit.logs) != 1 || audit.logs[0].Target != "stop" {
		t.Fatalf("audit = %+v, want the failure recorded", audit.logs)
	}
	// The reason ECS gives is the only place a pull failure is written down.
	if want := "CannotPullContainerError"; !strings.Contains(audit.logs[0].Detail, want) {
		t.Errorf("audit detail = %q, want it to carry %q", audit.logs[0].Detail, want)
	}

	// Still plenty of demand, but the cooldown holds: no second start.
	f.svc = &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 0}
	eng.Invalidate()
	now = now.Add(time.Minute)
	c.Tick(t.Context())
	if len(f.desired) != 1 {
		t.Errorf("desired calls = %v, want no restart inside the cooldown", f.desired)
	}

	// An administrator pressing a button clears the streak; the cooldown is there to stop
	// a retry loop, not to refuse a person.
	c.NoteAdminAction()
	now = now.Add(time.Minute)
	eng.Invalidate()
	c.Tick(t.Context())
	if len(f.desired) != 2 || f.desired[1] != 1 {
		t.Errorf("desired calls = %v, want a start once the streak was cleared", f.desired)
	}
}

// The whole path, from the tick that observes to the JSON the panel reads. A sampler that writes
// somewhere nothing reads, or an endpoint reading a table nothing fills, both look green in a
// unit test of either half.
func TestEngineHourlyRoundTripsFromTheControllerToTheAPI(t *testing.T) {
	st := testSettingsStore(t)
	f := &fakeTTSECS{svc: &ecstypes.Service{Status: aws.String("ACTIVE"), DesiredCount: 1, RunningCount: 1}}
	e := newTestImageEngine(t, "http://127.0.0.1:1", f)
	e.Settings = st
	now := time.Now().UTC().Truncate(time.Hour).Add(4 * time.Minute)
	c := enginectl.NewController(e.ECS, engineSettingsFor("image"), nil, e.Demand, st, nil,
		engineControlCfg{Interval: 30 * time.Second})
	c.Uptime = st
	c.Now = func() time.Time { return now }
	e.Ctrl = c

	// Two ticks: the first has nothing to measure from, the second records 30 seconds of running.
	_ = c.Tick(t.Context())
	now = now.Add(30 * time.Second)
	_ = c.Tick(t.Context())

	reg := &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}}
	a := newEngineAdminAPI(&manager{store: st}, reg, st)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/admin/engines/image/hourly", nil)
	r.SetPathValue("key", "image")
	a.Uptime(rec, r, store.Identity{ID: "u1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("hourly = %d: %s", rec.Code, rec.Body.String())
	}
	var out enginectl.HourlyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Hours) != 1 {
		t.Fatalf("hours = %+v, want the one hour the controller watched", out.Hours)
	}
	if out.Hours[0].RunningSecs != 30 || out.Hours[0].ObservedSecs != 30 {
		t.Errorf("hour = %+v, want 30 s observed and 30 s running", out.Hours[0])
	}

	// An engine the deployment does not run is a 404, not an empty history: "no records" and
	// "no such engine" are answers to different questions and only one of them is reassuring.
	rec = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/admin/engines/nosuch/hourly", nil)
	r.SetPathValue("key", "nosuch")
	a.Uptime(rec, r, store.Identity{ID: "u1"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown engine = %d, want 404", rec.Code)
	}

	// The dates are read by package main and refused in the panel's own error type.
	rec = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/admin/engines/image/hourly?from=yesterday", nil)
	r.SetPathValue("key", "image")
	a.Uptime(rec, r, store.Identity{ID: "u1"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "from must be YYYY-MM-DD") {
		t.Errorf("a date that is not one = %d %s, want 400 naming it", rec.Code, rec.Body.String())
	}
}
