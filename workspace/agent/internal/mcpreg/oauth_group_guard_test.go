package mcpreg

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func wantGroupChanged(t *testing.T, err error) {
	t.Helper()
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Status != http.StatusConflict || oe.Code != OAuthErrGroupChanged {
		t.Fatalf("err = %v, want 409 %s", err, OAuthErrGroupChanged)
	}
}

// twoOfAGroup distributes two servers of one tenant client and returns the digest the status
// shows for the first.
func twoOfAGroup(t *testing.T, f *asFake) string {
	t.Helper()
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
	g := statusOf(t, "t-a").GrantGroup
	if g == "" {
		t.Fatal("the group has no digest")
	}
	return g
}

// A start that carries the digest the Console saw is refused when the server is in another group
// by then, and goes through when it is not or when no digest was sent.
func TestStartChecksTheGroupTheConsoleSaw(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	seen := twoOfAGroup(t, f)

	_, err := StartOAuth(context.Background(), "t-a", startReq(func(r *StartRequest) { r.GrantGroup = "0123456789abcdef0123456789abcdef" }))
	wantGroupChanged(t, err)
	// A digest from before an Agent restart is another key's: never a silent pass.
	old := statusGroupKey
	statusGroupKey = []byte("another process")
	t.Cleanup(func() { statusGroupKey = old })
	_, err = StartOAuth(context.Background(), "t-a", startReq(func(r *StartRequest) { r.GrantGroup = seen }))
	wantGroupChanged(t, err)
	statusGroupKey = old

	mustStart(t, "t-a", startReq(func(r *StartRequest) { r.GrantGroup = seen }))
	mustStart(t, "t-a", startReq(nil)) // no digest: today's behaviour
}

// The tenant moves the server to another client while discovery is out: the status the Console
// read no longer holds when the plan is made.
func TestStartRefusesAGroupChangedDuringDiscovery(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	seen := twoOfAGroup(t, f)
	other := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
	startDiscovered = func() {
		distributeSet(t, grantSetDef("t-a", f.url("/mcp"), other, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), other, "s:b"))
	}
	t.Cleanup(func() { startDiscovered = nil })
	_, err := StartOAuth(context.Background(), "t-a", startReq(func(r *StartRequest) { r.GrantGroup = seen }))
	wantGroupChanged(t, err)
}

func wantConflictCode(t *testing.T, err error, code string) {
	t.Helper()
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Status != http.StatusConflict || oe.Code != code {
		t.Fatalf("err = %v, want 409 %s", err, code)
	}
}

// A start that would sign this server in alone (a forced registration path, or a group that no
// longer fits) is not the group's sign-in the member asked for. The status group is unchanged, so
// the answer says the group's sign-in is unavailable and a retry with the same digest reads the
// same; the member can confirm a sign-in of this server alone, which is checked against the group
// they saw all the same.
func TestStartRefusesASingleServerFallbackForAGroupRequest(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	seen := twoOfAGroup(t, f)
	forced := func(r *StartRequest) { r.GrantGroup, r.Registration = seen, OAuthRegDCR }
	_, err := StartOAuth(context.Background(), "t-a", startReq(forced))
	wantConflictCode(t, err, OAuthErrSharedUnavailable)
	if statusOf(t, "t-a").GrantGroup != seen {
		t.Fatal("the status group moved; the refusal should not have been about it")
	}
	// Confirmed alone: goes through, and still refuses a digest that is not the server's group.
	mustStart(t, "t-a", startReq(func(r *StartRequest) { forced(r); r.Alone = true }))
	_, err = StartOAuth(context.Background(), "t-a", startReq(func(r *StartRequest) {
		r.GrantGroup, r.Alone = "0123456789abcdef0123456789abcdef", true
	}))
	wantGroupChanged(t, err)
}

// The member confirmed the group's sign-in: if the Control Plane refuses the set at the callback
// (a peer's resource changed), the code is not exchanged for this server alone behind their back.
// A start without a digest keeps the single-server fallback.
func TestCallbackDoesNotFallBackToASingleServerForAGuardedStart(t *testing.T) {
	for _, guarded := range []bool{true, false} {
		resetOAuthState(t)
		f := newASFake(t, nil)
		cp := newCPFake(t)
		c := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp", Confidential: true}
		distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
		seen := statusOf(t, "t-a").GrantGroup
		req := startReq(func(r *StartRequest) {
			if guarded {
				r.GrantGroup = seen
			}
		})
		mustStart(t, "t-a", req)
		cp.reply = func(n int, form url.Values) (int, string) {
			if len(form["resource"]) > 1 {
				return 400, `{"error":"unknown_resource"}`
			}
			return 200, `{"access_token":"cp-at","token_type":"Bearer","expires_in":3600,"refresh_token":"cp-rt"}`
		}
		_, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		if guarded {
			wantGroupChanged(t, err)
			if grantCount(t) != 0 || len(cp.forms) != 1 {
				t.Fatalf("a guarded sign-in fell back: %d grants, %d exchanges", grantCount(t), len(cp.forms))
			}
		} else if err != nil || grantCount(t) != 1 || len(cp.forms) != 2 {
			t.Fatalf("unguarded fallback: %v, %d grants, %d exchanges", err, grantCount(t), len(cp.forms))
		}
	}
}

