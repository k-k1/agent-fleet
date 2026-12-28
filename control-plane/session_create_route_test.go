package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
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
		_, _, err := schedsrv.NewWakeFirer(scheduleCPOn(nil), 0, 0).Fire(t.Context(), store.Schedule{ID: "s", SessionMode: mode, AgentKind: "claude",
			Route: "bedrock-deployment"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "route_connection_unavailable") {
			t.Errorf("fire %s = %v", mode, err)
		}
	}
}
