package main

import (
	"slices"
	"sync/atomic"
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
