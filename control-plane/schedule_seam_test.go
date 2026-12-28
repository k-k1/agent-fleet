package main

// Scheduled execution through the real mux, manager and lifecycle. What needs only a store is tested
// in internal/schedsrv.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// scheduleCPOn is a Control Plane that has only a store.
func scheduleCPOn(st store.Store) schedsrv.CP { return newScheduleCP(&manager{store: st}) }

// listedStore always lists one row as due, as it was when it was read: what a tick holds that listed
// it before something else changed it.
type listedStore struct {
	*store.SQL
	row store.Schedule
}

func (s listedStore) ListDueSchedules(context.Context, string) ([]store.Schedule, error) {
	return []store.Schedule{s.row}, nil
}

// fakeFirer records the schedules it was asked to fire.
type fakeFirer struct {
	mu     sync.Mutex // TickAt fires due schedules concurrently
	fired  []string
	status string
	err    error
}

func (f *fakeFirer) Fire(_ context.Context, sch store.Schedule, _ time.Time) (string, string, error) {
	f.mu.Lock()
	f.fired = append(f.fired, sch.ID)
	f.mu.Unlock()
	if f.status == "" {
		return "fired", "", f.err
	}
	return f.status, "", f.err
}

// doJSON invokes a bare handler with a JSON body and optional path id.
func doJSON(h func(http.ResponseWriter, *http.Request, store.MembershipView), mv store.MembershipView, method, body, id string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "/", strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, "/", nil)
	}
	if id != "" {
		r.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	h(rec, r, mv)
	return rec
}

func assertWakeNotifications(t *testing.T, st *store.SQL, wake store.Schedule, reasons ...string) {
	t.Helper()
	notes, err := st.ListNotifications(t.Context(), wake.MembershipID, "", 10)
	if err != nil || len(notes) != len(reasons) {
		t.Fatalf("wake notifications = %+v, want %d, err=%v", notes, len(reasons), err)
	}
	for i, want := range reasons {
		n := notes[i]
		if n.Kind != "watch-wake-failed" || n.TargetType != "workspace" || n.TargetID != "" ||
			n.EventID != "watch-wake-failed:"+wake.ID {
			t.Fatalf("unexpected notification: %+v", n)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(n.Payload), &payload); err != nil || len(payload) != 2 ||
			payload["at"] != wake.Spec || payload["reason"] != want {
			t.Fatalf("wake notification payload = %s, want original time %s and reason %q, err=%v", n.Payload, wake.Spec, want, err)
		}
	}
}

func limitResumeBody(at time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"session": "s1", "resume_at": at.UTC().Format(time.RFC3339), "agent_kind": "claude", "locale": "en",
	})
	return string(b)
}

// legacyHeld is a row as an earlier Agent's generic POST left it: Agent-written label, fixed shape,
// held, never fired.
func legacyHeld(mv store.MembershipView, id string, spec time.Time, mut func(*store.Schedule)) store.Schedule {
	created := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	s := store.Schedule{ID: id, MembershipID: mv.MembershipID, TenantID: mv.TenantID, SpecKind: "once",
		Spec: spec.UTC().Format(time.RFC3339), TZ: "UTC", SessionMode: "reuse", ReuseTarget: "s",
		SpecLabel:           schedlimit.Label("ja", "s"),
		MissingTargetPolicy: "fail", OverlapPolicy: "skip", WakePolicy: "wake", AgentKind: "claude",
		Prompt: schedlimit.Prompts[2], Enabled: true, ApprovalPending: true,
		ManagedKind: store.ScheduleKindLegacy,
		NextRun:     spec.UTC().Format(time.RFC3339), CreatedAt: created, UpdatedAt: created}
	if mut != nil {
		mut(&s)
	}
	return s
}

// The approve route through the real mux: the schedule token alone cannot reach it, a member
// cannot approve another member's schedule, and the owner can (#4631).
func TestScheduleApproveRouteThroughTheMux(t *testing.T) {
	e := newInboxEnv(t)
	ctx := context.Background()
	mid := e.members["a"]
	tok := schedsrv.MintToken(schedsrv.SignKey(e.mgr.tokenSigningRoot()), mid)

	body := strings.NewReader(`{"spec_kind":"interval","spec":"3600","prompt":"p"}`)
	req := httptest.NewRequest("POST", "/internal/schedules", body)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("token create %d %s", rec.Code, rec.Body.String())
	}
	d := decode[schedsrv.DTO](t, rec)
	if !d.ApprovalPending {
		t.Fatalf("token-created schedule is not held: %+v", d)
	}
	approve := fmt.Sprintf(`{"generation":%d}`, d.Generation)

	// The token alone: no approve on the internal face, and the member route wants a login.
	for _, path := range []string{"/internal/schedules/" + d.ID + "/approve", "/api/schedules/" + d.ID + "/approve"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(approve))
		r.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		e.mux.ServeHTTP(rr, r)
		if rr.Code == http.StatusOK {
			t.Fatalf("%s approved with the token alone", path)
		}
	}
	// Another member of the tenant does not see it as theirs.
	if rr := e.do("c", "POST", "/api/schedules/"+d.ID+"/approve", map[string]any{"generation": d.Generation}); rr.Code != http.StatusNotFound {
		t.Fatalf("other member: %d %s", rr.Code, rr.Body.String())
	}
	if got, _, _ := e.st.GetSchedule(ctx, d.ID); !got.ApprovalPending {
		t.Fatal("refused approvals still cleared the hold")
	}
	if rr := e.do("a", "POST", "/api/schedules/"+d.ID+"/approve", map[string]any{"generation": d.Generation}); rr.Code != http.StatusOK {
		t.Fatalf("owner approve %d %s", rr.Code, rr.Body.String())
	}
	if got, _, _ := e.st.GetSchedule(ctx, d.ID); got.ApprovalPending {
		t.Fatal("owner approval did not clear the hold")
	}
}

