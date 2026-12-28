package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/datalayout"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// teamsScheduleFixture is alice with a daily schedule that is due, a permission for it, and an Agent
// that records what a fire asks it to create.
type teamsScheduleFixture struct {
	*mcpClientFixture
	t       *testing.T
	sched   *scheduler
	slot    string
	creates []map[string]any
	fail    bool
	// garbled cuts the answer to a create short.
	garbled bool
	mu      sync.Mutex
	// account is the one the Agent is connected with.
	account string
	// after is the account from the moment a destination was read, when it changes then.
	after string
	// asked runs before a destination is answered.
	asked func()
}

func newTeamsScheduleFixture(t *testing.T) *teamsScheduleFixture {
	t.Helper()
	ctx := context.Background()
	f := &teamsScheduleFixture{mcpClientFixture: newMCPClientFixture(t), t: t, account: "oid"}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sessions" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.creates = append(f.creates, body)
			if f.fail {
				http.Error(w, "no", http.StatusConflict)
				return
			}
			if f.garbled {
				_, _ = io.WriteString(w, `{"name":`)
				return
			}
			_, _ = io.WriteString(w, `{"name":"s-run"}`)
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/connections/teams/account":
			_ = json.NewEncoder(w).Encode(map[string]string{"accountId": f.connected("")})
		case "/connections/teams/destination":
			account := f.connected("")
			if f.asked != nil {
				f.asked()
			}
			_ = json.NewEncoder(w).Encode(teamsDestination{AccountID: account, Account: "Alice", ClientID: teamsTestClient, DirectoryID: teamsTestDir,
				TeamID: q.Get("team"), ChannelID: q.Get("channel"), RootID: q.Get("message"), Team: "Team", Channel: "General"})
			f.connected(f.after)
		default:
			_, _ = io.WriteString(w, `{"sessions":[]}`)
		}
	}))
	t.Cleanup(agent.Close)
	mgr := f.cfg.mgr
	rt := mgr.rts[f.alice.mem.ID]
	rt.rt = stubRuntime{endpoint: agent.URL, token: "tok"}
	mgr.rts[f.alice.mem.ID] = rt
	putTeamsApp(t, f.mcpClientFixture, teamsTestClient, "teams_post,teams_unattended")
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	f.slot = store.TeamsSlot(due)
	now := store.NowTS()
	if err := f.st.CreateSchedule(ctx, store.Schedule{ID: "sch_t", MembershipID: f.alice.mem.ID, TenantID: f.alice.mem.TenantID,
		SpecKind: "interval", Spec: "86400", SessionMode: "new", AgentKind: "claude", Prompt: "review", WakePolicy: "wake",
		Enabled: true, NextRun: f.slot, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	f.give()
	firer := newWakeFirer(newScheduleCP(mgr), time.Millisecond, 5*time.Second)
	firer.readyInterval = time.Millisecond
	t.Cleanup(firer.waitReleases)
	f.sched = newScheduler(f.st, firer, time.Minute)
	return f
}

// connected returns the account in use, after changing it when to is not empty.
func (f *teamsScheduleFixture) connected(to string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if to != "" {
		f.account = to
	}
	return f.account
}

func (f *teamsScheduleFixture) give() {
	f.t.Helper()
	now := time.Now()
	if _, err := f.st.GiveTeamsPermission(context.Background(), store.TeamsPermission{ScheduleID: "sch_t", MembershipID: f.alice.mem.ID,
		AccountID: "oid", AccountName: "Alice", ClientID: teamsTestClient, DirectoryID: teamsTestDir, TeamID: "team", ChannelID: "19:c@thread.tacv2",
		TeamName: "Team", ChannelName: "General", PostsPerRun: 1, RunSeconds: 3600, EndsAt: now.Add(time.Hour).Unix()}, 0, now); err != nil {
		f.t.Fatal(err)
	}
}

func (f *teamsScheduleFixture) internal(m *mcpClientMember, h func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView), id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/internal/teams", strings.NewReader(body))
	r.SetPathValue("id", id)
	r.Header.Set("Authorization", "Bearer "+mintGitOAuthToken(gitOAuthSignKey(f.cfg.mgr.tokenSigningRoot()), m.mem.ID))
	w := httptest.NewRecorder()
	api := newGitOAuthBridgeAPI(f.cfg.mgr)
	api.withGitOAuthToken(h(api))(w, r)
	return w
}

