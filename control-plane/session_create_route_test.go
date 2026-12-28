package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// POST /api/sessions refuses an explicit route selection the snapshot cannot prove valid before
// the Agent is asked (ADR 0128 decision 12), and passes a create with no selection untouched. The
// cases are selections no harness declares for the kind they name.
func TestSessionCreateRefusesRouteSelection(t *testing.T) {
	t.Parallel()
	f := newHandoffLife(t)
	rc := f.recipientWorkspace()
	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"known route, kind declares none": {map[string]any{"kind": "codex", "route": map[string]any{"route": "openai-api"}}, "route_unsupported"},
		"claude, route not on its list":   {map[string]any{"kind": "claude", "route": map[string]any{"route": "vertex"}}, "route_unsupported"},
		"no kind means claude":            {map[string]any{"route": map[string]any{"route": "vertex", "connection": "c1"}}, "route_unsupported"},
		"claude route on another kind":    {map[string]any{"kind": "codex", "route": map[string]any{"route": "anthropic-api"}}, "route_unsupported"},
		"unknown route":                   {map[string]any{"kind": "claude", "route": map[string]any{"route": "nope"}}, "bad_route"},
		"empty selection":                 {map[string]any{"kind": "claude", "route": map[string]any{}}, "bad_route"},
		"connection only":                 {map[string]any{"kind": "claude", "route": map[string]any{"connection": "c1"}}, "bad_route"},
		"not an object":                   {map[string]any{"kind": "claude", "route": "anthropic-api"}, "bad_route"},
	} {
		tc.body["dir"] = "/repos/app"
		rec := rc.create(t, tc.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body.String(), tc.code)
		}
	}
	if len(rc.bodies) != 0 {
		t.Fatalf("a refused route reached the Agent: %v", rc.bodies)
	}
	// The invariant: no selection, or a null one, is forwarded exactly as before. A selection the
	// snapshot accepts (claude on anthropic-api) is forwarded too, for the Agent's live checks.
	for _, body := range []map[string]any{
		{"kind": "claude", "dir": "/repos/app"},
		{"kind": "codex", "dir": "/repos/app", "route": nil},
		{"kind": "claude", "dir": "/repos/app", "route": map[string]any{"route": "anthropic-api"}},
	} {
		if rec := rc.create(t, body); rec.Code != http.StatusCreated {
			t.Errorf("%v: %d %s, want the create forwarded", body, rec.Code, rec.Body.String())
		}
	}
	if len(rc.bodies) != 3 {
		t.Errorf("Agent saw %d creates, want 3", len(rc.bodies))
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
		rec := doJSON(api.create, mv, "POST", b, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "route") {
			t.Errorf("create %s -> %d %s, want 400 naming the route", name, rec.Code, rec.Body.String())
		}
	}
	// No selection: created, and read back with no route key.
	rec := doJSON(api.create, mv, "POST", `{`+base+`}`, "")
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("create without a route -> %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"route`) {
		t.Errorf("a schedule with no selection reads back with one: %s", rec.Body.String())
	}
	var dto scheduleDTO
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
			_, _, err := (&wakeFirer{cp: scheduleCPOn(nil)}).fire(t.Context(), store.Schedule{ID: "s", SessionMode: mode, AgentKind: kind,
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
	rec := doJSON(api.create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"x"}`, "")
	var dto scheduleDTO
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

// A provided route the deployment does not serve (its switch is off) is refused on POST
// /api/sessions and at a schedule's fire before the Workspace is touched (ADR 0129 D3); the
// gateway's own reasons are TestProvidedRouteCreateRefusal's.
func TestCreatePathsRefuseAnUnservedProvidedRoute(t *testing.T) {
	// Serial: it swaps the process-wide route gateway, which a parallel test could observe.
	prev := activeProvidedRouteGateway.Load()
	activeProvidedRouteGateway.Store(nil)
	t.Cleanup(func() { activeProvidedRouteGateway.Store(prev) })
	f := newHandoffLife(t)
	rc := f.recipientWorkspace()
	rec := rc.create(t, map[string]any{"kind": "claude", "dir": "/repos/app", "route": map[string]any{"route": "bedrock-deployment"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"route_connection_unavailable"`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if len(rc.bodies) != 0 {
		t.Fatalf("the refused create reached the Agent: %v", rc.bodies)
	}
	for _, mode := range []string{"new", "reuse"} {
		// Without a store the first store call would panic: the refusal has to come first.
		_, _, err := (&wakeFirer{cp: scheduleCPOn(nil)}).fire(t.Context(), store.Schedule{ID: "s", SessionMode: mode, AgentKind: "claude",
			Route: "bedrock-deployment"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "route_connection_unavailable") {
			t.Errorf("fire %s = %v", mode, err)
		}
	}
}
