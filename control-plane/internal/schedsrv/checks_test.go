package schedsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// A schedule names the kind every fire creates, so saving one with an unregistered kind is
// refused (it would fail at fire time) — and a fire of a row that predates the check is refused
// before the Workspace is touched instead of launching claude. An assistant schedule ignores
// agent_kind and an empty kind stays claude.
func TestScheduleRefusesUnregisteredKind(t *testing.T) {
	api, _, mv := newSchedAPITest(t)
	for _, kind := range []string{"Codex", " codex", "kiro-cli", "llamacpp"} {
		b := `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x","agent_kind":"` + kind + `"}`
		rec := doJSON(api.Create, mv, "POST", b, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_kind") {
			t.Errorf("create agent_kind %q -> %d %s, want 400 bad_kind", kind, rec.Code, rec.Body.String())
		}
	}
	for _, kind := range []string{"codex", "claude", ""} {
		b := `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x","agent_kind":"` + kind + `"}`
		if rec := doJSON(api.Create, mv, "POST", b, ""); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Errorf("create agent_kind %q -> %d %s, want it accepted", kind, rec.Code, rec.Body.String())
		}
	}
	rec := doJSON(api.Create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x"}`, "")
	var dto DTO
	_ = json.Unmarshal(rec.Body.Bytes(), &dto)
	for _, kind := range []string{"Codex", " codex", "kiro-cli", "llamacpp"} {
		up := consolePatch(api, mv, `{"agent_kind":"`+kind+`"}`, dto.ID)
		if up.Code != http.StatusBadRequest || !strings.Contains(up.Body.String(), "bad_kind") {
			t.Errorf("update agent_kind %q -> %d %s, want 400 bad_kind", kind, up.Code, up.Body.String())
		}
	}
	if up := consolePatch(api, mv, `{"agent_kind":"codex"}`, dto.ID); up.Code != http.StatusOK {
		t.Errorf("update agent_kind codex -> %d %s", up.Code, up.Body.String())
	}
	// An assistant schedule may hold any agent_kind, but leaving assistant mode makes it live.
	as := doJSON(api.Create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x","session_mode":"assistant","agent_kind":"Codex"}`, "")
	var adto DTO
	_ = json.Unmarshal(as.Body.Bytes(), &adto)
	for _, mode := range []string{"new", "reuse"} {
		up := consolePatch(api, mv, `{"session_mode":"`+mode+`"}`, adto.ID)
		if up.Code != http.StatusBadRequest || !strings.Contains(up.Body.String(), "bad_kind") {
			t.Errorf("assistant -> %s keeping agent_kind Codex -> %d %s, want 400 bad_kind", mode, up.Code, up.Body.String())
		}
	}
	if up := consolePatch(api, mv, `{"prompt":"y"}`, adto.ID); up.Code != http.StatusOK {
		t.Errorf("editing an assistant schedule's prompt -> %d %s", up.Code, up.Body.String())
	}
	if up := consolePatch(api, mv, `{"session_mode":"new","agent_kind":"codex"}`, adto.ID); up.Code != http.StatusOK {
		t.Errorf("assistant -> new with a valid kind -> %d %s", up.Code, up.Body.String())
	}
	// agent_kind is ignored by an assistant fire, so it is not validated there.
	if rec := doJSON(api.Create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x","session_mode":"assistant","agent_kind":"Codex"}`, ""); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Errorf("assistant schedule with an ignored agent_kind -> %d %s", rec.Code, rec.Body.String())
	}

	for _, kind := range []string{"Codex", " codex", "kiro-cli", "llamacpp"} {
		// Without a store the first store call would panic: the refusal has to come first.
		_, _, err := (&WakeFirer{cp: scheduleCPOn(nil)}).Fire(t.Context(), store.Schedule{ID: "s", SessionMode: "new", AgentKind: kind}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "accepted kinds") {
			t.Errorf("fire agent_kind %q = %v, want a refusal naming the accepted kinds", kind, err)
		}
	}
}

func TestScheduleRouteSelection(t *testing.T) {
	t.Parallel()
	api, _, mv := newSchedAPITest(t)
	const base = `"spec_kind":"cron","spec":"0 9 * * *","prompt":"x"`
	for name, b := range map[string]string{
		"known route, not on the kind's list": `{` + base + `,"route":"vertex"}`,
		"on another kind":                     `{` + base + `,"agent_kind":"codex","route":"openai-api"}`,
		"unknown route":                       `{` + base + `,"route":"nope"}`,
		"connection without route":            `{` + base + `,"route_connection":"c1"}`,
		"on an assistant schedule":            `{` + base + `,"session_mode":"assistant","route":"anthropic-api"}`,
		"reuse mode":                          `{` + base + `,"session_mode":"reuse","reuse_target":"s1","route":"vertex"}`,
	} {
		rec := doJSON(api.Create, mv, "POST", b, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "route") {
			t.Errorf("create %s -> %d %s, want 400 naming the route", name, rec.Code, rec.Body.String())
		}
	}
	// No selection: created, and read back with no route key.
	rec := doJSON(api.Create, mv, "POST", `{`+base+`}`, "")
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("create without a route -> %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"route`) {
		t.Errorf("a schedule with no selection reads back with one: %s", rec.Body.String())
	}
	var dto DTO
	_ = json.Unmarshal(rec.Body.Bytes(), &dto)
	for name, patch := range map[string]string{
		"route":      `{"route":"vertex"}`,
		"connection": `{"route_connection":"c1"}`,
		"unknown":    `{"route":"nope"}`,
	} {
		up := consolePatch(api, mv, patch, dto.ID)
		if up.Code != http.StatusBadRequest || !strings.Contains(up.Body.String(), "route") {
			t.Errorf("update %s -> %d %s, want 400", name, up.Code, up.Body.String())
		}
	}
	if up := consolePatch(api, mv, `{"route":""}`, dto.ID); up.Code != http.StatusOK {
		t.Errorf("clearing the route -> %d %s", up.Code, up.Body.String())
	}
}

// A fire of a row that carries a selection the snapshot does not accept is refused before the
// Workspace is touched, in every session mode: new, reuse (first create and rotation) alike.
func TestFireRefusesRouteSelection(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"new", "reuse"} {
		for _, kind := range []string{"", "claude", "codex"} {
			// Without a store the first store call would panic: the refusal has to come first.
			_, _, err := (&WakeFirer{cp: scheduleCPOn(nil)}).Fire(t.Context(), store.Schedule{ID: "s", SessionMode: mode, AgentKind: kind,
				Route: "vertex", RouteConnection: "c1"}, time.Now())
			if err == nil || !strings.Contains(err.Error(), "route_unsupported") {
				t.Errorf("fire %s/%q = %v, want a route_unsupported refusal", mode, kind, err)
			}
		}
	}
}

// The bodies a fire sends carry the selection when the row has one, and no route key when not.
func TestScheduleBodiesCarryRoute(t *testing.T) {
	t.Parallel()
	slot := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	sch := store.Schedule{ID: "s", SessionMode: "new", AgentKind: "claude", Prompt: "p"}
	for name, build := range map[string]func(store.Schedule) []byte{
		"new":   func(s store.Schedule) []byte { return buildInjectBody(s, slot) },
		"reuse": func(s store.Schedule) []byte { return buildReuseCreateBody(s, slot, "t") },
	} {
		var plain map[string]any
		_ = json.Unmarshal(build(sch), &plain)
		if _, has := plain["route"]; has {
			t.Errorf("%s: a row with no selection sends a route: %v", name, plain["route"])
		}
		sch2 := sch
		sch2.Route, sch2.RouteConnection = "anthropic-api", "c1"
		var with struct {
			Route map[string]string `json:"route"`
		}
		_ = json.Unmarshal(build(sch2), &with)
		if with.Route["route"] != "anthropic-api" || with.Route["connection"] != "c1" {
			t.Errorf("%s: route = %v, want the row's selection", name, with.Route)
		}
	}
}

// The selection survives the store round trip, and a row written without one reads back empty.
func TestScheduleRouteStoreRoundTrip(t *testing.T) {
	t.Parallel()
	api, _, mv := newSchedAPITest(t)
	st := api.store
	rec := doJSON(api.Create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x"}`, "")
	var dto DTO
	_ = json.Unmarshal(rec.Body.Bytes(), &dto)
	sch, ok, err := st.GetSchedule(t.Context(), dto.ID)
	if err != nil || !ok || sch.Route != "" || sch.RouteConnection != "" {
		t.Fatalf("default row: %+v %v %v", sch, ok, err)
	}
	sch.Route, sch.RouteConnection = "anthropic-api", "c1"
	if err := st.UpdateSchedule(t.Context(), sch, sch.Arm()); err != nil {
		t.Fatal(err)
	}
	got, _, _ := st.GetSchedule(t.Context(), dto.ID)
	if got.Route != "anthropic-api" || got.RouteConnection != "c1" {
		t.Errorf("stored selection = %q/%q", got.Route, got.RouteConnection)
	}
}

// A schedule that names a route never sends its prompt to an existing session that is not
// demonstrably on it: not one with no selection (the reviewer's case: subscription by default),
// not one on another route, and not one whose Agent does not report a route at all. A schedule
// without a route sends exactly as before, whatever the target's selection.
func TestFireReuseRefusesATargetOnAnotherRoute(t *testing.T) {
	t.Parallel()
	sel := &agentroutes.Selection{Route: "anthropic-api", Connection: "ANTHROPIC_API_KEY@0123456789abcdef"}
	bed := &agentroutes.Selection{Route: "bedrock", Connection: "p1@us-east-1#00112233aabbccdd"}
	for name, tc := range map[string]struct {
		target  agentsession.Session
		route   string
		conn    string
		wantErr bool
	}{
		"target has no selection":    {agentsession.Session{Name: "t", Alive: true, State: "idle"}, "anthropic-api", "", true},
		"target on another route":    {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: &agentroutes.Selection{Route: "anthropic-subscription"}}, "anthropic-api", "", true},
		"another connection":         {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: sel}, "anthropic-api", "OTHER_KEY", true},
		"same route, any connection": {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: sel}, "anthropic-api", "", false},
		"same route and slot":        {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: sel}, "anthropic-api", "ANTHROPIC_API_KEY", false},
		"bound, same instance":       {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: sel}, "anthropic-api", "ANTHROPIC_API_KEY@0123456789abcdef", false},
		"bound, another instance":    {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: sel}, "anthropic-api", "ANTHROPIC_API_KEY@fedcba9876543210", true},
		"bound, target bare":         {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: &agentroutes.Selection{Route: "anthropic-api", Connection: "ANTHROPIC_API_KEY"}}, "anthropic-api", "ANTHROPIC_API_KEY@0123456789abcdef", true},
		"no route on the schedule":   {agentsession.Session{Name: "t", Alive: true, State: "idle"}, "", "", false},
		// A bedrock session stores its connection bound to the profile's identity.
		"bedrock, profile and region": {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p1@us-east-1", false},
		"bedrock, profile's own":      {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p1@", false},
		"bedrock, the same binding":   {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p1@us-east-1#00112233aabbccdd", false},
		"bedrock, another binding":    {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p1@us-east-1#ffffffffffffffff", true},
		"bedrock, another region":     {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p1@eu-west-1", true},
		"bedrock, another profile":    {agentsession.Session{Name: "t", Alive: true, State: "idle", Route: bed}, "bedrock", "p2@", true},
	} {
		a := &fakeAgent{sessions: []agentsession.Session{tc.target}}
		sch := store.Schedule{ID: "sch_rt", SessionMode: "reuse", ReuseTarget: "t", Prompt: "go", Route: tc.route, RouteConnection: tc.conn}
		f, res, _, ctx := newReuseFixture(t, a, sch)
		status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
		if tc.wantErr {
			if err == nil || len(a.inputs) != 0 {
				t.Errorf("%s: status=%q err=%v inputs=%v, want a refusal before anything is sent", name, status, err, a.inputs)
			}
			continue
		}
		if err != nil || len(a.inputs) != 1 {
			t.Errorf("%s: status=%q err=%v inputs=%v, want it sent", name, status, err, a.inputs)
		}
	}
}

// The resume is conditional: an owner's pause between the restore's read and its write wins.
func TestResumeHeldScheduleLosesToAnOwnerPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	eachDialect(t, func(t *testing.T, e *schedEnv) {
		st, mid := e.st, e.members["a"]
		now := store.NowTS()
		_ = st.CreateSchedule(ctx, store.Schedule{ID: "S", MembershipID: mid, SpecKind: "interval", Spec: "3600",
			TZ: "UTC", Enabled: true, NextRun: now, CreatedAt: now, UpdatedAt: now})
		_ = st.SetMembershipStatus(ctx, mid, "inactive")
		if held, _ := st.HoldScheduleForRemoval(ctx, "S", now, now, StatusMembershipInactive, now); !held {
			t.Fatal("not held")
		}
		read, _, _ := st.GetSchedule(ctx, "S") // the restore's read
		if err := st.SetScheduleEnabled(ctx, "S", mid, false, "", now); err != nil {
			t.Fatal(err) // the owner's pause lands in between
		}
		if ok, err := resumeHeldSchedule(ctx, st, read, time.Now().UTC()); err != nil || ok {
			t.Fatalf("resume over an owner pause = %v %v, want no-op", ok, err)
		}
		if got, _, _ := st.GetSchedule(ctx, "S"); got.Enabled {
			t.Error("the owner's pause was overwritten")
		}
	})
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
		if got := RunsInWeek(store.Schedule{SpecKind: c.kind, Spec: c.spec}, now); got != c.want {
			t.Errorf("%s %s = %d, want %d", c.kind, c.spec, got, c.want)
		}
	}
}

// What the note tells the agent, and what the create carries, for a post to a thread and for the
// member's own chat.
func TestTeamsRunNote(t *testing.T) {
	n := teamsRunNote(store.TeamsPermission{TeamID: "team", ChannelID: "19:c@thread.tacv2", RootID: "17", ChannelName: "General", PostsPerRun: 2, RunSeconds: 600})
	if !strings.Contains(n, "message 17") || strings.Contains(n, "post_message") || strings.Contains(n, "General") {
		t.Errorf("note = %s", n)
	}
	self := store.TeamsPermission{TeamID: store.TeamsSelfTeam, ChannelID: store.TeamsSelfChannel, PostsPerRun: 2, RunSeconds: 600}
	if n := teamsRunNote(self); !strings.Contains(n, "send_to_self") || strings.Contains(n, "post_message") {
		t.Errorf("note = %s", n)
	}
	var body map[string]any
	if _ = json.Unmarshal(buildInjectBodyFor(store.Schedule{}, time.Now(), "note", self.Self()), &body); body["teams_run"] != true || body["teams_self"] != true {
		t.Errorf("create = %v", body)
	}
}
