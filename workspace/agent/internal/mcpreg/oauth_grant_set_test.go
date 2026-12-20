package mcpreg

// One grant per tenant client and issuer (ADR 0146 decision 4). Pinned here:
//   - a sign-in with the tenant's client asks for every enabled server of that client (each URL a
//     resource, the union of their scopes) and serves all of them;
//   - a server the group gained, one moved to another URL and one given a scope the sign-in lacks
//     read as needing more permission, and only the first two lose the token;
//   - a renewal asks only for the URLs the grant still serves, through a server that still has
//     the client;
//   - a tenant fetch that ends one server leaves the shared grant to the others, and ends it with
//     the group; a disconnect ends it for all;
//   - grants made before sharing keep serving their own server.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// distributeSet writes defs as the tenant set.
func distributeSet(t *testing.T, defs ...ServerDef) {
	t.Helper()
	kept, dropped := acceptTenant(defs)
	if dropped != 0 {
		t.Fatalf("%d tenant definition(s) dropped", dropped)
	}
	if err := writeTenantCache(kept, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(tenantCachePath()) })
}

func grantSetDef(id, u string, client *secrets.MCPTenantClient, scopes ...string) ServerDef {
	return ServerDef{
		ID: id, Name: id, Origin: OriginTenant, Transport: TransportHTTP, URL: u, Auth: AuthOAuth,
		Enabled: true, Targets: Targets{Session: true}, OAuthClient: client, Scopes: scopes,
	}
}

func publicClient(f *asFake) *secrets.MCPTenantClient {
	return &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-public"}
}

func signInVia(t *testing.T, f *asFake, id string) (StartResult, url.Values) {
	t.Helper()
	req := startReq(nil)
	res, q := mustStart(t, id, req)
	if _, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	return res, q
}

func statusOf(t *testing.T, id string) OAuthStatus {
	t.Helper()
	st, err := OAuthStatusOf(id)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func grantCount(t *testing.T) int {
	t.Helper()
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	return len(data.MCPOAuth)
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestSharedGrantSignsInEveryServerOfTheClient(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	off := grantSetDef("t-off", f.url("/off/mcp"), c, "s:off")
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b", "s:a"),
		grantSetDef("t-other", f.url("/other/mcp"), &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}, "s:x"),
		off,
	)
	if err := SetEnabled("t-off", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnabled("t-off", true) })

	res, q := signInVia(t, f, "t-a")
	if res.Registration != OAuthRegTenant {
		t.Fatalf("registration = %q", res.Registration)
	}
	// Both URLs as resources, the union of the scopes; not the switched-off server, not another client's.
	if got := sorted(q["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b/mcp")})) {
		t.Fatalf("authorization resources = %v", got)
	}
	if q.Get("scope") != "s:a s:b offline_access" {
		t.Fatalf("scope = %q", q.Get("scope"))
	}
	if got := sorted(f.tokens[0]["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b/mcp")})) {
		t.Fatalf("token resources = %v", got)
	}
	if grantCount(t) != 1 {
		t.Fatalf("%d grants stored, want one shared grant", grantCount(t))
	}
	for _, id := range []string{"t-a", "t-b"} {
		st := statusOf(t, id)
		if st.State != OAuthStateConnected || st.SetChange {
			t.Errorf("%s: %+v, want connected", id, st)
		}
		if tok, err := AccessToken(context.Background(), id); err != nil || tok != "at-0" {
			t.Errorf("%s: AccessToken = %q, %v", id, tok, err)
		}
	}
	if st := statusOf(t, "t-b"); !reflect.DeepEqual(st.SharedWith, []string{"t-a", "t-off"}) {
		t.Errorf("t-b shared with %v", st.SharedWith)
	}
	if st := statusOf(t, "t-other"); st.State != OAuthStateNotSignedIn {
		t.Errorf("another client's server: %+v", st)
	}
	// The switched-off server was not asked for: turned back on, it needs more permission.
	if st := statusOf(t, "t-off"); st.State != OAuthStateNeedsMoreOAu || !st.SetChange {
		t.Errorf("switched-off server: %+v", st)
	}
	if _, err := AccessToken(context.Background(), "t-other"); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("another client's server got a token: %v", err)
	}

	// A renewal asks for both, whichever server needs it.
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "at-1" {
		t.Fatalf("renewal: %q, %v", tok, err)
	}
	if got := sorted(f.tokens[1]["resource"]); f.tokens[1].Get("grant_type") != "refresh_token" ||
		!reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b/mcp")})) {
		t.Fatalf("renewal form %v", f.tokens[1])
	}
	if tok, err := AccessToken(context.Background(), "t-a"); err != nil || tok != "at-1" || f.tokenCount() != 2 {
		t.Fatalf("the other member renewed again: %q, %v, %d token requests", tok, err, f.tokenCount())
	}
}

func TestSharedGrantSetChangesNeedMorePermission(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	signInVia(t, f, "t-a")

	// The tenant adds a server, gives one a scope and moves the other.
	added := grantSetDef("t-new", f.url("/new/mcp"), c, "s:new")
	a2 := a
	a2.Scopes = []string{"s:a", "s:more"}
	b2 := b
	b2.URL = f.url("/b2/mcp")
	distributeSet(t, a2, b2, added)

	for id, wantScope := range map[string]string{"t-new": "s:new", "t-a": "s:more", "t-b": ""} {
		st := statusOf(t, id)
		if st.State != OAuthStateNeedsMoreOAu || !st.SetChange || st.StepUpScope != wantScope {
			t.Errorf("%s: %+v, want needs more permission asking for %q", id, st, wantScope)
		}
	}
	// A new scope leaves the URL served; a joined or moved server gets no token.
	g := currentGrant("t-a")
	if _, ok := grantResource(g, a2); !ok {
		t.Error("a scope change took the token from its server")
	}
	for _, d := range []ServerDef{added, b2} {
		if _, ok := grantResource(g, d); ok {
			t.Errorf("%s is served by a grant not made for it", d.ID)
		}
		if _, err := AccessToken(context.Background(), d.ID); !errors.Is(err, ErrMorePermission) {
			t.Errorf("%s: AccessToken err = %v", d.ID, err)
		}
	}
	// The renewal asks only for what the grant still serves: not the moved server's old URL.
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := AccessToken(context.Background(), "t-a"); err != nil {
		t.Fatal(err)
	}
	if got := f.tokens[len(f.tokens)-1]["resource"]; !reflect.DeepEqual(got, []string{f.url("/mcp")}) {
		t.Fatalf("renewal resources = %v", got)
	}

	// Signing in again asks for all three and serves all three.
	_, q := signInVia(t, f, "t-a")
	if got := sorted(q["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b2/mcp"), f.url("/new/mcp")})) {
		t.Fatalf("resources = %v", got)
	}
	if got := sorted(splitScopes(q.Get("scope"))); !reflect.DeepEqual(got, sorted([]string{"s:a", "s:b", "s:more", "s:new", "offline_access"})) {
		t.Fatalf("scope = %q", q.Get("scope"))
	}
	if grantCount(t) != 1 {
		t.Fatalf("%d grants stored", grantCount(t))
	}
	for _, id := range []string{"t-a", "t-b", "t-new"} {
		if st := statusOf(t, id); st.State != OAuthStateConnected {
			t.Errorf("%s: %+v", id, st)
		}
	}
}

// The step-up button sends the granted scopes plus what is missing; the definitions' scopes are
// added to it, so a member is never left short by a sign-in started from another. A scope the
// tenant's explicit scopes do not include (s:extra) is not asked for, whoever sent it.
func TestSharedGrantStepUpKeepsEveryDefinitionScope(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
	_, q := mustStart(t, "t-a", startReq(func(r *StartRequest) { r.Scope = "s:extra" }))
	if got := sorted(splitScopes(q.Get("scope"))); !reflect.DeepEqual(got, []string{"offline_access", "s:a", "s:b"}) {
		t.Fatalf("scope = %q", q.Get("scope"))
	}
}

