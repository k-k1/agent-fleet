package main

import (
	"slices"
	"testing"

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
