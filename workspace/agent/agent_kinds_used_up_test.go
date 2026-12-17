package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// usedUpGateway refuses the deployment's route because its budget is used up (usedUp) or for
// another reason.
type usedUpGateway struct {
	kindsGateway
	usedUp bool
}

func (g usedUpGateway) Offered(route string) bool { return route != routes.RouteBedrockDeployment }

func (g usedUpGateway) UsedUp(route string) (string, bool) {
	return "2027-01-01T00:00:00Z", g.usedUp && route == routes.RouteBedrockDeployment
}

// turningGateway is usedUpGateway whose first offer still says yes: the check the usable routes
// were read from, expired before the offer is asked.
type turningGateway struct {
	usedUpGateway
	asked *atomic.Int32
}

func (g turningGateway) Offered(route string) bool {
	return g.usedUpGateway.Offered(route) || g.asked.Add(1) == 1
}

func (g turningGateway) Holds(string) bool { return true }

func TestKindCatalogNeverCallsAUsedUpRouteUsable(t *testing.T) {
	memberHome(t)
	t.Setenv("AF_CLAUDE_BEDROCK_DEPLOYMENT_ROUTE", "1")
	prevGW := agents.CurrentRouteGateway()
	t.Cleanup(func() { agents.SetRouteGateway(prevGW) })
	var asked atomic.Int32
	agents.SetRouteGateway(turningGateway{usedUpGateway{usedUp: true}, &asked})
	e := liveKinds(t)[session.KindClaude]
	if len(e.ProvidedRoutes) != 1 || !e.ProvidedRoutes[0].Exhausted {
		t.Fatalf("control: not listed as used up: %+v", e.ProvidedRoutes)
	}
	if e.UsableRoutes == nil || slices.Contains(*e.UsableRoutes, routes.RouteBedrockDeployment) {
		t.Fatalf("usable = %v", e.UsableRoutes)
	}
}

// A used-up provided route is listed with its reset time and nowhere else: not among the kind's
// routes or usable routes, not under a policy that forbids it, not for another reason.
func TestKindCatalogListsUsedUpRoute(t *testing.T) {
	memberHome(t)
	t.Setenv("AF_CLAUDE_BEDROCK_DEPLOYMENT_ROUTE", "1")
	prevGW := agents.CurrentRouteGateway()
	t.Cleanup(func() { agents.SetRouteGateway(prevGW) })
	claude := func() kindEntryWire { return liveKinds(t)[session.KindClaude] }

	agents.SetRouteGateway(usedUpGateway{usedUp: true})
	e := claude()
	if len(e.ProvidedRoutes) != 1 || !e.ProvidedRoutes[0].Exhausted || e.ProvidedRoutes[0].Route != routes.RouteBedrockDeployment ||
		e.ProvidedRoutes[0].Reset != "2027-01-01T00:00:00Z" || e.ProvidedRoutes[0].RemainingMicro != 0 {
		t.Fatalf("providedRoutes = %+v", e.ProvidedRoutes)
	}
	if slices.Contains(e.Routes, routes.RouteBedrockDeployment) || e.UsableRoutes != nil && slices.Contains(*e.UsableRoutes, routes.RouteBedrockDeployment) {
		t.Fatalf("a used-up route is selectable: routes %v usable %v", e.Routes, e.UsableRoutes)
	}

	agents.SetRouteGateway(usedUpGateway{})
	if e = claude(); len(e.ProvidedRoutes) != 0 {
		t.Fatalf("refused for another reason: %+v", e.ProvidedRoutes)
	}

	agents.SetRouteGateway(usedUpGateway{usedUp: true})
	useHidingPolicy(t, routepolicy.Policy{Revision: 2, Restricted: true, Allowed: []string{routes.RouteAnthropicAPI}})
	if e = claude(); len(e.ProvidedRoutes) != 0 {
		t.Fatalf("forbidden by the policy: %+v", e.ProvidedRoutes)
	}
}

// slowClaude is claude's route surface with a credential probe that outlasts the catalog's budget.
type slowClaude struct{ stubResolver }

func (slowClaude) Routes() []string {
	return []string{routes.RouteBedrockDeployment, routes.RouteAnthropicSubscription}
}
func (slowClaude) OfferedRoutes() []string { return []string{routes.RouteAnthropicSubscription} }
func (slowClaude) FixedRoutes() []string   { return []string{routes.RouteAnthropicSubscription} }
func (slowClaude) BudgetRoutes() []string  { return []string{routes.RouteBedrockDeployment} }
func (slowClaude) ApplyRoute(session.Meta, agents.RouteSelection) (agents.RoutePlan, error) {
	return agents.RoutePlan{}, nil
}
func (slowClaude) ResolveRoute(session.Meta, agents.TurnInfo) agents.ResolvedRoute {
	return agents.ResolvedRoute{}
}

