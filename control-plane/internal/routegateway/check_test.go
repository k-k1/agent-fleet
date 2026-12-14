package routegateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/providedroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/routeprice"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The pre-wake check answers what a call would: each reason a call is refused is a refusal here,
// and a usable route comes with the binding a selection is stored with and what is left.
func TestUsable(t *testing.T) {
	e := newPREnv(t)
	ctx := context.Background()
	src := e.source()
	u, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment)
	if ref != nil || u.Binding != src.Binding() || u.Region != "us-east-1" || u.RemainingMicro != 100_000_000 ||
		u.Reset != "2026-12-01T00:00:00Z" || len(u.Models) != 1 {
		t.Fatalf("usable = %+v %v", u, ref)
	}
	code := func() string {
		t.Helper()
		_, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment)
		if ref == nil {
			return ""
		}
		return ref.Code
	}
	// Spend shrinks what is left; the tighter level wins.
	adm, err := e.st.AdmitProvidedRouteCall(ctx, store.ProvidedRouteCall{CallID: "c1", MembershipID: e.mid, TenantID: e.tenant.ID,
		Source: providedroutes.SourceDeployment, Binding: src.Binding(), Model: prTestModel, API: providedroutes.OpInvoke,
		PriceVersion: routeprice.Version(), ReservedMicro: 30_000_000, AdmittedAt: e.clock().Format(time.RFC3339Nano), CPInstance: "cp1"},
		store.ProvidedRouteLimits{MemberBudgetMicro: 100_000_000})
	if err != nil || !adm.Admitted {
		t.Fatalf("admit: %+v %v", adm, err)
	}
	if u, _ := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment); u.RemainingMicro != 70_000_000 {
		t.Fatalf("remaining after a reservation = %d", u.RemainingMicro)
	}
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(40_000_000)}); err != nil {
		t.Fatal(err)
	}
	if u, _ := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment); u.RemainingMicro != 10_000_000 {
		t.Fatalf("remaining under the tenant ceiling = %d", u.RemainingMicro)
	}
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(30_000_000)}); err != nil {
		t.Fatal(err)
	}
	_, ref = e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment)
	if ref == nil || ref.Code != "route_budget_exhausted" || ref.Status != http.StatusServiceUnavailable ||
		!strings.Contains(ref.Message, "the tenant's monthly ceiling") || !strings.Contains(ref.Message, "spend limit") {
		t.Fatalf("ceiling used up: %+v", ref)
	}
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(100_000_000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: ptrI64(30_000_000)}); err != nil {
		t.Fatal(err)
	}
	if _, ref = e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment); ref == nil || !strings.Contains(ref.Message, "your monthly budget") {
		t.Fatalf("member budget used up: %+v", ref)
	}
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: ptrI64(0)}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "route_budget_exhausted" {
		t.Fatalf("budget zero: %q", c)
	}
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "" {
		t.Fatalf("back on the default: %q", c)
	}
	if _, err := e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MembersOnly: true, MemberDefaultMicro: 100_000_000}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "route_member_not_granted" {
		t.Fatalf("members only, not granted: %q", c)
	}
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, Granted: true}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "" {
		t.Fatalf("members only, granted: %q", c)
	}
	e.register(prTestRole, "us-east-1", false, prTestModel)
	if c := code(); c != "route_source_inactive" {
		t.Fatalf("inactive source: %q", c)
	}
	e.register(prTestRole, "us-east-1", true, prTestModel)
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "route_not_granted" {
		t.Fatalf("grant off: %q", c)
	}
	if _, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteTenant); ref == nil || ref.Code != "route_unsupported" {
		t.Fatalf("tenant route: %+v", ref)
	}
	if _, ref := e.g.Usable(ctx, "no-such-membership", providedroutes.RouteDeployment); ref == nil || ref.Code != "route_membership_inactive" {
		t.Fatalf("unknown membership: %+v", ref)
	}
}