func (f *teamsScheduleFixture) claim(m *mcpClientMember, id, slot string) teamsClaimOut {
	f.t.Helper()
	b, _ := json.Marshal(teamsClaimIn{teamsRunRef: teamsRunRef{Schedule: "sch_t", Slot: slot, Session: "s-run"}, ID: id, Account: "oid", Team: "team", Channel: "19:c@thread.tacv2"})
	w := f.internal(m, func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
		return a.teamsClaim
	}, "", string(b))
	var out teamsClaimOut
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		f.t.Fatalf("claim: %d %s", w.Code, w.Body.String())
	}
	return out
}

func (f *teamsScheduleFixture) schedules(token bool, h func(a scheduleAPI) func(http.ResponseWriter, *http.Request, store.MembershipView)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("{}"))
	r.SetPathValue("id", "sch_t")
	w := httptest.NewRecorder()
	api := newScheduleAPI(newScheduleCP(f.cfg.mgr))
	if token {
		r.Header.Set("Authorization", "Bearer "+mintScheduleToken(scheduleSignKey(f.cfg.mgr.tokenSigningRoot()), f.alice.mem.ID))
		api.withScheduleToken(h(api))(w, r)
		return w
	}
	mv, _, err := f.st.GetMembershipByID(r.Context(), f.alice.mem.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	h(api)(w, r, mv)
	return w
}

func runNowOf(a scheduleAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
	return a.runNow
}

func resumeOf(a scheduleAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
	return a.resume
}

func runsOf(a scheduleAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
	return a.runs
}