// A login to report without running the CLI's own status check.
func (slowClaude) ConnectionStatus(agents.StatusInputs) map[string]any {
	return map[string]any{"connected": true}
}

// A member allowed only the deployment's route keeps the harness once its budget is used up, with
// the reset time and nothing to launch on.
func TestKindCatalogKeepsAProvidedOnlyKindWhileUsedUp(t *testing.T) {
	memberHome(t)
	t.Setenv("AF_CLAUDE_BEDROCK_DEPLOYMENT_ROUTE", "1")
	prevGW := agents.CurrentRouteGateway()
	t.Cleanup(func() { agents.SetRouteGateway(prevGW) })
	agents.SetRouteGateway(usedUpGateway{usedUp: true})
	useHidingPolicy(t, routepolicy.Policy{Revision: 2, Restricted: true, Allowed: []string{routes.RouteBedrockDeployment}})

	listed := func(t *testing.T) {
		t.Helper()
		e, ok := liveKinds(t)[session.KindClaude]
		if !ok {
			t.Fatal("claude is not listed")
		}
		if len(e.Routes) != 0 || len(e.FixedRoutes) != 0 {
			t.Errorf("selectable: routes %v fixed %v", e.Routes, e.FixedRoutes)
		}
		if e.UsableRoutes == nil || len(*e.UsableRoutes) != 0 {
			t.Errorf("usable = %v, want an empty list", e.UsableRoutes)
		}
		if len(e.ProvidedRoutes) != 1 || !e.ProvidedRoutes[0].Exhausted || e.ProvidedRoutes[0].Route != routes.RouteBedrockDeployment {
			t.Errorf("providedRoutes = %+v", e.ProvidedRoutes)
		}
	}
	listed(t)
	if a := buildKindCatalog(true).Access; a == nil || a.NoRouteAvailable {
		t.Errorf("access = %+v, want a route available", a)
	}
	// The row is kept to say why, and opens nothing else: no models, no login of a forbidden route.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/agents/claude/models", nil)
	req.SetPathValue("kind", session.KindClaude)
	handleAgentModels(rec, req)
	var menu struct {
		Models []agents.ModelChoice `json:"models"`
		Reason string               `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &menu); err != nil || len(menu.Models) != 0 || menu.Reason != "route_policy" {
		t.Errorf("models = %s (%v)", rec.Body.String(), err)
	}
	t.Run("connections", func(t *testing.T) {
		t.Cleanup(agentreg.SwapForTest(session.KindClaude, slowClaude{stubResolver{Agent: agentreg.Of(session.KindClaude)}}))
		claudeEntry := func(allowed string) any {
			useHidingPolicy(t, routepolicy.Policy{Revision: 2, Restricted: true, Allowed: []string{allowed}})
			rec := httptest.NewRecorder()
			handleConnectionsGet(rec, httptest.NewRequest(http.MethodGet, "/connections", nil))
			var conns map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &conns); err != nil {
				t.Fatalf("connections = %s (%v)", rec.Body.String(), err)
			}
			return conns[session.KindClaude]
		}
		if claudeEntry(routes.RouteAnthropicSubscription) == nil {
			t.Fatal("control: no claude entry where its login is allowed")
		}
		if e := claudeEntry(routes.RouteBedrockDeployment); e != nil {
			t.Errorf("claude entry = %v, want none", e)
		}
	})

	// A probe that misses the budget would leave "unknown", which a caller may offer.
	t.Run("probe over budget", func(t *testing.T) {
		old := usableRoutesBudget
		usableRoutesBudget = 20 * time.Millisecond
		t.Cleanup(func() { usableRoutesBudget = old })
		s := slowClaude{stubResolver{Agent: agentreg.Of(session.KindClaude), delay: 300 * time.Millisecond}}
		t.Cleanup(agentreg.SwapForTest(session.KindClaude, s))
		listed(t)
	})

	// Refused for any other reason, the route leaves nothing to name: hidden, as the policy says.
	agents.SetRouteGateway(usedUpGateway{})
	if e, ok := liveKinds(t)[session.KindClaude]; ok {
		t.Errorf("listed with nothing allowed: %+v", e)
	}
}