// A retarget confirmation left open in one tab cannot overwrite what a second tab did meanwhile
// (#5492). Driven through the member route, so what the Console sends and reads back is what is
// judged: both tabs start from the same list.
func TestScheduleStaleRetargetCannotOverwriteASecondTab(t *testing.T) {
	for _, c := range []struct {
		name   string
		second func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder
		want   func(s store.Schedule) bool
	}{
		{"another target", func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/schedules/"+id, map[string]any{"generation": gen, "reuse_target": "second-tab"})
		}, func(s store.Schedule) bool { return s.SessionMode == "reuse" && s.ReuseTarget == "second-tab" }},
		{"assistant mode", func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/schedules/"+id, map[string]any{"generation": gen, "session_mode": "assistant", "reuse_target": "conv-1"})
		}, func(s store.Schedule) bool { return s.SessionMode == "assistant" && s.ReuseTarget == "conv-1" }},
		{"pause", func(e *inboxEnv, id string, _ int) *httptest.ResponseRecorder {
			return e.do("a", "POST", "/api/schedules/"+id+"/pause", nil)
		}, func(s store.Schedule) bool { return !s.Enabled && s.ReuseTarget == "old-sess" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newInboxEnv(t)
			ctx := context.Background()
			now := store.NowTS()
			sc := store.Schedule{ID: "sch_tabs", MembershipID: e.members["a"], TenantID: "default", SpecKind: "interval", Spec: "3600",
				TZ: "UTC", WakePolicy: "wake", AgentKind: "claude", OverlapPolicy: "skip",
				SessionMode: "reuse", ReuseTarget: "old-sess", MissingTargetPolicy: "fail", Prompt: "p", Enabled: true,
				NextRun: "2099-01-01T00:00:00Z", CreatedAt: now, UpdatedAt: now}
			if err := e.st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
			list := decode[[]schedsrv.DTO](t, e.do("a", "GET", "/api/schedules", nil))
			if len(list) != 1 {
				t.Fatalf("list: %+v", list)
			}
			seen := list[0].Generation

			if rr := c.second(e, sc.ID, seen); rr.Code != http.StatusOK {
				t.Fatalf("second tab: %d %s", rr.Code, rr.Body.String())
			}
			rr := e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": seen, "reuse_target": "first-tab"})
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "schedule_changed") {
				t.Fatalf("stale retarget: %d %s, want 409 schedule_changed", rr.Code, rr.Body.String())
			}
			got, _, _ := e.st.GetSchedule(ctx, sc.ID)
			if !c.want(got) {
				t.Fatalf("the stale retarget changed the row: %+v", got)
			}

			// After a refresh the same member edit goes through.
			list = decode[[]schedsrv.DTO](t, e.do("a", "GET", "/api/schedules", nil))
			rr = e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": list[0].Generation, "reuse_target": "first-tab"})
			if rr.Code != http.StatusOK {
				t.Fatalf("retarget after a refresh: %d %s", rr.Code, rr.Body.String())
			}
			// The answer carries the new version, so the next edit from it needs no list read.
			next := decode[schedsrv.DTO](t, rr)
			if rr := e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": next.Generation, "spec_label": "x"}); rr.Code != http.StatusOK {
				t.Fatalf("edit from the returned version: %d %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// Through the real mux: a valid token books, a wrong one is refused, and the booking is not held.
func TestLimitResumeRouteThroughTheMux(t *testing.T) {
	e := newInboxEnv(t)
	tok := schedsrv.MintToken(schedsrv.SignKey(e.mgr.tokenSigningRoot()), e.members["a"])
	call := func(auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/internal/schedules/limit-resume", strings.NewReader(limitResumeBody(time.Now().Add(time.Hour))))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		return rec
	}
	for name, auth := range map[string]string{"none": "", "garbage": "afs_nope.nope", "other credential": "x." + tok} {
		if rec := call(auth); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, rec.Code)
		}
	}
	rec := call(tok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid token: %d %s", rec.Code, rec.Body.String())
	}
	if d := decode[schedsrv.DTO](t, rec); d.ApprovalPending || !d.Enabled {
		t.Fatalf("held or disabled: %+v", d)
	}
}