func TestTeamsTimedRunPostsAndRunNowDoesNot(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	if got := f.claim(f.alice, "post-0001", f.slot); got.State != "denied" {
		t.Fatalf("before the run: %+v", got)
	}
	f.sched.tick(context.Background())
	if len(f.creates) != 1 || f.creates[0]["teams_run"] != true || f.creates[0]["schedule_slot"] != f.slot ||
		!strings.Contains(f.creates[0]["initial_prompt"].(string), "team team, channel 19:c@thread.tacv2) without a confirmation, at most 1 time") {
		t.Fatalf("creates = %v", f.creates)
	}
	if got := f.claim(f.bob, "post-0001", f.slot); got.State != "denied" {
		t.Fatalf("another member: %+v", got)
	}
	if got := f.claim(f.alice, "post-0001", f.slot); got.State != "go" || got.StartWithinMs != 20000 {
		t.Fatalf("claim = %+v", got)
	}
	if got := f.claim(f.alice, "post-0001", f.slot); got.State != "open" || got.StartWithinMs != 0 {
		t.Fatalf("the same claim again = %+v", got)
	}
	report := func(m *mcpClientMember, body string) *httptest.ResponseRecorder {
		return f.internal(m, func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
			return a.teamsReport
		}, "post-0001", body)
	}
	if w := report(f.bob, `{"state":"posted"}`); w.Code != http.StatusNotFound {
		t.Fatalf("another member's report: %d", w.Code)
	}
	if w := report(f.alice, `{"state":"refused","reason":"The text said: secret"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a reason that is a text: %d", w.Code)
	}
	if w := report(f.alice, `{"state":"posted","messageId":"1700000000000"}`); w.Code != http.StatusOK {
		t.Fatalf("report: %d %s", w.Code, w.Body.String())
	}
	b, _ := json.Marshal(teamsRunRef{Schedule: "sch_t", Slot: f.slot, Session: "s-run"})
	if w := f.internal(f.alice, func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
		return a.teamsRunEnd
	}, "", string(b)); w.Code != http.StatusOK {
		t.Fatalf("end: %d %s", w.Code, w.Body.String())
	}
	if w := f.schedules(false, runsOf); !strings.Contains(w.Body.String(), `"teams":{"state":"posted","posted":1,"unknown":0,"failed":0}`) {
		t.Fatalf("history = %s", w.Body.String())
	}

	// The workspace may not move the time; the Console may, and its run posts nothing by itself.
	for name, h := range map[string]func(scheduleAPI) func(http.ResponseWriter, *http.Request, store.MembershipView){"run now": runNowOf, "resume": resumeOf} {
		if w := f.schedules(true, h); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "teams_permission") {
			t.Fatalf("%s from the workspace: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := f.schedules(false, runNowOf); w.Code != http.StatusOK {
		t.Fatalf("run now from the Console: %d %s", w.Code, w.Body.String())
	}
	f.sched.tickAt(context.Background(), time.Now().UTC().Add(time.Second))
	if len(f.creates) != 2 || f.creates[1]["teams_run"] != nil || f.creates[1]["initial_prompt"] != "review" {
		t.Fatalf("creates = %v", f.creates)
	}
	runs, err := f.st.ListScheduleRuns(context.Background(), "sch_t", f.alice.mem.ID, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %v %v", runs, err)
	}
	origins := map[string]bool{runs[0].Origin: true, runs[1].Origin: true}
	if !origins[store.ScheduleOriginTimer] || !origins[store.ScheduleOriginConsole] {
		t.Fatalf("origins = %v", origins)
	}
	// Without a permission the workspace runs it as before.
	if _, err := f.st.StopTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if w := f.schedules(true, runNowOf); w.Code != http.StatusOK {
		t.Fatalf("run now without a permission: %d %s", w.Code, w.Body.String())
	}
	if sch, _, _ := f.st.GetSchedule(context.Background(), "sch_t"); sch.FireOrigin() != store.ScheduleOriginSession {
		t.Fatalf("origin = %q", sch.FireOrigin())
	}
}

// A fire that started no session leaves nothing open.
func TestTeamsRunOfAFailedFireIsClosed(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	f.fail = true
	f.sched.tick(context.Background())
	if len(f.creates) != 1 {
		t.Fatalf("creates = %v", f.creates)
	}
	if got := f.claim(f.alice, "post-0001", f.slot); got.State != "denied" || got.Reason != store.TeamsDenyRunClosed {
		t.Fatalf("claim = %+v", got)
	}
}

func TestTeamsPermissionStopsAtDisconnect(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	relayed := false
	h := f.cfg.teamsDisconnect(func(http.ResponseWriter, *http.Request) {
		relayed = true
		f.give() // one that still saw the account
	})
	r := f.asMember(httptest.NewRequest(http.MethodDelete, "/api/connections/teams", nil), f.alice)
	newAgentProxyAPI(f.cfg.mgr).withResolved(h)(httptest.NewRecorder(), r)
	if _, ok, err := f.st.GetTeamsPermission(r.Context(), "sch_t", f.alice.mem.ID); err != nil || ok || !relayed {
		t.Fatalf("permission left = %v, relayed = %v, %v", ok, relayed, err)
	}
}

func TestSuspendTeamsAfterRestore(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	dir := t.TempDir()
	suspended := func() string {
		t.Helper()
		if err := suspendTeamsAfterRestore(context.Background(), f.st, dir); err != nil {
			t.Fatal(err)
		}
		p, _, err := f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p.Suspended
	}
	if got := suspended(); got != "" {
		t.Fatalf("suspended (%s) with no restore", got)
	}
	marker := filepath.Join(dir, datalayout.RestoredMarker)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := suspended(); got != store.TeamsSuspendedRestored {
		t.Fatalf("suspended = %q", got)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the marker is still there: %v", err)
	}
}

func TestTeamsPermissionIsGivenForWhatWasShown(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	put := func(m *mcpClientMember, change func(in *teamsPermissionIn)) *httptest.ResponseRecorder {
		in := teamsPermissionIn{AccountID: "oid", TeamID: "team2", ChannelID: "19:d@thread.tacv2", RootID: "17", PostsPerRun: 2, RunSeconds: 600, Days: 7}
		if change != nil {
			change(&in)
		}
		b, _ := json.Marshal(in)
		r := f.asMember(httptest.NewRequest(http.MethodPut, "/api/schedules/sch_t/teams-permission", strings.NewReader(string(b))), m)
		r.SetPathValue("id", "sch_t")
		w := httptest.NewRecorder()
		newAgentProxyAPI(f.cfg.mgr).withResolved(f.cfg.giveTeamsPermission(newTeamsPermissionAPI(f.cfg.mgr)))(w, r)
		return w
	}
	for want, change := range map[string]func(*teamsPermissionIn){
		"bad_request":           func(in *teamsPermissionIn) { in.PostsPerRun = store.TeamsMaxPostsPerRun + 1 },
		"teams_account_changed": func(in *teamsPermissionIn) { in.AccountID = "another" },
		"schedule_changed":      func(in *teamsPermissionIn) { in.Generation = 9 },
	} {
		if w := put(f.alice, change); w.Code < 400 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", want, w.Code, w.Body.String())
		}
	}
	if w := put(f.bob, nil); w.Code < 400 {
		t.Errorf("another member's schedule: %d", w.Code)
	}
	if p, _, _ := f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID); p.TeamID != "team" {
		t.Fatalf("a refused request changed the permission: %+v", p)
	}
	if w := put(f.alice, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"channel":"General"`) {
		t.Fatalf("give: %d %s", w.Code, w.Body.String())
	}
	p, ok, err := f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID)
	if err != nil || !ok || p.RootID != "17" || p.PostsPerRun != 2 || p.RunSeconds != 600 || p.AccountID != "oid" {
		t.Fatalf("permission = %+v %v %v", p, ok, err)
	}
	if n := teamsRunNote(p); !strings.Contains(n, "message 17") || strings.Contains(n, "post_message") || strings.Contains(n, "General") {
		t.Errorf("note = %s", n)
	}
	self := func(in *teamsPermissionIn) {
		in.TeamID, in.ChannelID, in.RootID = store.TeamsSelfTeam, store.TeamsSelfChannel, ""
	}
	if w := put(f.alice, self); w.Code != http.StatusForbidden {
		t.Errorf("the own chat without its setting: %d %s", w.Code, w.Body.String())
	}
	putTeamsApp(t, f.mcpClientFixture, teamsTestClient, "teams_chats")
	if w := put(f.alice, func(in *teamsPermissionIn) { self(in); in.TeamID = "team2" }); w.Code != http.StatusBadRequest {
		t.Errorf("the own chat in a team: %d", w.Code)
	}
	if w := put(f.alice, self); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unavailable":"teams_unattended_off","self_available":true`) {
		t.Errorf("the own chat: %d %s", w.Code, w.Body.String())
	}
	p, _, _ = f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID)
	if n := teamsRunNote(p); !strings.Contains(n, "send_to_self") || strings.Contains(n, "post_message") {
		t.Errorf("note = %s", n)
	}
	var body map[string]any
	if _ = json.Unmarshal(buildInjectBodyFor(store.Schedule{}, time.Now(), "note", p.Self()), &body); body["teams_run"] != true || body["teams_self"] != true {
		t.Errorf("create = %v", body)
	}
	putTeamsApp(t, f.mcpClientFixture, teamsTestClient, "teams_post,teams_unattended")
	f.after = "another"
	if w := put(f.alice, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "teams_account_changed") {
		t.Errorf("the account changed meanwhile: %d %s", w.Code, w.Body.String())
	}
	if _, ok, _ := f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID); ok {
		t.Error("a permission for the account before is left")
	}
	f.account, f.after = "oid", ""
	putTeamsApp(t, f.mcpClientFixture, teamsTestClient, "teams_post")
	if w := put(f.alice, nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "teams_unattended_off") {
		t.Errorf("switched off: %d %s", w.Code, w.Body.String())
	}
	if teamsRunKind("codex") || !teamsRunKind("") || !teamsRunKind("claude") {
		t.Error("only Claude Code sessions qualify")
	}
}

