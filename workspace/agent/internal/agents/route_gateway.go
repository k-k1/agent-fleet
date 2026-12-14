package agents

import (
	"context"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// RouteGrant is what the AF route gateway (ADR 0128 decision 7, A2) gives one launch: the Unix
// socket to call (empty for a loopback grant), the base URL to put in front of the operation
// paths, the bearer, the region the calls go to, and when the bearer ends unless the gateway
// renews it.
type RouteGrant struct {
	Socket  string
	BaseURL string
	Token   string
	Region  string
	Expires time.Time
}

// RouteGateway is the gateway as a harness adapter sees it. internal/routegw implements it and
// sits above the adapters in the import graph (through awsx and sessionx), so it registers
// itself here when it starts instead of being imported.
type RouteGateway interface {
	// Issue mints the bearer for m's stored selection, after every check a call repeats.
	Issue(m session.Meta) (RouteGrant, *RouteRefusal)
	// IssueLoopback is Issue for a harness that can only speak TCP: the grant has no Socket, its
	// BaseURL is the gateway's loopback port, and the token is served there only.
	IssueLoopback(m session.Meta) (RouteGrant, *RouteRefusal)
	// Bind is the stored form of an accepted selection, bound to the connection's identity.
	Bind(sel RouteSelection) (RouteSelection, *RouteRefusal)
	// CheckRoute is the live half of decision 12 for a selection the gateway serves.
	CheckRoute(ctx context.Context, sel RouteSelection, model string) *RouteRefusal
}

var routeGateway struct {
	mu sync.RWMutex
	g  RouteGateway
}

// SetRouteGateway registers the running gateway; nil when it stops.
func SetRouteGateway(g RouteGateway) {
	routeGateway.mu.Lock()
	routeGateway.g = g
	routeGateway.mu.Unlock()
}

// CurrentRouteGateway is the running gateway, nil when none is: a route that needs it is then
// refused, never run another way.
func CurrentRouteGateway() RouteGateway {
	routeGateway.mu.RLock()
	defer routeGateway.mu.RUnlock()
	return routeGateway.g
}

// RouteTokenRevoker is the gateway's revocation of one token. A harness that holds a token for a
// runtime of its own (a Managed private server) ends it when that runtime fails to start, stops
// or dies, rather than leaving it to the sweep. One token, not the session's: the session may
// already hold a newer one (a replacement, or a switch to Terminal) that must survive.
type RouteTokenRevoker interface {
	RevokeToken(token string)
}

// RevokeRouteToken ends token on the running gateway, if it can.
func RevokeRouteToken(token string) {
	if token == "" {
		return
	}
	if r, ok := CurrentRouteGateway().(RouteTokenRevoker); ok {
		r.RevokeToken(token)
	}
}

// RouteOffering is the gateway's answer to whether a route it serves is offered to the launch
// dialog now: a provided route only while the Control Plane says the member may use it
// (ADR 0129 D3, ADR 0084 decision 8's first place). A gateway without it offers every route.
type RouteOffering interface {
	Offered(route string) bool
}

// ProvidedAllowance is what the launch dialog shows of a provided route the member may use:
// the source's model list (a call naming any other model is refused) and what is left of this
// month's budget, the smaller of the member's and the tenant's, in micro-USD at list price.
type ProvidedAllowance struct {
	Models         []string
	RemainingMicro int64
	// Reset is when the budget month turns over, RFC3339.
	Reset string
	// Minimums are the smallest one-call reservations: a model whose minimum is above
	// RemainingMicro has no call that can be admitted. A model with no entry is not judged.
	Minimums []ModelMinimum
}

// ModelMinimum is one model's smallest one-call reservation, in micro-USD.
type ModelMinimum struct {
	Model    string
	MinMicro int64
}

// RouteUsedUp is an optional capability of the gateway: the reset time of a provided route that
// is refused only because this month's budget is used up.
type RouteUsedUp interface {
	UsedUp(route string) (reset string, ok bool)
}

// GatewayUsedUp asks the current gateway whether route is used up until its reset.
func GatewayUsedUp(route string) (string, bool) {
	u, ok := CurrentRouteGateway().(RouteUsedUp)
	if !ok {
		return "", false
	}
	return u.UsedUp(route)
}

// UsedUpOfferer is an optional capability of a RouteAdapter: the provided routes it would offer
// if their budget allowed, so a used-up one is shown with its reset time instead of vanishing.
// These are never offered or usable: nothing is launched from this list.
type UsedUpOfferer interface {
	BudgetRoutes() []string
}

// RouteAllowance is an optional capability of the gateway: the allowance of a provided route,
// answered from the same check as Offered. False for a route that is not provided or that the
// Control Plane refuses now.
type RouteAllowance interface {
	Allowance(route string) (ProvidedAllowance, bool)
}

// GatewayAllowance asks the current gateway for route's allowance.
func GatewayAllowance(route string) (ProvidedAllowance, bool) {
	a, ok := CurrentRouteGateway().(RouteAllowance)
	if !ok {
		return ProvidedAllowance{}, false
	}
	return a.Allowance(route)
}

// RouteHolding is an optional capability of the gateway: whether the Workspace holds a
// credential the gateway can serve route with now (a marked AWS profile in the last Settings
// list for bedrock, the Control Plane's grant for a provided route), from cached state only. For
// the kind catalog's usable routes (ADR 0138 M0), which an acceptance gate alone does not prove.
type RouteHolding interface {
	Holds(route string) bool
}

// GatewayHolds asks the current gateway whether it holds route; false without a gateway or
// without the capability.
func GatewayHolds(route string) bool {
	h, ok := CurrentRouteGateway().(RouteHolding)
	return ok && h.Holds(route)
}

// RouteLoopback is an optional capability of the gateway: whether its loopback TCP listener is up.
// A harness that can only speak TCP (opencode) is not offered the route without it; a gateway
// without the capability is taken to have one.
type RouteLoopback interface {
	LoopbackReady() bool
}

// GatewayLoopbackReady is false without a gateway, and for a gateway that says it has no loopback
// listener.
func GatewayLoopbackReady() bool {
	gw := CurrentRouteGateway()
	if gw == nil {
		return false
	}
	l, ok := gw.(RouteLoopback)
	return !ok || l.LoopbackReady()
}

// GatewayLacks is true only when the gateway can say what the Workspace holds and says it holds
// nothing for route: a listing made for a route nothing can run on is skipped.
func GatewayLacks(route string) bool {
	h, ok := CurrentRouteGateway().(RouteHolding)
	return ok && !h.Holds(route)
}

// RuntimeRootsFunc names the root processes of a session's runtime that is not a launch pane: a
// Managed harness that runs a private server for one session's route. The gateway serves a route
// token only to a process in its owner's tree (routegw/peer.go), and a Managed session has no pane
// to be that tree.
type RuntimeRootsFunc func(session string) []int

var runtimeRoots struct {
	mu  sync.RWMutex
	fns []RuntimeRootsFunc
}

// RegisterRuntimeRoots adds a source of runtime roots; adapters call it from init.
func RegisterRuntimeRoots(fn RuntimeRootsFunc) {
	runtimeRoots.mu.Lock()
	runtimeRoots.fns = append(runtimeRoots.fns, fn)
	runtimeRoots.mu.Unlock()
}

// RuntimeRoots is every registered source's roots for session, none when no source runs one.
func RuntimeRoots(session string) []int {
	runtimeRoots.mu.RLock()
	fns := runtimeRoots.fns
	runtimeRoots.mu.RUnlock()
	var out []int
	for _, fn := range fns {
		out = append(out, fn(session)...)
	}
	return out
}
