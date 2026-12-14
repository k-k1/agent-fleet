package routegw

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

// The launch dialog's facts from the check answer: the minimums travel with the allowance, and a
// used-up budget is told apart from every other refusal without offering the route.
func TestProvidedDisplayFacts(t *testing.T) {
	e, cp := newProvEnv(t)
	cp.mu.Lock()
	cp.usable.Reservations = []CPReservation{{Model: provModel, MinMicro: 6_600_000}}
	cp.mu.Unlock()
	a, ok := e.g.Allowance(RouteBedrockDeployment)
	if !ok || !slices.Equal(a.Minimums, []agents.ModelMinimum{{Model: provModel, MinMicro: 6_600_000}}) {
		t.Fatalf("allowance = %+v %v", a, ok)
	}
	if _, ok := e.g.UsedUp(RouteBedrockDeployment); ok {
		t.Fatal("a usable route is used up")
	}

	cp.mu.Lock()
	cp.checkRef = &refusal{http.StatusServiceUnavailable, "route_budget_exhausted", "you have hit your monthly budget"}
	cp.usable = CPUsable{UsedUpUntil: "2027-01-01T00:00:00Z"}
	cp.mu.Unlock()
	e.advance(checkFresh)
	if until, ok := e.g.UsedUp(RouteBedrockDeployment); !ok || until != "2027-01-01T00:00:00Z" {
		t.Fatalf("used up = %q %v", until, ok)
	}
	// Explaining it opens nothing.
	if e.g.Offered(RouteBedrockDeployment) || e.g.Holds(RouteBedrockDeployment) {
		t.Fatal("a used-up route is offered")
	}
	if _, ok := e.g.Allowance(RouteBedrockDeployment); ok {
		t.Fatal("a used-up route has an allowance")
	}
	sel := routes.Selection{Route: RouteBedrockDeployment, Connection: provBinding}
	if ref := e.g.CheckRoute(t.Context(), sel, provModel); ref == nil || ref.Code != "route_budget_exhausted" {
		t.Fatalf("check = %+v", ref)
	}

	// Any other refusal (an older Control Plane's exhaustion included) carries no reset time.
	cp.mu.Lock()
	cp.usable = CPUsable{}
	cp.mu.Unlock()
	e.advance(checkFresh)
	if _, ok := e.g.UsedUp(RouteBedrockDeployment); ok {
		t.Fatal("a refusal with no reset time is shown as used up")
	}
	if _, ok := e.g.UsedUp(RouteBedrock); ok {
		t.Fatal("the member's own route is used up")
	}
}

// What the Control Plane sends is read, on a usable answer and on a refused one; an answer
// without the fields (an older Control Plane) leaves them empty.
func TestCPCheckReadsBudgetFacts(t *testing.T) {
	var status int
	var body string
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_CP_INTERNAL_URL", "")
	t.Setenv("AF_ROUTE_ISSUE_TOKEN", "route-secret")
	check := func(s int, b string) (CPUsable, *refusal) {
		status, body = s, b
		return newCPRoutes().Check(t.Context(), RouteBedrockDeployment)
	}
	u, ref := check(200, `{"remaining_micro":5930000,"reservations":[{"model":"m","min_micro":6600000,"max_output_micro":1}]}`)
	if ref != nil || !slices.Equal(u.Reservations, []CPReservation{{Model: "m", MinMicro: 6_600_000}}) || u.UsedUpUntil != "" {
		t.Fatalf("usable = %+v %v", u, ref)
	}
	u, ref = check(503, `{"code":"route_budget_exhausted","message":"x","used_up_until":"2027-01-01T00:00:00Z"}`)
	if ref == nil || ref.code != "route_budget_exhausted" || u.UsedUpUntil != "2027-01-01T00:00:00Z" {
		t.Fatalf("used up = %+v %+v", u, ref)
	}
	u, ref = check(503, `{"code":"route_budget_exhausted","message":"x"}`)
	if ref == nil || u.UsedUpUntil != "" {
		t.Fatalf("older CP = %+v %+v", u, ref)
	}
}