func TestTeamsPermissionStopsAtAnotherAccount(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	confirm := func(status int) bool {
		h := f.cfg.teamsConfirm(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		r := f.asMember(httptest.NewRequest(http.MethodPost, "/api/connections/teams/confirm", nil), f.alice)
		newAgentProxyAPI(f.cfg.mgr).withResolved(h)(httptest.NewRecorder(), r)
		_, ok, err := f.st.GetTeamsPermission(r.Context(), "sch_t", f.alice.mem.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !confirm(http.StatusOK) {
		t.Fatal("the same account ended the permission")
	}
	f.account = "another"
	if !confirm(http.StatusConflict) {
		t.Fatal("a refused confirmation ended the permission")
	}
	if confirm(http.StatusOK) {
		t.Fatal("another account kept the permission")
	}
}

// Another account and back while a permission is being given: the switch ends that permission too.
func TestTeamsPermissionEndsWithASwitchThereAndBack(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	switched := make(chan struct{})
	f.asked = func() {
		go func() {
			defer close(switched)
			for _, to := range []string{"another", "oid"} {
				h := f.cfg.teamsConfirm(func(w http.ResponseWriter, _ *http.Request) { f.connected(to) })
				r := f.asMember(httptest.NewRequest(http.MethodPost, "/api/connections/teams/confirm", nil), f.alice)
				newAgentProxyAPI(f.cfg.mgr).withResolved(h)(httptest.NewRecorder(), r)
			}
		}()
		// Unordered, both confirmations are through before the destination is answered.
		select {
		case <-switched:
		case <-time.After(300 * time.Millisecond):
		}
	}
	b, _ := json.Marshal(teamsPermissionIn{AccountID: "oid", TeamID: "team2", ChannelID: "19:d@thread.tacv2", PostsPerRun: 1, RunSeconds: 600, Days: 7})
	r := f.asMember(httptest.NewRequest(http.MethodPut, "/api/schedules/sch_t/teams-permission", strings.NewReader(string(b))), f.alice)
	r.SetPathValue("id", "sch_t")
	w := httptest.NewRecorder()
	newAgentProxyAPI(f.cfg.mgr).withResolved(f.cfg.giveTeamsPermission(newTeamsPermissionAPI(f.cfg.mgr)))(w, r)
	<-switched
	if p, ok, err := f.st.GetTeamsPermission(context.Background(), "sch_t", f.alice.mem.ID); err != nil || ok {
		t.Fatalf("give: %d; permission left = %+v %v", w.Code, p, err)
	}
}

// An answer that names no session leaves the slot due, and the next try binds the run.
func TestTeamsRunWaitsForItsSession(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	f.garbled = true
	f.sched.tick(context.Background())
	if got := f.claim(f.alice, "post-0001", f.slot); got.Reason != store.TeamsDenyBusy {
		t.Fatalf("claim = %+v", got)
	}
	f.garbled = false
	f.sched.tickAt(context.Background(), time.Now().UTC().Add(5*time.Minute))
	if len(f.creates) != 2 || f.creates[0]["idempotency_key"] != f.creates[1]["idempotency_key"] {
		t.Fatalf("creates = %v", f.creates)
	}
	if got := f.claim(f.alice, "post-0001", f.slot); got.State != "go" {
		t.Fatalf("claim after the retry = %+v", got)
	}
}

func TestRunsInWeek(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		kind, spec string
		want       int
	}{
		{"cron", "0 9 * * *", 7}, {"cron", "0 9 * * 1-5", 5}, {"cron", "*/30 * * * *", 7 * 48}, {"interval", "86400", 7},
		{"once", "2026-12-23T09:00:00Z", 1}, {"once", "2027-02-01T09:00:00Z", 0}, {"cron", "* * * * *", 7 * 24 * 60},
	} {
		if got := runsInWeek(store.Schedule{SpecKind: c.kind, Spec: c.spec}, now); got != c.want {
			t.Errorf("%s %s = %d, want %d", c.kind, c.spec, got, c.want)
		}
	}
}