// A server added to the group while the sign-in was open is not stored as a member; one that
// moved meanwhile is dropped from it.
func TestSharedGrantStoresOnlyMembersStillInTheGroup(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	req := startReq(nil)
	mustStart(t, "t-a", req)
	b.URL = f.url("/b2/mcp")
	distributeSet(t, a, b, grantSetDef("t-new", f.url("/new/mcp"), c))
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	g := currentGrant("t-a")
	if len(g.Members) != 1 || g.Members[0].ServerID != "t-a" {
		t.Fatalf("members = %+v", g.Members)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateNeedsMoreOAu {
		t.Errorf("moved server: %+v", st)
	}
}

func TestSharedGrantThroughTheCPNamesAServerThatHasTheClient(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	cp := newCPFake(t)
	c := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp", Confidential: true}
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	signInVia(t, f, "t-a")
	if cp.paths[0] != "/internal/mcp-servers/t-a/oauth/token" || len(cp.forms[0]["resource"]) != 2 {
		t.Fatalf("exchange: %v %v", cp.paths, cp.forms[0])
	}
	// The server the sign-in started from leaves the group: renewals go through one that stays.
	a.OAuthClient = &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2", Confidential: true}
	distributeSet(t, a, b)
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "cp-at-1" {
		t.Fatalf("renewal: %q, %v", tok, err)
	}
	if cp.paths[1] != "/internal/mcp-servers/t-b/oauth/token" || !reflect.DeepEqual(cp.forms[1]["resource"], []string{f.url("/b/mcp")}) {
		t.Fatalf("renewal went to %s with %v", cp.paths[1], cp.forms[1])
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateNotSignedIn {
		t.Errorf("the server that left: %+v", st)
	}
}

func TestTenantFetchEndsASharedGrantOnlyWithItsGroup(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	signInVia(t, f, "t-a")

	ended := endedOAuth([]ServerDef{a, b}, []ServerDef{b})
	if len(ended) != 1 || ended[0].ID != "t-a" || ended[0].Group == "" || ended[0].GroupGone {
		t.Fatalf("ended = %+v", ended)
	}
	distributeSet(t, b)
	if err := EndTenantSignIn(context.Background(), ended[0]); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateConnected || len(f.revokes) != 0 {
		t.Fatalf("the remaining server lost its sign-in: %+v, revokes %v", st, f.revokes)
	}

	ended = endedOAuth([]ServerDef{b}, nil)
	if len(ended) != 1 || !ended[0].GroupGone {
		t.Fatalf("ended = %+v", ended)
	}
	distributeSet(t)
	if err := EndTenantSignIn(context.Background(), ended[0]); err != nil {
		t.Fatal(err)
	}
	if grantCount(t) != 0 || len(f.revokes) != 1 || f.revokes[0].Get("token") != "rt-0" {
		t.Fatalf("the group's grant was not ended: %d grants, revokes %v", grantCount(t), f.revokes)
	}
}

func TestDisconnectEndsTheSharedGrantForEveryServer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	res, err := DisconnectOAuth(context.Background(), "t-b")
	if err != nil || !res.HadGrant || !res.Revoked || len(f.revokes) != 1 {
		t.Fatalf("disconnect %+v %v, revokes %v", res, err, f.revokes)
	}
	for _, id := range []string{"t-a", "t-b"} {
		if st := statusOf(t, id); st.State != OAuthStateNotSignedIn {
			t.Errorf("%s: %+v", id, st)
		}
	}
}

// Grants made before sharing (no members) each keep serving their own server.
func TestGrantsFromBeforeSharingKeepServingTheirServer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
	old := func(id, res, at string, connected int64) secrets.MCPOAuthGrant {
		return secrets.MCPOAuthGrant{
			ServerID: id, Issuer: f.url(""), Registration: OAuthRegTenant, ClientID: "corp-public", TokenAuth: "none",
			TokenEndpoint: f.url("/token"), Resource: res, AccessToken: at, RefreshToken: "rt-" + at,
			ExpiresAt: time.Now().Add(time.Hour).Unix(), ConnectedAt: connected,
		}
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{old("t-a", f.url("/mcp"), "old-a", 100), old("t-b", f.url("/b/mcp"), "old-b", 200)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"t-a": "old-a", "t-b": "old-b"} {
		if st := statusOf(t, id); st.State != OAuthStateConnected {
			t.Errorf("%s: %+v", id, st)
		}
		if tok, err := AccessToken(context.Background(), id); err != nil || tok != want {
			t.Errorf("%s: AccessToken = %q, %v", id, tok, err)
		}
	}
}

// A definition with its own grant (no tenant client) that is given a scope by the tenant reads as
// needing more permission, and a sign-in from there asks for it.
func TestScopeAddedToAnOwnGrantNeedsMorePermission(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	d := grantSetDef("t-a", f.url("/mcp"), nil, "s:a")
	distributeSet(t, d)
	signInVia(t, f, "t-a")
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected || st.SharedWith != nil {
		t.Fatalf("%+v", st)
	}
	d.Scopes = []string{"s:a", "s:b"}
	distributeSet(t, d)
	st := statusOf(t, "t-a")
	if st.State != OAuthStateNeedsMoreOAu || st.StepUpScope != "s:b" {
		t.Fatalf("%+v", st)
	}
	if tok, err := AccessToken(context.Background(), "t-a"); err != nil || tok == "" {
		t.Errorf("a scope change took the token: %q, %v", tok, err)
	}
}

// A token renewed for fewer servers (one was moved away meanwhile) is never handed to a server
// outside them: when that server comes back, it gets a token renewed for it.
func TestSharedGrantNarrowedTokenIsRenewedForARestoredMember(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	distributeSet(t, a, b)
	signInVia(t, f, "t-a")
	moved := b
	moved.URL = f.url("/b2/mcp")
	distributeSet(t, a, moved)
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if tok, err := AccessToken(context.Background(), "t-a"); err != nil || tok != "at-1" {
		t.Fatalf("renewal for A: %q, %v", tok, err)
	}
	distributeSet(t, a, b)
	tok, err := AccessToken(context.Background(), "t-b")
	if err != nil || tok != "at-2" {
		t.Fatalf("B got %q, %v; want a token renewed for it", tok, err)
	}
	if got := sorted(f.tokens[2]["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b/mcp")})) {
		t.Fatalf("renewal resources = %v", got)
	}
}

// A renewal that finds the server out of the group, or moved, when it returns hands out nothing.
func TestSharedGrantRenewalRechecksTheServerAfterTheRoundTrip(t *testing.T) {
	for name, change := range map[string]func(f *asFake, b *ServerDef){
		"left the group": func(f *asFake, b *ServerDef) {
			b.OAuthClient = &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
		},
		"moved": func(f *asFake, b *ServerDef) { b.URL = f.url("/b2/mcp") },
	} {
		t.Run(name, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			c := publicClient(f)
			a := grantSetDef("t-a", f.url("/mcp"), c)
			b := grantSetDef("t-b", f.url("/b/mcp"), c)
			distributeSet(t, a, b)
			signInVia(t, f, "t-a")
			oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
			release := make(chan struct{})
			f.mu.Lock()
			f.tokenReply = func(n int, _ url.Values) (int, string) {
				<-release
				return 200, `{"access_token":"at-r","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-r"}`
			}
			f.mu.Unlock()
			done := make(chan error, 1)
			go func() {
				_, err := AccessToken(context.Background(), "t-b")
				done <- err
			}()
			waitFor(t, func() bool { return f.tokenCount() == 2 })
			change(f, &b)
			distributeSet(t, a, b)
			close(release)
			if err := <-done; err == nil {
				t.Fatal("the server was handed the token after it changed during the renewal")
			}
		})
	}
}

// A disconnect that runs while a callback is exchanging its code ends that sign-in too.
func TestDisconnectDuringTheCodeExchangeEndsTheSignIn(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	req := startReq(nil)
	mustStart(t, "t-a", req)
	release := make(chan struct{})
	f.mu.Lock()
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		<-release
		return 200, `{"access_token":"at-0","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-0"}`
	}
	f.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		done <- err
	}()
	waitFor(t, func() bool { return f.tokenCount() == 1 })
	if _, err := DisconnectOAuth(context.Background(), "t-b"); err != nil {
		t.Fatal(err)
	}
	close(release)
	wantCode(t, <-done, OAuthErrStateMismatch)
	if grantCount(t) != 0 {
		t.Fatal("the disconnected sign-in was stored")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.revokes) != 1 || f.revokes[0].Get("token") != "rt-0" {
		t.Errorf("the unstored tokens were not revoked: %v", f.revokes)
	}
}

func TestGrantGroupKeepsPathIssuersApart(t *testing.T) {
	d := func(iss string) ServerDef {
		return grantSetDef("x", "https://m.example.com/mcp", &secrets.MCPTenantClient{Issuer: iss, ClientID: "corp"})
	}
	if grantGroup(d("https://as.example.com")) != grantGroup(d("https://as.example.com/")) {
		t.Error("a root \"/\" made another group")
	}
	if grantGroup(d("https://as.example.com/realm")) == grantGroup(d("https://as.example.com/realm/")) {
		t.Error("two path issuers share a group")
	}
}