// Between the check and the locks another tab finishes a sign-in of this server's own, or a tenant
// fetch moves it to another client: the disconnect then removes nothing, least of all a grant
// the member did not see.
func TestDisconnectRechecksTheGroupUnderTheLocks(t *testing.T) {
	for _, scenario := range []string{"own sign-in completes", "tenant moves the server"} {
		t.Run(scenario, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			c := publicClient(f)
			seen := twoOfAGroup(t, f)
			signInVia(t, f, "t-a")
			disconnectSelected = func() {
				disconnectSelected = nil
				if scenario == "own sign-in completes" {
					req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
					mustStart(t, "t-a", req)
					if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
						t.Fatal(err)
					}
					return
				}
				other := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
				distributeSet(t, grantSetDef("t-a", f.url("/mcp"), other, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
			}
			t.Cleanup(func() { disconnectSelected = nil })
			before := grantCount(t)
			res, err := DisconnectOAuthIn(context.Background(), "t-a", seen)
			wantGroupChanged(t, err)
			if res.HadGrant || grantCount(t) < before {
				t.Fatalf("grants went from %d to %d, result %+v", before, grantCount(t), res)
			}
		})
	}
}

func TestDisconnectChecksTheGroupTheConsoleSaw(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	seen := twoOfAGroup(t, f)
	signInVia(t, f, "t-a")
	if grantCount(t) != 1 {
		t.Fatalf("%d grants, want 1", grantCount(t))
	}
	_, err := DisconnectOAuthIn(context.Background(), "t-a", "0123456789abcdef0123456789abcdef")
	wantGroupChanged(t, err)
	if grantCount(t) != 1 {
		t.Fatal("a refused disconnect removed the grant")
	}
	old := statusGroupKey
	statusGroupKey = []byte("another process")
	t.Cleanup(func() { statusGroupKey = old })
	_, err = DisconnectOAuthIn(context.Background(), "t-a", seen)
	wantGroupChanged(t, err)
	statusGroupKey = old
	if res, err := DisconnectOAuthIn(context.Background(), "t-a", seen); err != nil || !res.HadGrant {
		t.Fatalf("matching digest: %+v, %v", res, err)
	}
	if grantCount(t) != 0 {
		t.Fatal("the grant is still stored")
	}
}

func TestDisconnectWithoutADigestKeepsTodaysBehaviour(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	twoOfAGroup(t, f)
	signInVia(t, f, "t-a")
	if res, err := DisconnectOAuth(context.Background(), "t-a"); err != nil || !res.HadGrant {
		t.Fatalf("%+v, %v", res, err)
	}
}

// A guarded disconnect of the group ends the group's sign-ins only: a sign-in of this server's own
// that the member confirmed in another tab survives it and can complete, while the group's pending
// one (started from another member) is gone. Without a digest the server's sign-ins end as before.
func TestGuardedDisconnectEndsOnlyTheGroupsSignIns(t *testing.T) {
	for _, guarded := range []bool{true, false} {
		resetOAuthState(t)
		f := newASFake(t, nil)
		seen := twoOfAGroup(t, f)
		signInVia(t, f, "t-a")
		alone := startReq(func(r *StartRequest) { r.GrantGroup, r.Alone = seen, true })
		mustStart(t, "t-a", alone)
		shared := startReq(func(r *StartRequest) { r.GrantGroup = seen })
		mustStart(t, "t-a", shared)
		want := ""
		if guarded {
			want = seen
		}
		if _, err := DisconnectOAuthIn(context.Background(), "t-a", want); err != nil {
			t.Fatal(err)
		}
		_, errB := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: shared.State, Code: "c", Iss: f.url("")})
		if errB == nil {
			t.Fatalf("guarded=%v: the group's pending sign-in completed after the disconnect", guarded)
		}
		_, errA := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: alone.State, Code: "c", Iss: f.url("")})
		if guarded && (errA != nil || grantCount(t) != 1 || currentGrant("t-a").Group != "") {
			t.Fatalf("the confirmed alone sign-in did not survive: %v, %d grants", errA, grantCount(t))
		}
		if !guarded && errA == nil {
			t.Fatal("an unguarded disconnect left the server's pending sign-in open")
		}
	}
}