func TestSchedulerRecoversOnlyReportedLegacyLimitResume(t *testing.T) {
	st, ws, mgr := reaperLifecycleFixture(t)
	ctx := t.Context()
	mv := store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}
	slot := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	early := legacyHeld(mv, "early", slot, nil)
	pending := legacyHeld(mv, "pending", slot.Add(time.Minute), nil)
	unrelated := legacyHeld(mv, "other-window", slot.Add(time.Hour), nil)
	for _, row := range []store.Schedule{early, pending, unrelated} {
		if err := st.CreateSchedule(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	var answer atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/sessions/s/status" || r.URL.Query().Get("limit_resume") != "1" ||
			r.Header.Get("Authorization") != "Bearer test-agent" {
			t.Errorf("unexpected Agent request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := unrelated.ID
		if answer.Load() == 1 {
			id = pending.ID
		}
		writeJSON(w, http.StatusOK, map[string]string{"name": "s", "pendingLimitResumeId": id})
	}))
	t.Cleanup(agent.Close)
	mgr.rtFactory = fixedRuntimeFactory{stubRuntime{endpoint: agent.URL, token: "test-agent"}}
	firer := &fakeFirer{}
	sc := schedsrv.New(st, firer, time.Minute)
	sc.PendingLimitResumeID = schedsrv.NewWakeFirer(newScheduleCP(mgr), time.Minute, time.Minute).PendingLimitResumeID

	sc.TickAt(ctx, slot)
	if len(firer.fired) != 0 {
		t.Fatalf("a report for another window caused delivery: %v", firer.fired)
	}
	other, ok, err := st.GetSchedule(ctx, unrelated.ID)
	if err != nil || !ok || other.ApprovalPending || other.NextRun != unrelated.Spec {
		t.Fatalf("unrelated booking lost its original slot: %+v, %v, %v", other, ok, err)
	}
	answer.Store(1)
	sc.TickAt(ctx, slot.Add(time.Minute))
	sc.TickAt(ctx, slot.Add(2*time.Minute))
	if !slices.Equal(firer.fired, []string{pending.ID}) {
		t.Fatalf("fired %v, want only the Agent's pending ID", firer.fired)
	}
	if _, ok, err := st.GetSchedule(ctx, early.ID); err != nil || ok {
		t.Fatalf("duplicate still exists: %v, %v", ok, err)
	}
	sc.TickAt(ctx, slot.Add(time.Hour))
	if !slices.Equal(firer.fired, []string{pending.ID, unrelated.ID}) {
		t.Fatalf("fired %v, want the unrelated booking to fire at its own slot", firer.fired)
	}
}

func TestRunningWakeHoldsAgainstIdleStopButNotExplicitStop(t *testing.T) {
	ctx := context.Background()
	_, ws, mgr := reaperLifecycleFixture(t)
	rt := newReaperFenceRuntime(t)
	rp := &reaper{mgr: mgr}
	done := make(chan struct{})
	go func() {
		rp.stopWorkspace(ctx, rt, ws, time.Second, 0)
		close(done)
	}()
	select {
	case <-rt.fenceEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle stop did not reach its fence")
	}
	mgr.rts, mgr.rtFactory = map[string]cachedRT{}, fixedRuntimeFactory{rt: rt}
	f := schedsrv.NewWakeFirer(newScheduleCP(mgr), 2*time.Second, time.Second)
	t.Cleanup(f.WaitReleases)
	res := &resolved{ws: ws, rt: rt, mv: store.MembershipView{MembershipID: ws.MembershipID}}
	status, session, err := f.Fire(ctx, store.Schedule{MembershipID: ws.MembershipID, TenantID: ws.TenantID, SessionMode: "wake", WakePolicy: "wake"}, time.Now())
	if err != nil || status != "fired_wake_running" || session != "" {
		t.Fatalf("wake = %q, %q, %v", status, session, err)
	}
	close(rt.fenceRelease)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle stop did not finish")
	}
	if rt.stops.Load() != 0 {
		t.Fatal("idle stop interrupted the wake")
	}
	manualRT := newReaperFenceRuntime(t)
	close(manualRT.fenceRelease)
	res.rt = manualRT
	rec := httptest.NewRecorder()
	workspaceAPI{mgr: mgr}.stop(rec, httptest.NewRequest(http.MethodPost, "/stop", nil), res)
	if rec.Code != http.StatusOK || manualRT.stops.Load() != 1 {
		t.Fatalf("explicit stop: status=%d stops=%d body=%s", rec.Code, manualRT.stops.Load(), rec.Body.String())
	}
}