// A URL is one resource whatever it holds; a plain-http peer and a group too large for one request
// are not shared.
func TestSharedSignInResourcesAndWhoJoins(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	comma := f.url("/b/mcp?x=1,2")
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c),
		grantSetDef("t-b", comma, c),
		grantSetDef("t-plain", "http://plain.example.com/mcp", c),
	)
	_, q := signInVia(t, f, "t-a")
	if got := sorted(q["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), comma})) {
		t.Fatalf("authorization resources = %v", got)
	}
	if got := sorted(f.tokens[0]["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), comma})) {
		t.Fatalf("token resources = %v", got)
	}
	if st := statusOf(t, "t-plain"); st.State == OAuthStateConnected {
		t.Error("a plain-http peer was signed in")
	}

	resetOAuthState(t)
	defs := []ServerDef{grantSetDef("t-a", f.url("/mcp"), c)}
	for i := 0; i < maxSharedResources; i++ {
		defs = append(defs, grantSetDef("t-p"+string(rune('a'+i%26))+string(rune('a'+i/26)), f.url("/p/mcp")+"?n="+string(rune('a'+i%26))+string(rune('a'+i/26)), c))
	}
	distributeSet(t, defs...)
	_, q = signInVia(t, f, "t-a")
	if got := q["resource"]; len(got) != 1 || got[0] != f.url("/mcp") {
		t.Fatalf("a group of %d asked for %v", len(defs), got)
	}
	if g := currentGrant("t-a"); g.Group != "" || len(g.Members) != 1 {
		t.Fatalf("grant = %+v", g)
	}
}

// A tenant client's grant made before groups existed ends with its own server, as before, even
// while the group goes on.
func TestOldTenantGrantEndsWithItsServer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	distributeSet(t, a, b)
	old := func(id, res string) secrets.MCPOAuthGrant {
		return secrets.MCPOAuthGrant{
			ServerID: id, Issuer: f.url(""), Registration: OAuthRegTenant, ClientID: "corp-public", TokenAuth: "none",
			TokenEndpoint: f.url("/token"), RevocationEndpoint: f.url("/revoke"), Resource: res,
			AccessToken: "at-" + id, RefreshToken: "rt-" + id, ExpiresAt: time.Now().Add(time.Hour).Unix(), ConnectedAt: 100,
		}
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{old("t-a", f.url("/mcp")), old("t-b", f.url("/b/mcp"))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	moved := a
	moved.URL = f.url("/v2/mcp")
	ended := endedOAuth([]ServerDef{a, b}, []ServerDef{moved, b})
	distributeSet(t, moved, b)
	if len(ended) != 1 || ended[0].GroupGone {
		t.Fatalf("ended = %+v", ended)
	}
	if err := EndTenantSignIn(context.Background(), ended[0]); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateNotSignedIn {
		t.Errorf("t-a: %+v", st)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateConnected {
		t.Errorf("t-b: %+v", st)
	}
	if len(f.revokes) != 1 || f.revokes[0].Get("token") != "rt-t-a" {
		t.Errorf("revokes = %v", f.revokes)
	}
}

// A member that signs in on its own (a DCR retry) leaves its group's grant to the others.
func TestOwnSignInLeavesTheGroupsGrant(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
	if res, _ := mustStart(t, "t-a", req); res.Registration != OAuthRegDCR {
		t.Fatalf("registration = %q", res.Registration)
	}
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if grantCount(t) != 2 {
		t.Fatalf("%d grants", grantCount(t))
	}
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "at-0" {
		t.Errorf("t-b lost the group's sign-in: %q, %v", tok, err)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected || st.Registration != OAuthRegDCR {
		t.Errorf("t-a: %+v", st)
	}
}

// A server without scopes of its own still asks for its challenge's scope next to the others'.
func TestSharedSignInKeepsTheSignersChallengeScope(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
	_, q := mustStart(t, "t-a", startReq(nil))
	if got := sorted(splitScopes(q.Get("scope"))); !reflect.DeepEqual(got, []string{"mcp:read", "offline_access", "s:b"}) {
		t.Fatalf("scope = %q", q.Get("scope"))
	}
}

// A step-up is one server's: two members that each ask keep their own, and a start from one asks
// for its own alone (ADR 0146 decision 4, owner's decision on #5447).
func TestSharedGrantStepUpsAreKeptPerServer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c), grantSetDef("t-c", f.url("/c/mcp"), c))
	signInVia(t, f, "t-a")
	if err := NoteInsufficientScope("t-a", "x"); err != nil {
		t.Fatal(err)
	}
	if err := NoteInsufficientScope("t-b", "y"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"t-a": "x", "t-b": "y", "t-c": ""} {
		if got := recordedStepUp(id); got != want {
			t.Errorf("%s: step-up = %q, want %q", id, got, want)
		}
	}
	if st := statusOf(t, "t-c"); st.State != OAuthStateConnected || st.StepUpScope != "" {
		t.Errorf("a member that asked for nothing reads %+v", st)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateNeedsMoreOAu || st.SetChange {
		t.Errorf("the member that asked reads %+v", st)
	}
	_, q := mustStart(t, "t-a", startReq(nil))
	got := splitScopes(q.Get("scope"))
	if !containsString(got, "x") || containsString(got, "y") {
		t.Errorf("a start from t-a asked for %q: its own step-up, not t-b's", q.Get("scope"))
	}
}

// Through the CP: a peer the tenant moved is not asked for, and a set the CP refuses before
// calling the AS (a change this workspace has not fetched yet) is exchanged for the signing server
// alone, as a grant of its own.
func TestSharedGrantFallsBackWhenTheCPRefusesTheSet(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	cp := newCPFake(t)
	c := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp", Confidential: true}
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	x := grantSetDef("t-x", f.url("/x/mcp"), c)
	distributeSet(t, a, b, x)
	req := startReq(nil)
	mustStart(t, "t-a", req)
	moved := x
	moved.URL = f.url("/x2/mcp")
	distributeSet(t, a, b, moved)
	cp.reply = func(n int, form url.Values) (int, string) {
		if len(form["resource"]) > 1 {
			return 400, `{"error":"unknown_resource"}`
		}
		return 200, `{"access_token":"cp-at-` + string(rune('0'+n)) + `","token_type":"Bearer","expires_in":3600,"refresh_token":"cp-rt-` + string(rune('0'+n)) + `"}`
	}
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if got := sorted(cp.forms[0]["resource"]); !reflect.DeepEqual(got, sorted([]string{f.url("/mcp"), f.url("/b/mcp")})) {
		t.Fatalf("first exchange asked for %v", got)
	}
	if got := cp.forms[1]["resource"]; !reflect.DeepEqual(got, []string{f.url("/mcp")}) || cp.forms[1].Get("code") != "c" {
		t.Fatalf("fallback exchange: %v", cp.forms[1])
	}
	g := currentGrant("t-a")
	if g.Group != "" || len(g.Members) != 1 || !reflect.DeepEqual(g.TokenResources, []string{f.url("/mcp")}) {
		t.Fatalf("grant = %+v", g)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateNotSignedIn {
		t.Errorf("t-b: %+v", st)
	}
}

// The authorization server's own invalid_target for a set is not retried (it may have spent the
// code): the sign-in fails, and the group's next sign-ins ask for one server each. So does a
// refusal at the authorization endpoint.
func TestSharedSignInStopsSharingWhenTheASRefusesTheSet(t *testing.T) {
	for _, atAuthorize := range []bool{false, true} {
		resetOAuthState(t)
		f := newASFake(t, nil)
		c := publicClient(f)
		distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
		f.tokenReply = func(n int, form url.Values) (int, string) {
			if len(form["resource"]) > 1 {
				return 400, `{"error":"invalid_target"}`
			}
			return 200, `{"access_token":"at-x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-x"}`
		}
		req := startReq(nil)
		mustStart(t, "t-a", req)
		cr := CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}
		want := OAuthErrTokenExchange
		if atAuthorize {
			cr = CompleteRequest{State: req.State, Error: "invalid_target"}
			want = OAuthErrDenied
		}
		_, err := CompleteOAuth(context.Background(), "t-a", cr)
		wantCode(t, err, want)
		if n := f.tokenCount(); (atAuthorize && n != 0) || (!atAuthorize && n != 1) {
			t.Fatalf("authorize=%v: %d token requests", atAuthorize, n)
		}
		_, q := signInVia(t, f, "t-a")
		if got := q["resource"]; len(got) != 1 {
			t.Fatalf("authorize=%v: the next sign-in asked for %v", atAuthorize, got)
		}
	}
}

// A member whose token was issued for the others, with no refresh token to renew it, needs a
// sign-in; the others keep their bearer.
func TestMemberThatCannotRenewNeedsMorePermission(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	distributeSet(t, a, b)
	ra, _ := canonicalResource(a.URL)
	rb, _ := canonicalResource(b.URL)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{{
			ServerID: "t-a", Issuer: f.url(""), Registration: OAuthRegTenant, ClientID: "corp-public", TokenAuth: "none",
			TokenEndpoint: f.url("/token"), Resource: ra, AccessToken: "at-a", ExpiresAt: time.Now().Add(time.Hour).Unix(),
			ConnectedAt: 100, SignInID: "s1", Group: grantGroup(a), TokenResources: []string{ra},
			Members: []secrets.MCPOAuthGrantMember{{ServerID: "t-a", Resource: ra}, {ServerID: "t-b", Resource: rb}},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := AccessToken(context.Background(), "t-b"); !errors.Is(err, ErrMorePermission) {
		t.Fatalf("t-b: %v", err)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateNeedsMoreOAu {
		t.Errorf("t-b: %+v", st)
	}
	if tok, err := AccessToken(context.Background(), "t-a"); err != nil || tok != "at-a" {
		t.Errorf("t-a lost its bearer: %q, %v", tok, err)
	}
}

// An exchange the AS answers with a refresh token another grant already renewed meanwhile stores
// the successor, not the spent token.
func TestSignInStoresTheSuccessorOfARefreshTokenRenewedMeanwhile(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a") // rt-0
	req := startReq(nil)
	mustStart(t, "t-a", req)
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := AccessToken(context.Background(), "t-b"); err != nil { // rt-0 -> rt-1
		t.Fatal(err)
	}
	oauthNow = time.Now // the sign-in's pending entry is still within its ten minutes
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		return 200, `{"access_token":"at-new","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-0"}`
	}
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if g := currentGrant("t-b"); g.RefreshToken != "rt-1" || g.AccessToken != "at-new" {
		t.Fatalf("stored refresh %q access %q", g.RefreshToken, g.AccessToken)
	}
}

// Two grants of their own that hold the same refresh token keep their own bearers: a renewal of
// one moves the other to the rotated refresh token only. A grant that needs no renewal is handed
// its bearer while another grant of the same client waits on the AS.
func TestOwnGrantsSharingARefreshTokenKeepTheirBearers(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	distributeSet(t, a, b)
	own := func(id, u, at string, exp time.Time) secrets.MCPOAuthGrant {
		res, _ := canonicalResource(u)
		return secrets.MCPOAuthGrant{
			ServerID: id, Issuer: f.url(""), Registration: OAuthRegTenant, ClientID: "corp-public", TokenAuth: "none",
			TokenEndpoint: f.url("/token"), Resource: res, AccessToken: at, RefreshToken: "rt-same",
			ExpiresAt: exp.Unix(), ConnectedAt: 100, SignInID: id,
		}
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{own("t-a", a.URL, "old-a", time.Now().Add(-time.Hour)), own("t-b", b.URL, "old-b", time.Now().Add(time.Hour))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		<-release
		return 200, `{"access_token":"at-a","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-next"}`
	}
	done := make(chan error, 1)
	go func() {
		_, err := AccessToken(context.Background(), "t-a")
		done <- err
	}()
	waitFor(t, func() bool { return f.tokenCount() == 1 })
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "old-b" {
		t.Fatalf("t-b while t-a renews: %q, %v", tok, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g := currentGrant("t-b")
	if g.AccessToken != "old-b" || g.RefreshToken != "rt-next" {
		t.Fatalf("t-b after t-a's renewal: access %q refresh %q", g.AccessToken, g.RefreshToken)
	}
	if tok, _ := AccessToken(context.Background(), "t-a"); tok != "at-a" {
		t.Fatalf("t-a: %q", tok)
	}
}

// A plain-http server of the client is in no group: its disconnect leaves the https servers'
// shared grant alone, and the grant ends when only it is left.
func TestPlainHTTPServerStaysOutOfTheGroup(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	plain := grantSetDef("t-plain", "http://plain.example.com/mcp", c)
	distributeSet(t, a, b, plain)
	signInVia(t, f, "t-a")
	if grantGroup(plain) != "" {
		t.Fatal("a plain-http server is in a group")
	}
	if st := statusOf(t, "t-plain"); st.State != OAuthStateNotSignedIn || st.SharedWith != nil {
		t.Errorf("t-plain: %+v", st)
	}
	if _, err := DisconnectOAuth(context.Background(), "t-plain"); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected {
		t.Fatalf("t-plain's disconnect ended t-a: %+v", st)
	}
	ended := endedOAuth([]ServerDef{a, b, plain}, []ServerDef{plain})
	distributeSet(t, plain)
	for _, e := range ended {
		if err := EndTenantSignIn(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if grantCount(t) != 0 {
		t.Fatalf("%d grants left after the group's last https server went", grantCount(t))
	}
}

// A set too long for one request, or whose scopes do not fit, is signed in one server at a time.
func TestSharedSignInFallsBackWhenTheSetDoesNotFit(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	long := strings.Repeat("p", 1500)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c),
		grantSetDef("t-b", f.url("/b/"+long), c), grantSetDef("t-c", f.url("/c/"+long), c), grantSetDef("t-d", f.url("/d/"+long), c))
	if _, q := mustStart(t, "t-a", startReq(nil)); len(q["resource"]) != 1 {
		t.Fatalf("long URLs: %d resources", len(q["resource"]))
	}
	resetOAuthState(t)
	big := strings.Repeat("s", 600)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, big+"1"), grantSetDef("t-b", f.url("/b/mcp"), c, big+"2"))
	_, q := mustStart(t, "t-a", startReq(nil))
	if len(q["resource"]) != 1 || q.Get("scope") != big+"1 offline_access" {
		t.Fatalf("long scopes: %d resources, scope of %d bytes", len(q["resource"]), len(q.Get("scope")))
	}
}

// A grant of one server keeps the latest step-up scope, as before, so a run of different scopes
// cannot grow past what one sign-in may ask for.
func TestOwnGrantStepUpKeepsTheLatest(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := signedIn(t, f)
	for _, sc := range []string{"x", "y"} {
		if err := NoteInsufficientScope(id, sc); err != nil {
			t.Fatal(err)
		}
	}
	if got := recordedStepUp(id); got != "y" {
		t.Fatalf("step-up = %q", got)
	}
}

func TestShareOnlyWhenTheFoundIssuerIsTheGroups(t *testing.T) {
	for _, c := range []struct {
		cfg, found string
		want       bool
	}{
		{"https://as.example.com", "https://as.example.com", true},
		{"https://as.example.com/", "https://as.example.com", true},
		{"https://as.example.com/realm/", "https://as.example.com/realm", false},
	} {
		if got := groupIssuer(c.cfg) == groupIssuer(c.found); got != c.want {
			t.Errorf("%q / %q: %v", c.cfg, c.found, got)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Two members renewing at once spend the refresh token once.
func TestSharedGrantRenewsOnceForConcurrentMembers(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	f.mu.Lock()
	f.tokenDelay = 200 * time.Millisecond
	f.mu.Unlock()
	errs := make(chan error, 2)
	for _, id := range []string{"t-a", "t-b"} {
		go func(id string) {
			_, err := AccessToken(context.Background(), id)
			errs <- err
		}(id)
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := f.tokenCount(); n != 2 {
		t.Fatalf("%d token requests, want the sign-in and one renewal", n)
	}
}

// A disconnect that starts while a renewal of the same sign-in is out waits for it, and revokes
// the refresh token the renewal stored; nothing renews the grant after it.
func TestDisconnectWaitsForTheRenewalItRaces(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a") // rt-0
	f.revokes = nil
	release := make(chan struct{})
	f.mu.Lock()
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		<-release
		return 200, `{"access_token":"at-1","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-1"}`
	}
	f.mu.Unlock()
	renewed := make(chan error, 1)
	go func() {
		_, err := RefreshAccessToken(context.Background(), "t-a", "at-0")
		renewed <- err
	}()
	waitFor(t, func() bool { return f.tokenCount() == 2 })
	disconnected := make(chan error, 1)
	go func() {
		_, err := DisconnectOAuth(context.Background(), "t-b")
		disconnected <- err
	}()
	select {
	case <-disconnected:
		t.Fatal("the disconnect did not wait for the renewal")
	case <-time.After(100 * time.Millisecond):
	}
	// While the disconnect revokes, another renewal of the same sign-in waits too: it would spend
	// the refresh token being revoked.
	revoking, unblock := make(chan struct{}), make(chan struct{})
	var unblockOnce sync.Once
	t.Cleanup(func() { unblockOnce.Do(func() { close(unblock) }) }) // before the fake's Close waits on it
	f.mu.Lock()
	f.revokeHook = func() { close(revoking); <-unblock }
	f.mu.Unlock()
	close(release)
	if err := <-renewed; err != nil {
		t.Fatal(err)
	}
	<-revoking
	again := make(chan error, 1)
	go func() {
		_, err := RefreshAccessToken(context.Background(), "t-a", "at-1")
		again <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if n := f.tokenCount(); n != 2 {
		t.Fatalf("a renewal ran while the disconnect revoked: %d token requests", n)
	}
	unblockOnce.Do(func() { close(unblock) })
	if err := <-disconnected; err != nil {
		t.Fatal(err)
	}
	if err := <-again; err == nil {
		t.Fatal("a renewal succeeded after the disconnect")
	}
	f.mu.Lock()
	revokes := append([]url.Values(nil), f.revokes...)
	f.mu.Unlock()
	if len(revokes) != 1 || revokes[0].Get("token") != "rt-1" {
		t.Fatalf("revoked %v, want the renewed refresh token", revokes)
	}
	if _, err := AccessToken(context.Background(), "t-a"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("after the disconnect: %v", err)
	}
}

// A sign-in whose exchange returns the refresh token a renewal is spending waits for that renewal
// and stores its successor.
func TestSignInRacingARenewalStoresTheSuccessor(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a") // rt-0
	req := startReq(nil)
	mustStart(t, "t-a", req)
	release := make(chan struct{})
	f.mu.Lock()
	f.tokenReply = func(n int, form url.Values) (int, string) {
		if form.Get("grant_type") == "refresh_token" {
			<-release
			return 200, `{"access_token":"at-r","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-1"}`
		}
		return 200, `{"access_token":"at-new","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-0"}`
	}
	f.mu.Unlock()
	renewed := make(chan error, 1)
	go func() {
		_, err := RefreshAccessToken(context.Background(), "t-b", "at-0")
		renewed <- err
	}()
	waitFor(t, func() bool { return f.tokenCount() == 2 })
	completed := make(chan error, 1)
	go func() {
		_, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		completed <- err
	}()
	waitFor(t, func() bool { return f.tokenCount() == 3 })
	close(release)
	if err := <-renewed; err != nil {
		t.Fatal(err)
	}
	if err := <-completed; err != nil {
		t.Fatal(err)
	}
	if g := currentGrant("t-b"); g.RefreshToken != "rt-1" || g.AccessToken != "at-new" {
		t.Fatalf("stored refresh %q access %q", g.RefreshToken, g.AccessToken)
	}
}

// A renewal that the AS refuses with invalid_grant ends its own sign-in; another grant that held
// the same refresh token keeps its bearer until it expires.
func TestInvalidGrantLeavesAnotherSignInsBearer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c)
	b := grantSetDef("t-b", f.url("/b/mcp"), c)
	distributeSet(t, a, b)
	own := func(id, u, at string, exp time.Time) secrets.MCPOAuthGrant {
		res, _ := canonicalResource(u)
		return secrets.MCPOAuthGrant{
			ServerID: id, Issuer: f.url(""), Registration: OAuthRegTenant, ClientID: "corp-public", TokenAuth: "none",
			TokenEndpoint: f.url("/token"), Resource: res, AccessToken: at, RefreshToken: "rt-same",
			ExpiresAt: exp.Unix(), ConnectedAt: 100, SignInID: id,
		}
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{own("t-a", a.URL, "old-a", time.Now().Add(-time.Hour)), own("t-b", b.URL, "old-b", time.Now().Add(time.Hour))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.tokenReply = func(int, url.Values) (int, string) { return 400, `{"error":"invalid_grant"}` }
	if _, err := AccessToken(context.Background(), "t-a"); !errors.Is(err, ErrSignInAgain) {
		t.Fatalf("t-a: %v", err)
	}
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "old-b" {
		t.Fatalf("t-b: %q, %v", tok, err)
	}
}

// Only a request that went through the CP may be retried on unknown_resource: a public client's
// AS that answers it is not sent the code or the refresh token again.
func TestPublicASUnknownResourceIsNotRetried(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) {
		if len(form["resource"]) > 1 {
			return 400, `{"error":"unknown_resource"}`
		}
		return 200, `{"access_token":"at-x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-x"}`
	}
	before := f.tokenCount()
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); err == nil {
		t.Fatal("the renewal succeeded")
	}
	if f.tokenCount() != before+1 {
		t.Fatalf("%d renewal requests, want one", f.tokenCount()-before)
	}
	req := startReq(nil)
	mustStart(t, "t-a", req)
	before = f.tokenCount()
	_, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrTokenExchange)
	if f.tokenCount() != before+1 {
		t.Fatalf("%d exchange requests, want one", f.tokenCount()-before)
	}
}

// An AS that accepts a shared sign-in but refuses to renew it for several servers: the refusal is
// not retried, the member whose bearer was refused signs in on its own (alone), and the others
// keep the bearer they still accept.
func TestRenewalRefusedForTheSetStopsSharing(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) {
		if form.Get("grant_type") == "refresh_token" && len(form["resource"]) > 1 {
			return 400, `{"error":"invalid_target"}`
		}
		return 200, `{"access_token":"at-x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-x"}`
	}
	// t-a's server refused the bearer (a 401), the clock has not moved.
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("renewal: %v", err)
	}
	if n := f.tokenCount(); n != 2 {
		t.Fatalf("%d token requests, want the sign-in and one refused renewal", n)
	}
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "at-0" || f.tokenCount() != 2 {
		t.Fatalf("t-b lost its bearer: %q, %v", tok, err)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateNotSignedIn {
		t.Fatalf("t-a: %+v", st)
	}
	// Past the bearer's life t-b needs a sign-in too; nothing is renewed for the set again.
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := AccessToken(context.Background(), "t-b"); err == nil || f.tokenCount() != 2 {
		t.Fatalf("t-b after expiry: %v, %d token requests", err, f.tokenCount())
	}
	oauthNow = time.Now
	noShareMu.Lock()
	noShare = map[string]bool{} // a restart: the stored grant still says the set was refused
	noShareMu.Unlock()
	_, q := signInVia(t, f, "t-a")
	if len(q["resource"]) != 1 {
		t.Fatalf("the next sign-in asked for %v", q["resource"])
	}
	if tok, err := AccessToken(context.Background(), "t-a"); err != nil || tok != "at-x" {
		t.Fatalf("t-a after signing in alone: %q, %v", tok, err)
	}
}

// A server that signed in on its own disconnects only that sign-in; its group's grant stays.
func TestDisconnectOfAnOwnSignInLeavesTheGroup(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
	mustStart(t, "t-a", req)
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, "t-a"); st.SharedWith != nil {
		t.Errorf("an own sign-in names shared servers: %+v", st)
	}
	if _, err := DisconnectOAuth(context.Background(), "t-a"); err != nil {
		t.Fatal(err)
	}
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "at-0" {
		t.Fatalf("t-b lost the group's sign-in: %q, %v", tok, err)
	}
	if grantCount(t) != 1 {
		t.Fatalf("%d grants", grantCount(t))
	}
	// t-a is disconnected: it does not fall back to the group's bearer.
	if st := statusOf(t, "t-a"); st.State != OAuthStateNotSignedIn {
		t.Errorf("t-a: %+v", st)
	}
	if _, err := AccessToken(context.Background(), "t-a"); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("t-a got a bearer: %v", err)
	}
	if g := currentGrant("t-a"); g != nil {
		t.Errorf("t-a still has a grant: %+v", g)
	}
}

// What a tenant definition with explicit scopes was refused for beyond them is recorded as no
// step-up on anyone; a definition without scopes, or a member's own server, records it for that
// server only (owner's decision on #5447).
func TestStepUpOutsideATenantsExplicitScopesIsNotRecorded(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),   // explicit scopes
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"), // explicit scopes
		grantSetDef("t-n", f.url("/n/mcp"), c),        // none
	)
	signInVia(t, f, "t-a")
	for id, scope := range map[string]string{"t-a": "s:a other", "t-b": "wide:mail", "t-n": "wide:mail"} {
		if err := NoteInsufficientScope(id, scope); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"t-a": "", "t-b": "", "t-n": "wide:mail"} {
		if got := recordedStepUp(id); got != want {
			t.Errorf("%s: step-up = %q, want %q", id, got, want)
		}
	}
	for _, id := range []string{"t-a", "t-b"} {
		if st := statusOf(t, id); st.State != OAuthStateConnected {
			t.Errorf("%s: %+v, a scope the tenant does not distribute must not read as needing more permission", id, st)
		}
	}
	// A scope inside the distributed ones is recorded as before.
	if err := NoteInsufficientScope("t-a", "s:a"); err != nil {
		t.Fatal(err)
	}
	if got := recordedStepUp("t-a"); got != "s:a" {
		t.Errorf("an in-scope step-up = %q", got)
	}
}

// A step-up record is dropped after 30 days and ends with a disconnect; a grant recorded before
// step-ups were per server keeps its record for its own server only.
func TestStepUpRecordEndsAfter30DaysAndWithTheGrant(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	now := time.Now()
	oauthNow = func() time.Time { return now }
	if err := NoteInsufficientScope("t-a", "x"); err != nil {
		t.Fatal(err)
	}
	oauthNow = func() time.Time { return now.Add(29 * 24 * time.Hour) }
	if got := recordedStepUp("t-a"); got != "x" {
		t.Fatalf("after 29 days: %q", got)
	}
	oauthNow = func() time.Time { return now.Add(31 * 24 * time.Hour) }
	if got := recordedStepUp("t-a"); got != "" {
		t.Fatalf("after 31 days: %q", got)
	}
	if st := statusOf(t, "t-a"); st.State == OAuthStateNeedsMoreOAu && !st.SetChange {
		t.Errorf("an expired step-up still shows: %+v", st)
	}
	// A new record prunes the expired ones of other servers, and a disconnect removes the rest.
	oauthNow = func() time.Time { return now }
	if err := NoteInsufficientScope("t-b", "y"); err != nil {
		t.Fatal(err)
	}
	if _, err := DisconnectOAuth(context.Background(), "t-a"); err != nil {
		t.Fatal(err)
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range data.MCPOAuth {
		if len(g.StepUps) > 0 {
			t.Errorf("a record outlived the disconnect: %+v", g.StepUps)
		}
	}
}

// A step-up recorded before they were per server: a shared grant's group-wide one belongs to no
// server and is not shown. (A grant of one server keeps its own: TestStepUpStatusAndScope.)
// A step-up recorded before they were per server has no server and no time: it is read for nobody,
// of a shared grant or of one server, and the next prune drops it.
func TestLegacyStepUpIsNeverRead(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	if err := secrets.Update(func(s *secrets.Data) error { s.MCPOAuth[0].StepUpScope = "old"; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t-a", "t-b"} {
		if st := statusOf(t, id); st.State != OAuthStateConnected {
			t.Errorf("%s: a legacy step-up is shown: %+v", id, st)
		}
	}
	// A grant of one server (a sign-in of its own, as before groups) likewise.
	own := signedIn(t, newASFake(t, nil))
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCPOAuth {
			if s.MCPOAuth[i].ServerID == own {
				s.MCPOAuth[i].StepUpScope = "old"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, own); st.State != OAuthStateConnected {
		t.Errorf("a one-server grant's legacy step-up is shown: %+v", st)
	}
	if err := PruneStepUps(); err != nil {
		t.Fatal(err)
	}
	data, _ := secrets.Load()
	for _, g := range data.MCPOAuth {
		if g.StepUpScope != "" {
			t.Errorf("a legacy step-up stayed in the store: %+v", g)
		}
	}
}

// What is recorded stays valid only for the definition as it is now: an administrator who limits the
// scopes later, or moves the member, ends the offer (and the next start does not ask for it).
func TestStepUpIsReadOnlyForTheDefinitionAsItIsNow(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	if err := NoteInsufficientScope("t-a", "wide:mail"); err != nil {
		t.Fatal(err)
	}
	if err := NoteInsufficientScope("t-b", "wide:drive"); err != nil {
		t.Fatal(err)
	}
	if got := recordedStepUp("t-a"); got != "wide:mail" {
		t.Fatalf("before: %q", got)
	}
	// The administrator now distributes explicit scopes for t-a, and moves t-b.
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b-moved/mcp"), c))
	if got := recordedStepUp("t-a"); got != "" {
		t.Errorf("a record outside the tenant's scopes is still read: %q", got)
	}
	if st := statusOf(t, "t-a"); st.State == OAuthStateNeedsMoreOAu && !st.SetChange {
		t.Errorf("t-a still offers the approval: %+v", st)
	}
	_, q := mustStart(t, "t-a", startReq(nil))
	if strings.Contains(q.Get("scope"), "wide:mail") {
		t.Errorf("a start asked for what the tenant no longer distributes: %q", q.Get("scope"))
	}
	// t-b was moved: the grant does not serve it at the new address, so the old request is not read;
	// the repair is the set change's.
	if got := recordedStepUp("t-b"); got != "" {
		t.Errorf("a moved member's old request is read: %q", got)
	}
	if st := statusOf(t, "t-b"); !st.SetChange || strings.Contains(st.StepUpScope, "wide:drive") {
		t.Errorf("t-b: %+v", st)
	}
}

// An older consent or a caller may carry scopes wider than a tenant's explicit ones; a start for such
// a definition never asks for them again.
func TestStartForAnExplicitTenantDefinitionAsksOnlyForWhatItDistributes(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"))
	signInVia(t, f, "t-a")
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth[0].Scope = "s:a wide:mail offline_access"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, q := mustStart(t, "t-a", startReq(func(r *StartRequest) { r.Scope = "s:a wide:mail" }))
	if strings.Contains(q.Get("scope"), "wide:mail") || !strings.Contains(q.Get("scope"), "s:a") {
		t.Errorf("scope = %q", q.Get("scope"))
	}
}

// The 30 days are enforced in the store: the next write or the poll's prune removes the record.
func TestStepUpRecordIsPrunedFromTheStore(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	now := time.Now()
	oauthNow = func() time.Time { return now }
	if err := NoteInsufficientScope("t-a", "x"); err != nil {
		t.Fatal(err)
	}
	stored := func() int {
		data, err := secrets.Load()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, g := range data.MCPOAuth {
			n += len(g.StepUps)
		}
		return n
	}
	oauthNow = func() time.Time { return now.Add(29 * 24 * time.Hour) }
	if err := PruneStepUps(); err != nil || stored() != 1 {
		t.Fatalf("after 29 days: %d records (%v)", stored(), err)
	}
	oauthNow = func() time.Time { return now.Add(31 * 24 * time.Hour) }
	if stored() != 1 {
		t.Fatal("reading is not what removes it")
	}
	if err := PruneStepUps(); err != nil || stored() != 0 {
		t.Fatalf("after 31 days and a prune: %d records (%v)", stored(), err)
	}
}

// The authorization server the sign-in found must be the group's issuer: one that differs by a
// path's trailing "/" signs in this server alone.
func TestSharedSignInNeedsTheGroupsIssuer(t *testing.T) {
	resetOAuthState(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Add("WWW-Authenticate", `Bearer resource_metadata="`+srv.URL+`/prm", scope="mcp:read"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/prm":
			writeTestJSON(w, map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{srv.URL + "/realm"}})
		case "/.well-known/oauth-authorization-server/realm":
			writeTestJSON(w, map[string]any{
				"issuer": srv.URL + "/realm", "authorization_endpoint": srv.URL + "/realm/authorize",
				"token_endpoint": srv.URL + "/realm/token", "code_challenge_methods_supported": []string{"S256"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		issuer string
		shared bool
	}{{srv.URL + "/realm", true}, {srv.URL + "/realm/", false}} {
		client := &secrets.MCPTenantClient{Issuer: c.issuer, ClientID: "corp-public"}
		distributeSet(t, grantSetDef("t-a", srv.URL+"/mcp", client), grantSetDef("t-b", srv.URL+"/b/mcp", client))
		res, q := mustStart(t, "t-a", startReq(nil))
		if res.Registration != OAuthRegTenant || (len(q["resource"]) == 2) != c.shared {
			t.Errorf("issuer %q: registration %q, resources %v", c.issuer, res.Registration, q["resource"])
		}
	}
}

// Disconnecting a server signed in on its own is one write: its own grant goes and the group's
// stops applying to it together, or (the write failing) neither happens.
func TestOwnDisconnectIsOneWrite(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
	mustStart(t, "t-a", req)
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	real := updateSecrets
	writes, failing := 0, true
	updateSecrets = func(fn func(*secrets.Data) error) error {
		writes++
		if failing {
			return errors.New("disk full")
		}
		return real(fn)
	}
	if _, err := DisconnectOAuth(context.Background(), "t-a"); err == nil {
		t.Fatal("the disconnect reported success without writing")
	}
	if g := currentGrant("t-a"); g == nil || g.Group != "" {
		t.Fatalf("after a failed disconnect t-a uses %+v, want its own grant still", g)
	}
	failing, writes = false, 0
	if _, err := DisconnectOAuth(context.Background(), "t-a"); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Fatalf("the disconnect took %d writes", writes)
	}
	if g := currentGrant("t-a"); g != nil {
		t.Fatalf("t-a still uses %+v", g)
	}
	if st := statusOf(t, "t-b"); st.State != OAuthStateConnected || st.SharedWith != nil {
		t.Fatalf("t-b: %+v", st)
	}
}

// A refused set renewal whose record cannot be written still stops every renewal of that
// sign-in; the next use writes the record.
func TestRefusedSetRenewalStopsRenewalsWhenItsWriteFails(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) {
		if form.Get("grant_type") == "refresh_token" {
			return 400, `{"error":"invalid_target"}`
		}
		return 200, `{"access_token":"at-x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-x"}`
	}
	real := updateSecrets
	failOnce := true
	updateSecrets = func(fn func(*secrets.Data) error) error {
		if failOnce {
			failOnce = false
			return errors.New("disk full")
		}
		return real(fn)
	}
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); err == nil {
		t.Fatal("the refused renewal succeeded")
	}
	if failOnce {
		t.Fatal("nothing was written")
	}
	if _, err := AccessToken(context.Background(), "t-a"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("refused bearer returned: %v", err)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateNotSignedIn {
		t.Fatalf("refused member appears connected: %+v", st)
	}
	if tok, err := AccessToken(context.Background(), "t-b"); err != nil || tok != "at-0" {
		t.Fatalf("other member lost bearer: %q, %v", tok, err)
	}
	stored, _ := secrets.Load()
	if len(stored.MCPOAuth) != 1 || !containsString(stored.MCPOAuth[0].Left, "t-a") {
		t.Fatalf("pending departure not persisted: %+v", stored.MCPOAuth)
	}
	before := f.tokenCount()
	oauthNow = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := AccessToken(context.Background(), "t-b"); err == nil {
		t.Fatal("t-b got a token after its bearer expired")
	}
	if f.tokenCount() != before {
		t.Fatalf("the refused refresh token was sent again (%d requests)", f.tokenCount()-before)
	}
	data, _ := secrets.Load()
	if len(data.MCPOAuth) != 1 || !data.MCPOAuth[0].SetRefused {
		t.Fatalf("the refusal was not written on the next use: %+v", data.MCPOAuth)
	}
}

// The selected own grant may be replaced or removed before disconnect takes its locks.
func TestDisconnectOwnGrantChangedBeforeLocks(t *testing.T) {
	for _, scenario := range []string{"shared", "own", "duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			c := publicClient(f)
			distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
			signInVia(t, f, "t-a")
			shared, err := secrets.Load()
			if err != nil {
				t.Fatal(err)
			}
			sharedGrant := shared.MCPOAuth[0]
			req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
			mustStart(t, "t-a", req)
			if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
				t.Fatal(err)
			}
			disconnectSelected = func() {
				disconnectSelected = nil
				if scenario == "duplicate" {
					if _, err := DisconnectOAuth(context.Background(), "t-a"); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err := secrets.Update(func(s *secrets.Data) error {
					if scenario == "shared" {
						s.MCPOAuth = []secrets.MCPOAuthGrant{sharedGrant}
						return nil
					}
					for i := range s.MCPOAuth {
						if s.MCPOAuth[i].Group == "" {
							s.MCPOAuth[i].SignInID = "replacement"
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { disconnectSelected = nil })
			res, err := DisconnectOAuth(context.Background(), "t-a")
			if scenario == "duplicate" {
				if err != nil || res.HadGrant {
					t.Fatalf("duplicate disconnect: %+v, %v", res, err)
				}
			} else if err == nil || res.HadGrant {
				t.Fatalf("changed grant reported success: %+v, %v", res, err)
			}
		})
	}
}

// A later member's failed departure is carried to the next successful grant update.
func TestRefusedSetLaterDepartureAndCarryOver(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c), grantSetDef("t-c", f.url("/c/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) { return 400, `{"error":"invalid_target"}` }
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatal(err)
	}
	real := updateSecrets
	fail := true
	updateSecrets = func(fn func(*secrets.Data) error) error {
		if fail {
			fail = false
			return errors.New("disk full")
		}
		return real(fn)
	}
	if _, err := RefreshAccessToken(context.Background(), "t-b", "at-0"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatal(err)
	}
	_, _, b, err := grantLoad("t-b")
	if err != nil {
		t.Fatal(err)
	}
	stop, err := StartRelay()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	_, _, a, err := grantLoad("t-a")
	if err != nil {
		t.Fatal(err)
	}
	_, _, cdef, err := grantLoad("t-c")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := relayDef(cdef); !ok {
		t.Fatal("connected member missing relay")
	}
	if _, ok := relayDef(b); ok {
		t.Fatal("refused member has relay")
	}
	if _, ok := relayDef(a); ok {
		t.Fatal("departed member has relay")
	}
	if err := NoteInsufficientScope("t-c", "extra"); err != nil {
		t.Fatal(err)
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(data.MCPOAuth) != 1 || !containsString(data.MCPOAuth[0].Left, "t-b") {
		t.Fatalf("departure not carried: %+v", data.MCPOAuth)
	}
}

// A third member's token request retries a later departure even when SetRefused was saved earlier.
func TestRefusedSetLaterDepartureRetriedOnFastPath(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c), grantSetDef("t-c", f.url("/c/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) { return 400, `{"error":"invalid_target"}` }
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatal(err)
	}
	real := updateSecrets
	fail := true
	updateSecrets = func(fn func(*secrets.Data) error) error {
		if fail {
			fail = false
			return errors.New("disk full")
		}
		return real(fn)
	}
	if _, err := RefreshAccessToken(context.Background(), "t-b", "at-0"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatal(err)
	}
	if tok, err := AccessToken(context.Background(), "t-c"); err != nil || tok != "at-0" {
		t.Fatalf("third member: %q %v", tok, err)
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(data.MCPOAuth) != 1 || !containsString(data.MCPOAuth[0].Left, "t-b") {
		t.Fatalf("departure not retried: %+v", data.MCPOAuth)
	}
}

// The Console shows one panel per shared sign-in under the group key the status carries: equal for
// the members before and after the sign-in, absent for a server that signs in on its own, and never
// the group key itself (it holds the client id).
func TestStatusGrantGroupIsSharedByTheMembers(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"),
		grantSetDef("t-off", f.url("/off/mcp"), c, "s:off"),
		grantSetDef("t-other", f.url("/other/mcp"), &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}, "s:x"),
	)
	if err := SetEnabled("t-off", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnabled("t-off", true) })

	check := func(when string) string {
		t.Helper()
		key := statusOf(t, "t-a").GrantGroup
		if key == "" || strings.Contains(key, c.ClientID) {
			t.Fatalf("%s: t-a group = %q", when, key)
		}
		for _, id := range []string{"t-b", "t-off"} {
			if got := statusOf(t, id).GrantGroup; got != key {
				t.Errorf("%s: %s group = %q, want %q", when, id, got, key)
			}
		}
		// A client with one server is no group.
		if got := statusOf(t, "t-other").GrantGroup; got != "" {
			t.Errorf("%s: another client's lone server has group %q", when, got)
		}
		return key
	}
	before := check("before sign-in")
	signInVia(t, f, "t-a")
	if after := check("after sign-in"); after != before {
		t.Errorf("the key changed with the sign-in: %q -> %q", before, after)
	}

	// A sign-in of its own is outside the group, and a server cut off from the group's grant is too.
	req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
	mustStart(t, "t-a", req)
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, "t-a").GrantGroup; got != "" {
		t.Errorf("an own sign-in has group %q", got)
	}
}

// A server is shown in a shared group before anyone has signed in only while a sign-in from it
// would actually cover the group: StartOAuth signs a server in alone when the URLs or scopes do not
// fit one request, or when the authorization server refused sharing.
func TestStatusGrantGroupBeforeSignInFollowsWhatStartCovers(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	long := strings.Repeat("a", 2200)
	cases := []struct {
		name   string
		defs   []ServerDef
		refuse bool
		want   bool
	}{
		{"fits", []ServerDef{grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")}, false, true},
		{"urls too long together", []ServerDef{grantSetDef("t-a", f.url("/"+long), c, "s:a"), grantSetDef("t-b", f.url("/b/"+long), c, "s:b")}, false, false},
		{"one long URL shared by two definitions counts once", []ServerDef{grantSetDef("t-a", f.url("/"+long), c, "s:a"), grantSetDef("t-b", f.url("/"+long), c, "s:b")}, false, true},
		{"scopes too long together", []ServerDef{
			grantSetDef("t-a", f.url("/mcp"), c, "s:"+strings.Repeat("a", 600)),
			grantSetDef("t-b", f.url("/b/mcp"), c, "s:"+strings.Repeat("b", 600))}, false, false},
		{"authorization server refused sharing", []ServerDef{grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetOAuthState(t)
			distributeSet(t, tc.defs...)
			if tc.refuse {
				markNoShare(grantGroup(tc.defs[0]))
			}
			for _, d := range tc.defs {
				if got := statusOf(t, d.ID).GrantGroup != ""; got != tc.want {
					t.Errorf("%s: grouped = %v, want %v", d.ID, got, tc.want)
				}
			}
		})
	}
}

// Different issuer, client id or client kind are different groups; the digest differs for each
// and is not a plain hash of the key (another Workspace cannot compare against it).
func TestStatusGrantGroupSeparatesClients(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	mk := func(tag string, c *secrets.MCPTenantClient) []ServerDef {
		return []ServerDef{grantSetDef(tag+"-1", f.url("/"+tag+"/1"), c, "s:a"), grantSetDef(tag+"-2", f.url("/"+tag+"/2"), c, "s:b")}
	}
	var defs []ServerDef
	defs = append(defs, mk("pub", publicClient(f))...)
	defs = append(defs, mk("id2", &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-other"})...)
	defs = append(defs, mk("conf", &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-public", Confidential: true})...)
	defs = append(defs, mk("iss", &secrets.MCPTenantClient{Issuer: f.url("/realm"), ClientID: "corp-public"})...)
	distributeSet(t, defs...)
	keys := map[string]string{}
	for _, tag := range []string{"pub", "id2", "conf", "iss"} {
		k1, k2 := statusOf(t, tag+"-1").GrantGroup, statusOf(t, tag+"-2").GrantGroup
		if k1 == "" || k1 != k2 {
			t.Fatalf("%s: members' keys %q, %q", tag, k1, k2)
		}
		if len(k1) < 32 {
			t.Errorf("%s: digest %q is short", tag, k1)
		}
		if other, dup := keys[k1]; dup {
			t.Errorf("%s shares a key with %s", tag, other)
		}
		keys[k1] = tag
		var def ServerDef
		for _, d := range defs {
			if d.ID == tag+"-1" {
				def = d
			}
		}
		sum := sha256.Sum256([]byte(grantGroup(def)))
		if k1 == hex.EncodeToString(sum[:])[:len(k1)] {
			t.Errorf("%s: digest is an unkeyed hash", tag)
		}
	}
}

// The tenant narrows a definition's scopes while the start's discovery is out: the authorization
// URL is built from the definition read afterwards, never from the one read before.
func TestStartUsesTheDefinitionAsItIsAfterDiscovery(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a", "wide:mail"))
	startDiscovered = func() { distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a")) }
	t.Cleanup(func() { startDiscovered = nil })
	_, q := mustStart(t, "t-a", startReq(nil))
	if strings.Contains(q.Get("scope"), "wide:mail") || !strings.Contains(q.Get("scope"), "s:a") {
		t.Fatalf("scope = %q", q.Get("scope"))
	}
}

// The tenant narrows a member's scopes while the member is in the browser: the sign-in that was
// started with the wider ones is not completed, nothing is stored, and no code is spent on a token.
func TestCompleteRefusesAConsentWiderThanTheTenantNowDistributes(t *testing.T) {
	for name, narrow := range map[string]string{"the signing server": "t-a", "a member of the group": "t-b"} {
		t.Run(name, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			c := publicClient(f)
			wide := func(id, path string) ServerDef { return grantSetDef(id, f.url(path), c, "s:"+id, "wide:"+id) }
			distributeSet(t, wide("t-a", "/mcp"), wide("t-b", "/b/mcp"))
			req := startReq(nil)
			mustStart(t, "t-a", req)
			tokensBefore := len(f.tokens)
			// The tenant now distributes only s:<id> for the chosen one.
			defs := map[string]ServerDef{"t-a": wide("t-a", "/mcp"), "t-b": wide("t-b", "/b/mcp")}
			defs[narrow] = grantSetDef(narrow, f.url(map[string]string{"t-a": "/mcp", "t-b": "/b/mcp"}[narrow]), c, "s:"+narrow)
			distributeSet(t, defs["t-a"], defs["t-b"])
			_, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
			if err == nil {
				t.Fatal("a consent wider than the policy was stored")
			}
			if grantCount(t) != 0 || len(f.tokens) != tokensBefore {
				t.Errorf("%d grants stored, %d token requests (want 0 and %d)", grantCount(t), len(f.tokens), tokensBefore)
			}
		})
	}
}

// What discovery was given must still be the definition when it returns: a server that was deleted,
// re-pointed or given another client meanwhile gets no authorization URL made from the old answer.
func TestStartRefusesAnAnswerForADefinitionThatChangedDuringDiscovery(t *testing.T) {
	c := func(f *asFake) *secrets.MCPTenantClient { return publicClient(f) }
	for name, change := range map[string]func(f *asFake) []ServerDef{
		"deleted":    func(f *asFake) []ServerDef { return []ServerDef{grantSetDef("t-other", f.url("/o/mcp"), c(f))} },
		"re-pointed": func(f *asFake) []ServerDef { return []ServerDef{grantSetDef("t-a", f.url("/elsewhere/mcp"), c(f))} },
		"other client": func(f *asFake) []ServerDef {
			return []ServerDef{grantSetDef("t-a", f.url("/mcp"), &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"})}
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c(f), "s:a"))
			startDiscovered = func() { distributeSet(t, change(f)...) }
			t.Cleanup(func() { startDiscovered = nil })
			if res, err := StartOAuth(context.Background(), "t-a", startReq(nil)); err == nil {
				t.Fatalf("an authorization URL was made from the old answer: %s", res.AuthorizeURL)
			}
		})
	}
}

// The signing server asked for discovery's scopes while it had none of its own; a peer without
// explicit scopes is no licence for them. If the signing server is given explicit scopes while the
// browser is away, the wider consent is not stored.
func TestCompleteRefusesDiscoveryScopesOnceTheSigningServerIsExplicit(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	req := startReq(nil)
	mustStart(t, "t-a", req)
	tokens := len(f.tokens)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c))
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err == nil {
		t.Fatal("discovery's scopes were stored for a signing server that now distributes explicit ones")
	}
	if grantCount(t) != 0 || len(f.tokens) != tokens {
		t.Errorf("%d grants, %d token requests (want 0, %d)", grantCount(t), len(f.tokens), tokens)
	}
}

// A member the sign-in was started for stays part of the check after it left the grant: with A, B and
// C started together, B moved and narrowed, and C kept, B's start-time scopes are still in the consent.
func TestCompleteChecksAMemberThatLeftTheGrant(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	def := func(id, path string, extra ...string) ServerDef {
		return grantSetDef(id, f.url(path), c, append([]string{"s:" + id}, extra...)...)
	}
	// A and C have no explicit scopes (nothing of the check rests on them); B does.
	plain := func(id, path string) ServerDef { return grantSetDef(id, f.url(path), c) }
	distributeSet(t, plain("t-a", "/mcp"), def("t-b", "/b/mcp", "wide:b"), plain("t-c", "/c/mcp"))
	req := startReq(nil)
	mustStart(t, "t-a", req)
	tokens := len(f.tokens)
	distributeSet(t, plain("t-a", "/mcp"), def("t-b", "/b-moved/mcp"), plain("t-c", "/c/mcp")) // moved, and narrowed
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err == nil {
		t.Fatal("a consent with a moved member's scopes, narrowed since, was stored")
	}
	if grantCount(t) != 0 || len(f.tokens) != tokens {
		t.Errorf("%d grants, %d token requests (want 0, %d)", grantCount(t), len(f.tokens), tokens)
	}
}

// What a restart loses includes the groups whose AS refused sharing. They are keyed by the AS's
// address, and a fake server's port comes round again: a test that began with its predecessor's mark
// signed in alone, stored a grant without a group and found no refusal record to hold (#6521).
func TestResetOAuthStateForgetsGroupsThatRefusedSharing(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	group := grantGroup(grantSetDef("t-a", f.url("/mcp"), c))
	markNoShare(group)
	if !sharingRefused(group) {
		t.Fatal("the mark did not take")
	}
	resetOAuthState(t)
	if sharingRefused(group) {
		t.Fatal("a group an earlier test marked is still refused sharing")
	}
}

func refusedRecordCount() int {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	return len(refused)
}

// refuseTA signs t-a in on a two-member set and has the AS refuse its set renewal.
func refuseTA(t *testing.T) *asFake {
	t.Helper()
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	f.tokenReply = func(n int, form url.Values) (int, string) {
		if form.Get("grant_type") == "refresh_token" {
			return 400, `{"error":"invalid_target"}`
		}
		return 200, `{"access_token":"at-x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-x"}`
	}
	if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); err == nil {
		t.Fatal("the refused renewal succeeded")
	}
	if refusedRecordCount() != 1 {
		t.Fatalf("want one refusal record, have %d", refusedRecordCount())
	}
	return f
}

// A record is kept while its grant is stored (a rotation or an unrelated write does not touch it)
// and reclaimed once a write leaves the grant out.
func TestRefusedRecordIsReclaimedWhenItsGrantIsGone(t *testing.T) {
	resetOAuthState(t)
	refuseTA(t)
	if err := persistTouch(); err != nil {
		t.Fatal(err)
	}
	if refusedRecordCount() != 1 {
		t.Fatal("the record of a stored grant was dropped")
	}
	if err := updateGrantSecrets(func(s *secrets.Data) error {
		s.MCPOAuth = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := refusedRecordCount(); n != 0 {
		t.Fatalf("the record of a deleted grant stays: %d", n)
	}
}

// A failed write must not drop a record: the grant is still stored.
func TestRefusedRecordSurvivesAFailedWrite(t *testing.T) {
	resetOAuthState(t)
	refuseTA(t)
	real := updateSecrets
	updateSecrets = func(fn func(*secrets.Data) error) error {
		return real(func(s *secrets.Data) error {
			if err := fn(s); err != nil {
				return err
			}
			return errors.New("disk full") // fn ran on the snapshot, nothing is kept
		})
	}
	err := updateGrantSecrets(func(s *secrets.Data) error {
		s.MCPOAuth = nil
		return nil
	})
	updateSecrets = real
	if err == nil {
		t.Fatal("the write was meant to fail")
	}
	if refusedRecordCount() != 1 {
		t.Fatal("a record was dropped though the write failed")
	}
	if stored, _ := secrets.Load(); len(stored.MCPOAuth) != 1 {
		t.Fatalf("the failed write changed the store: %+v", stored.MCPOAuth)
	}
}

// A write that left a sign-in out reclaims only the records it found stale: a sign-in saved
// after its snapshot, whose refusal could not be written yet, keeps its record.
func TestRefusedReclaimSparesASignInSavedAfterTheSnapshot(t *testing.T) {
	resetOAuthState(t)
	refuseTA(t)
	stored, _ := secrets.Load()
	newer := stored.MCPOAuth[0]
	newer.SignInID = "newer-sign-in"
	newerKey := grantKey(&newer)
	oldKey := grantKey(&stored.MCPOAuth[0])
	real := updateSecrets
	updateSecrets = func(fn func(*secrets.Data) error) error {
		err := real(fn)
		updateSecrets = real
		// After the commit and before the reclaim: a new sign-in is saved and refused, and the
		// refusal's own write has not landed.
		_ = real(func(s *secrets.Data) error { s.MCPOAuth = append(s.MCPOAuth, newer); return nil })
		refusedMu.Lock()
		refused[newerKey] = map[string]bool{"t-a": true}
		refusedMu.Unlock()
		return err
	}
	if err := updateGrantSecrets(func(s *secrets.Data) error { s.MCPOAuth = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	refusedMu.Lock()
	_, keptNew := refused[newerKey]
	_, keptOld := refused[oldKey]
	refusedMu.Unlock()
	if !keptNew || keptOld {
		t.Fatalf("new record kept=%v, old record kept=%v", keptNew, keptOld)
	}
}

// A snapshot loaded before a sign-in was removed must not bring it back when it is saved for
// something else (a definition edit): the refusal record of the removed sign-in is gone.
func TestStaleSaveDoesNotRestoreARemovedGrant(t *testing.T) {
	resetOAuthState(t)
	refuseTA(t)
	stale, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := updateGrantSecrets(func(s *secrets.Data) error { s.MCPOAuth = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	if now, _ := secrets.Load(); len(now.MCPOAuth) != 0 {
		t.Fatalf("a stale save restored the grant: %+v", now.MCPOAuth)
	}
}

// A reader whose snapshot predates the reclaim, and whose grant carries no departure because the
// refusal could not be written, must not hand out the bearer once the record is gone.
func TestRefusedRecordReclaimKeepsStaleReadersOut(t *testing.T) {
	for _, via := range []string{"AccessToken", "peek"} {
		t.Run(via, func(t *testing.T) {
			resetOAuthState(t)
			f := newASFake(t, nil)
			c := publicClient(f)
			distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
			signInVia(t, f, "t-a")
			f.tokenReply = func(n int, form url.Values) (int, string) {
				return 400, `{"error":"invalid_target"}`
			}
			real := updateSecrets
			updateSecrets = func(fn func(*secrets.Data) error) error { return errors.New("disk full") }
			if _, err := RefreshAccessToken(context.Background(), "t-a", "at-0"); err == nil {
				t.Fatal("the refused renewal succeeded")
			}
			updateSecrets = real
			if stored, _ := secrets.Load(); stored.MCPOAuth[0].SetRefused || len(stored.MCPOAuth[0].Left) != 0 {
				t.Fatalf("the refusal was written: %+v", stored.MCPOAuth[0])
			}

			loaded, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			grantLoadedHook = func() {
				once.Do(func() { close(loaded); <-resume })
			}
			t.Cleanup(func() { grantLoadedHook = nil })
			done := make(chan error, 1)
			go func() {
				if via == "peek" {
					if tok, _, _, ok := peekGrantToken("t-a"); ok {
						done <- fmt.Errorf("peek returned %q", tok)
						return
					}
					done <- nil
					return
				}
				if tok, err := AccessToken(context.Background(), "t-a"); err == nil {
					done <- fmt.Errorf("the refused member got %q", tok)
					return
				}
				done <- nil
			}()
			<-loaded // the reader holds a snapshot whose grant has no Left
			if err := updateGrantSecrets(func(s *secrets.Data) error { s.MCPOAuth = nil; return nil }); err != nil {
				t.Fatal(err)
			}
			if refusedRecordCount() != 0 {
				t.Fatal("record not reclaimed")
			}
			close(resume)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func persistTouch() error { return updateGrantSecrets(func(*secrets.Data) error { return nil }) }

// The status names a shared group only when every enabled member carries the same non-empty label
// (#5474). A disabled member is not asked, a mismatch or a missing label shows no name, and a
// server that signs in on its own never gets its definition's label.
func TestStatusGroupLabelNeedsEveryEnabledMemberToAgree(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	labeled := func(id, path, label string) ServerDef {
		d := grantSetDef(id, f.url(path), c, "s:"+id)
		d.GroupLabel = label
		return d
	}
	distributeSet(t,
		labeled("t-a", "/mcp", "Google Workspace"),
		labeled("t-b", "/b/mcp", "Google Workspace"),
		labeled("t-off", "/off/mcp", "Other"),
	)
	if err := SetEnabled("t-off", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnabled("t-off", true) })
	for _, id := range []string{"t-a", "t-b"} {
		if got := statusOf(t, id).GroupLabel; got != "Google Workspace" {
			t.Errorf("%s: label %q, want the agreed one", id, got)
		}
	}

	distributeSet(t,
		labeled("t-a", "/mcp", "Google Workspace"),
		labeled("t-b", "/b/mcp", "Google"),
	)
	if got := statusOf(t, "t-a").GroupLabel; got != "" {
		t.Errorf("members disagree, label %q", got)
	}
	distributeSet(t,
		labeled("t-a", "/mcp", "Google Workspace"),
		labeled("t-b", "/b/mcp", ""),
	)
	if got := statusOf(t, "t-a").GroupLabel; got != "" {
		t.Errorf("one member has none, label %q", got)
	}
	distributeSet(t, labeled("t-a", "/mcp", "Google Workspace"))
	if st := statusOf(t, "t-a"); st.GrantGroup != "" || st.GroupLabel != "" {
		t.Errorf("a lone server is no group: %+v", st)
	}
}

// The group's name is the group's, not the asked server's: a disabled member with another name does
// not hide it, and a group with no enabled definition has none (#5474).
func TestStatusGroupLabelIgnoresDisabledMembersAndAsksNoOneServer(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	labeled := func(id, path, label string) ServerDef {
		d := grantSetDef(id, f.url(path), c, "s:"+id)
		d.GroupLabel = label
		return d
	}
	distributeSet(t,
		labeled("t-a", "/mcp", "Renamed"),
		labeled("t-b", "/b/mcp", "Google Workspace"),
		labeled("t-c", "/c/mcp", "Google Workspace"),
	)
	if err := SetEnabled("t-a", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnabled("t-a", true) })
	for _, id := range []string{"t-a", "t-b", "t-c"} {
		if got := statusOf(t, id).GroupLabel; got != "Google Workspace" {
			t.Errorf("%s: label %q, want the enabled members' name", id, got)
		}
	}
	for _, id := range []string{"t-b", "t-c"} {
		if err := SetEnabled(id, false); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = SetEnabled(id, true) })
	}
	if got := statusOf(t, "t-a").GroupLabel; got != "" {
		t.Errorf("no enabled member, label %q", got)
	}
}

// A change of the label alone refreshes the cache (the Console reads it) but is no change of the
// set: no CLI configuration is rebuilt and no sign-in ends.
func TestFetchTenantLabelOnlyChangeIsNoChange(t *testing.T) {
	withTempHome(t)
	def := func(label string) ServerDef {
		d := tenantDef("gmail")
		d.Auth = AuthOAuth
		d.OAuthClient = &secrets.MCPTenantClient{Issuer: "https://accounts.google.com", ClientID: "corp"}
		d.GroupLabel = label
		return d
	}
	fetch := func(label string) TenantFetchResult {
		t.Helper()
		serveTenant(t, map[string]any{"servers": []ServerDef{def(label)}})
		res, err := FetchTenant()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := fetch(""); !res.Changed {
		t.Fatalf("first fetch: %+v", res)
	}
	res := fetch("Google Workspace")
	if res.Changed || len(res.EndedOAuth) != 0 {
		t.Fatalf("label-only fetch: %+v", res)
	}
	if got := loadTenantCache().Servers; len(got) != 1 || got[0].GroupLabel != "Google Workspace" {
		t.Fatalf("the label was not stored: %+v", got)
	}
	serveTenant(t, map[string]any{"servers": []ServerDef{func() ServerDef { d := def("Google Workspace"); d.URL += "/other"; return d }()}})
	if res, err := FetchTenant(); err != nil || !res.Changed {
		t.Fatalf("a real change must still count: %+v %v", res, err)
	}
}

// A label-only update whose cache write fails is an error, not a quiet success that keeps the old
// label: the stamp-only refresh stays best effort.
func TestFetchTenantLabelWriteFailureIsReported(t *testing.T) {
	withTempHome(t)
	def := func(label string) ServerDef {
		d := tenantDef("gmail")
		d.Auth = AuthOAuth
		d.OAuthClient = &secrets.MCPTenantClient{Issuer: "https://accounts.google.com", ClientID: "corp"}
		d.GroupLabel = label
		return d
	}
	serveTenant(t, map[string]any{"servers": []ServerDef{def("")}})
	if _, err := FetchTenant(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(tenantCachePath())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		f.Close()
		t.Skip("directory permissions do not stop this user from writing")
	}
	serveTenant(t, map[string]any{"servers": []ServerDef{def("Google Workspace")}})
	if _, err := FetchTenant(); err == nil {
		t.Fatal("a failed label write was reported as success")
	}
	serveTenant(t, map[string]any{"servers": []ServerDef{def("")}})
	if res, err := FetchTenant(); err != nil || res.Changed {
		t.Fatalf("an unchanged set must stay quiet when only the stamp cannot be written: %+v %v", res, err)
	}
}