// The launch dialog's facts: each priced model's smallest reservation, and the reset time only
// when this month's spend is what refused. A zero budget, money held by running calls and any
// other refusal carry no reset time, so they are never shown as used up.
func TestUsableDisplayFacts(t *testing.T) {
	e := newPREnv(t)
	ctx := context.Background()
	src := e.source()
	m, _ := routeprice.Lookup(prTestModel)
	minimum, err := m.UpperBoundMicroUSD(1)
	if err != nil {
		t.Fatal(err)
	}
	u, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment)
	if ref != nil || len(u.Reservations) != 1 || u.Reservations[0].Model != prTestModel || u.Reservations[0].MinMicro != minimum {
		t.Fatalf("usable = %+v %v", u, ref)
	}
	usedUp := func() (string, string) {
		t.Helper()
		_, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment)
		if ref == nil {
			t.Fatal("no refusal")
		}
		return ref.Code, ref.UsedUpUntil
	}
	budget := func(micro int64) {
		t.Helper()
		if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: &micro}); err != nil {
			t.Fatal(err)
		}
	}
	budget(0)
	if c, until := usedUp(); c != "route_budget_exhausted" || until != "" {
		t.Fatalf("zero budget: %q %q", c, until)
	}
	budget(60_000_000)
	adm, err := e.st.AdmitProvidedRouteCall(ctx, store.ProvidedRouteCall{CallID: "c1", MembershipID: e.mid, TenantID: e.tenant.ID,
		Source: providedroutes.SourceDeployment, Binding: src.Binding(), Model: prTestModel, API: providedroutes.OpInvoke,
		PriceVersion: routeprice.Version(), ReservedMicro: 60_000_000, AdmittedAt: e.clock().Format(time.RFC3339Nano), CPInstance: "cp1"},
		store.ProvidedRouteLimits{MemberBudgetMicro: 60_000_000})
	if err != nil || !adm.Admitted {
		t.Fatalf("admit: %+v %v", adm, err)
	}
	if c, until := usedUp(); c != "route_budget_exhausted" || until != "" {
		t.Fatalf("held by a running call: %q %q", c, until)
	}
	if _, err := e.st.SettleProvidedRouteCall(ctx, "c1", 60_000_000); err != nil {
		t.Fatal(err)
	}
	if c, until := usedUp(); c != "route_budget_exhausted" || until != "2026-12-01T00:00:00Z" {
		t.Fatalf("member budget spent: %q %q", c, until)
	}
	budget(100_000_000)
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(60_000_000)}); err != nil {
		t.Fatal(err)
	}
	if c, until := usedUp(); c != "route_budget_exhausted" || until != "2026-12-01T00:00:00Z" {
		t.Fatalf("tenant ceiling spent: %q %q", c, until)
	}

	// The level that refuses is not always the level whose spend ran out: another member's running
	// call puts the lowered ceiling under water while this member's own budget is what is spent.
	budget(60_000_000)
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(200_000_000)}); err != nil {
		t.Fatal(err)
	}
	adm, err = e.st.AdmitProvidedRouteCall(ctx, store.ProvidedRouteCall{CallID: "c2", MembershipID: "other", TenantID: e.tenant.ID,
		Source: providedroutes.SourceDeployment, Binding: src.Binding(), Model: prTestModel, API: providedroutes.OpInvoke,
		PriceVersion: routeprice.Version(), ReservedMicro: 70_000_000, AdmittedAt: e.clock().Format(time.RFC3339Nano), CPInstance: "cp1"},
		store.ProvidedRouteLimits{MemberBudgetMicro: 200_000_000})
	if err != nil || !adm.Admitted {
		t.Fatalf("admit other: %+v %v", adm, err)
	}
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(100_000_000)}); err != nil {
		t.Fatal(err)
	}
	if _, ref := e.g.Usable(ctx, e.mid, providedroutes.RouteDeployment); ref == nil ||
		!strings.Contains(ref.Message, "the tenant's monthly ceiling") || ref.UsedUpUntil != "2026-12-01T00:00:00Z" {
		t.Fatalf("member spent, ceiling held by running calls: %+v", ref)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/route/check", e.g.Check)
	req, _ := http.NewRequest(http.MethodPost, "/internal/route/check", strings.NewReader(`{"route":"bedrock-deployment"}`))
	req.Header.Set("Authorization", "Bearer "+MintIssueToken(e.signKey, e.mid))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"used_up_until":"2026-12-01T00:00:00Z"`) {
		t.Fatalf("wire: %d %s", w.Code, w.Body.String())
	}
}

// POST /internal/route/check takes the issuing token and keeps the refusal's own status.
func TestCheckEndpoint(t *testing.T) {
	e := newPREnv(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/route/check", e.g.Check)
	check := func(auth, body string) (int, []byte) {
		req, _ := http.NewRequest(http.MethodPost, "/internal/route/check", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code, w.Body.Bytes()
	}
	issuer := MintIssueToken(e.signKey, e.mid)
	code, body := check(issuer, `{"route":"bedrock-deployment"}`)
	var u UsableRoute
	if code != 200 || json.Unmarshal(body, &u) != nil || u.Binding != e.source().Binding() {
		t.Fatalf("check: %d %s", code, body)
	}
	if code, _ := check(e.token(u.Binding, TokenTTL), `{"route":"bedrock-deployment"}`); code != http.StatusUnauthorized {
		t.Fatalf("a route token checked: %d", code)
	}
	for _, b := range []string{`{"route":"bedrock-deployment"} {}`, `{"route":"bedrock-deployment","binding":"x"}`, `[`} {
		if code, body := check(issuer, b); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", b, code, body)
		}
	}
	if _, err := e.g.SetGrant(context.Background(), e.tenant.ID, GrantInput{}); err != nil {
		t.Fatal(err)
	}
	if code, body := check(issuer, `{"route":"bedrock-deployment"}`); code != http.StatusForbidden || !strings.Contains(string(body), "route_not_granted") {
		t.Fatalf("grant off: %d %s", code, body)
	}
}

// Grant and budget inputs the CP refuses before the store sees them, typed so the API answers 400.
func TestAdminInputs(t *testing.T) {
	e := newPREnv(t)
	ctx := context.Background()
	var invalid *InvalidInputError
	errOf := func(_ []string, err error) error { return err }
	for _, err := range []error{
		errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true})),
		errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(0)})),
		errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{CeilingMicro: ptrI64(-1)})),
		errOf(e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MemberDefaultMicro: -1})),
		errOf(e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: ptrI64(-1)})),
	} {
		if !errors.As(err, &invalid) {
			t.Errorf("%v, want an InvalidInputError", err)
		}
	}
	grant, err := e.st.GetProvidedRouteGrant(ctx, e.tenant.ID, providedroutes.SourceDeployment)
	if err != nil || !grant.Granted || *grant.CeilingMicro != 100_000_000 {
		t.Fatalf("a refused input changed the grant: %+v %v", grant, err)
	}
	// Off without a ceiling is a valid state: nothing is granted.
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{}); err != nil {
		t.Fatal(err)
	}
	v, err := e.g.View(ctx, e.tenant.ID, []store.MemberInfo{{MembershipID: e.mid, UserKey: "key-m", Email: "m@x"}})
	if err != nil || v.Granted || v.CeilingMicro != nil || v.MemberDefaultMicro != 100_000_000 || len(v.Members) != 1 ||
		v.Members[0].EffectiveMicro != 100_000_000 || v.Month != "2026-11" {
		t.Fatalf("view = %+v %v", v, err)
	}
}

// A budget or ceiling above zero that is below the smallest one-call reservation of every model
// on the source's list can never admit a call (#3683): it is refused at save with the amount to
// set, zero stays legal, and the view shows each model's reservation to size budgets by.
func TestBudgetFloor(t *testing.T) {
	e := newPREnv(t)
	ctx := context.Background()
	m, _ := routeprice.Lookup(prTestModel)
	floor, err := m.UpperBoundMicroUSD(1)
	if err != nil {
		t.Fatal(err)
	}
	high, _ := m.UpperBoundMicroUSD(m.MaxOutput)
	below := floor - 1
	var invalid *InvalidInputError
	errOf := func(_ []string, err error) error { return err }
	for name, err := range map[string]error{
		"policy":  errOf(e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MemberDefaultMicro: below})),
		"member":  errOf(e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: &below})),
		"ceiling": errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: &below})),
	} {
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), usd(floor)) || !strings.Contains(err.Error(), prTestModel) {
			t.Errorf("%s below the floor: %v", name, err)
		}
		if usd(below) == usd(floor) && !strings.Contains(err.Error(), fmt.Sprintf("$%.6f", float64(below)/1e6)) {
			t.Errorf("%s: both amounts round to %s and the message does not tell them apart: %v", name, usd(floor), err)
		}
	}
	zero := int64(0)
	for name, err := range map[string]error{
		"policy at the floor": errOf(e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MemberDefaultMicro: floor})),
		"policy zero":         errOf(e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{})),
		"member zero":         errOf(e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: &zero})),
		"member default":      errOf(e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid})),
		"ceiling off":         errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{})),
		"ceiling at floor":    errOf(e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: &floor})),
	} {
		if err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	// Between the floor and a full-output call: saved, with a warning naming both amounts.
	warn, err := e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MemberDefaultMicro: floor})
	if err != nil || len(warn) != 1 || !strings.Contains(warn[0], usd(floor)) || !strings.Contains(warn[0], usd(high)) {
		t.Fatalf("at the floor: %q %v", warn, err)
	}
	if warn, err := e.g.SetPolicy(ctx, e.tenant.ID, PolicyInput{MemberDefaultMicro: high}); err != nil || len(warn) != 0 {
		t.Fatalf("a full-output call fits: %q %v", warn, err)
	}
	v, err := e.g.View(ctx, e.tenant.ID, nil)
	if err != nil || v.FloorMicro != floor || len(v.Reservations) != 1 || v.Reservations[0] != (ModelReservation{prTestModel, floor, high}) {
		t.Fatalf("view = %+v %v", v, err)
	}
	// Off, the ceiling is inert: an old ceiling below the floor saves with the grant off.
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{CeilingMicro: &below}); err != nil {
		t.Fatalf("grant off with a ceiling below the floor: %v", err)
	}
	if _, err := e.g.SetGrant(ctx, e.tenant.ID, GrantInput{Granted: true, CeilingMicro: ptrI64(100_000_000)}); err != nil {
		t.Fatal(err)
	}
	// A budget saved before the floor rose, nothing spent: the refusal says the budget is too
	// small, not used up, and keeps the words the claude adapter reads.
	if err := e.st.SetProvidedRouteMember(ctx, e.tenant.ID, e.mid, providedroutes.SourceDeployment, false, &below); err != nil {
		t.Fatal(err)
	}
	resp, body := e.call(e.token(e.source().Binding(), TokenTTL), streamPath(prTestModel), prStreamBody, nil)
	if msg := string(body); resp.StatusCode != 503 || !strings.Contains(msg, "too small for the next call") || !strings.Contains(msg, "spend limit") ||
		strings.Contains(msg, "you have hit") || !strings.Contains(msg, "the next call could cost up to") {
		t.Fatalf("stale budget, nothing used: %d %s", resp.StatusCode, body)
	}
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid}); err != nil {
		t.Fatal(err)
	}
	// The cheapest model sets the floor; with no source there is nothing to hold a budget to.
	e.register(prTestRole, "us-east-1", true, prTestModel, prTestModel2)
	m2, _ := routeprice.Lookup(prTestModel2)
	low2, _ := m2.UpperBoundMicroUSD(1)
	if v, _ := e.g.View(ctx, e.tenant.ID, nil); v.FloorMicro != min(floor, low2) || len(v.Reservations) != 2 {
		t.Fatalf("two models: %+v", v)
	}
	if err := e.st.DeleteProvidedRouteSource(ctx, e.source().ID); err != nil {
		t.Fatal(err)
	}
	one := int64(1)
	if _, err := e.g.SetMember(ctx, e.tenant.ID, MemberInput{MembershipID: e.mid, BudgetMicro: &one}); err != nil {
		t.Fatalf("no source registered: %v", err)
	}
}

// A message that compares two amounts must tell them apart even when both round to the same
// cents (#3683): 440005 and 440006 micro-USD are both $0.44.
func TestUsdNear(t *testing.T) {
	if got := usdNear(440005, 440006); got != "$0.440005" {
		t.Errorf("colliding: %q", got)
	}
	if got := usdNear(440006, 440005); got != "$0.440006" {
		t.Errorf("colliding: %q", got)
	}
	if got := usdNear(500000, 500000); got != "$0.50" {
		t.Errorf("equal: %q", got)
	}
	if got := usdNear(500000, 440006); got != "$0.50" {
		t.Errorf("distinct: %q", got)
	}
}
