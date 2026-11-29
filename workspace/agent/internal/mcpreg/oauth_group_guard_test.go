package mcpreg

import (
	"context"
	"errors"
	"net/http"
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

// A start that would sign this server in alone (a forced registration path, or a group that no
// longer fits) is not the group's sign-in the member asked for.
func TestStartRefusesASingleServerFallbackForAGroupRequest(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	seen := twoOfAGroup(t, f)
	_, err := StartOAuth(context.Background(), "t-a", startReq(func(r *StartRequest) {
		r.GrantGroup, r.Registration = seen, OAuthRegDCR
	}))
	wantGroupChanged(t, err)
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
