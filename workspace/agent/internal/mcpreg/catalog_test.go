package mcpreg

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// The connection test says "no OAuth" only when that is settled; a lookup that could not
// finish, a failing host or a 401 without an OAuth challenge is inconclusive.
func TestProbeOAuthCheck(t *testing.T) {
	old := publicOAuthBudget
	publicOAuthBudget = 300 * time.Millisecond
	t.Cleanup(func() { publicOAuthBudget = old })
	public := func(prm, rootPRM string) string {
		f := newGoogleFake(t)
		f.prm, f.rootPRM = prm, rootPRM
		return f.url("/mcp")
	}
	// wrap serves the public fake's MCP endpoint and answers every GET with get.
	wrap := func(get http.HandlerFunc) string {
		f := newGoogleFake(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				get(w, r)
				return
			}
			f.serve(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/mcp"
	}
	g := newGoogleFake(t)
	otherResource := strings.Replace(g.prm, `"resource": "`+g.url("/mcp")+`"`, `"resource": "`+g.url("/private")+`"`, 1)
	as := newASFake(t, nil)
	plain401 := newOAuthFake(t)

	cases := []struct {
		name    string
		def     ServerDef
		ok      bool
		want    string
		oauthed bool
	}{
		{"public, no metadata anywhere", ServerDef{URL: public("", "")}, true, OAuthCheckNone, false},
		{"public, with metadata", ServerDef{URL: g.url("/mcp")}, true, OAuthCheckIssuer, true},
		{"public, root metadata for another resource", ServerDef{URL: g.url("/mcp")}, true, OAuthCheckNone, false},
		{"public, well-known answers 503", ServerDef{URL: wrap(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "down", http.StatusServiceUnavailable)
		})}, true, OAuthCheckInconclusive, false},
		{"public, well-known answers 429", ServerDef{URL: wrap(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "slow down", http.StatusTooManyRequests)
		})}, true, OAuthCheckInconclusive, false},
		{"public, well-known never answers", ServerDef{URL: wrap(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}), TimeoutMS: 20000}, true, OAuthCheckInconclusive, false},
		{"static headers", ServerDef{URL: public("", ""), Headers: map[string]string{"Authorization": "Bearer t"}}, true, OAuthCheckNone, false},
		{"OAuth challenge", ServerDef{URL: as.url("/mcp")}, false, OAuthCheckIssuer, true},
		{"401 without a challenge", ServerDef{URL: plain401.url("/mcp")}, false, OAuthCheckInconclusive, false},
	}
	for _, c := range cases {
		if c.name == "public, root metadata for another resource" {
			g2 := newGoogleFake(t)
			g2.prm = ""
			g2.rootPRM = strings.ReplaceAll(otherResource, g.srv.URL, g2.srv.URL)
			c.def.URL = g2.url("/mcp")
		}
		c.def.Transport, c.def.Enabled = TransportHTTP, true
		res := Probe(context.Background(), c.def)
		if res.OK != c.ok || res.OAuthCheck != c.want || (res.OAuth != nil && res.OAuth.Selected != "") != c.oauthed {
			t.Errorf("%s: ok %v check %q oauth %+v, want ok %v check %q", c.name, res.OK, res.OAuthCheck, res.OAuth, c.ok, c.want)
		}
	}
	if res := Probe(context.Background(), stdioDef("s")); res.OAuthCheck != "" {
		t.Errorf("stdio carries an OAuth check: %q", res.OAuthCheck)
	}
}

func catalogRef(url string) secrets.MCPCatalogRef {
	return secrets.MCPCatalogRef{Registry: "https://registry.modelcontextprotocol.io", Name: "com.example/mcp", Version: "1.0.0",
		RemoteIndex: 0, URL: url,
		// The Agent sets these itself; a request that sends them is not believed.
		Issuer: "https://forged.example", NoOAuth: true, AddedAt: 1}
}

func storedMCP(t *testing.T) []ServerDef {
	t.Helper()
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	return s.MCP
}

// A server that signs in through OAuth is stored with the issuer the test selected, and is set
// to sign in when nothing is listed without a token.
func TestCatalogCreateRecordsTheIssuer(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	before := time.Now().Unix()
	res, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "example", Transport: TransportHTTP, URL: f.url("/mcp"), Enabled: true},
		Ref: catalogRef(f.url("/mcp")),
		// mcporigin publishes issuers redacted and may spell the host differently.
		ObservedIssuer: strings.Replace(f.url("/…"), "127.0.0.1", "127.0.0.1.", 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := res.Server.CatalogRef
	if ref == nil || ref.Issuer != f.url("") || ref.NoOAuth || ref.AddedAt < before || ref.Name != "com.example/mcp" {
		t.Fatalf("ref = %+v, want the selected issuer %s and a fresh addedAt", ref, f.url(""))
	}
	if res.Server.Auth != AuthOAuth || res.Probe.OAuthCheck != OAuthCheckIssuer || !reflect.DeepEqual(res.EgressHosts, []string{"127.0.0.1"}) {
		t.Errorf("server auth %q, probe %q, egress %v", res.Server.Auth, res.Probe.OAuthCheck, res.EgressHosts)
	}
	if got := storedMCP(t); len(got) != 1 || got[0].CatalogRef == nil || got[0].CatalogRef.Issuer != f.url("") {
		t.Errorf("stored = %+v", got)
	}
}

// A server with no OAuth is stored as such, with the authentication it was sent.
func TestCatalogCreateRecordsNoOAuth(t *testing.T) {
	withTempHome(t)
	g := newGoogleFake(t)
	g.prm = ""
	res, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def:            ServerDef{Name: "public", Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true},
		Ref:            catalogRef(g.url("/mcp")),
		ObservedIssuer: "https://as.example/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref := res.Server.CatalogRef; ref == nil || !ref.NoOAuth || ref.Issuer != "" || res.Server.Auth != "" {
		t.Errorf("server = %+v ref %+v, want noOAuth and no auth", res.Server, ref)
	}
}

// A refused add stores nothing: a test that did not settle, an issuer on another host, a
// request that is not a catalog add (which is not even tested).
func TestCatalogCreateRefusalsStoreNothing(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	t.Cleanup(down.Close)

	_, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "down", Transport: TransportHTTP, URL: down.URL + "/mcp", Enabled: true},
		Ref: catalogRef(down.URL + "/mcp"),
	})
	var ce *CatalogError
	if !errors.As(err, &ce) || ce.Code != CatalogErrProbe || ce.Probe == nil || ce.Probe.OAuthCheck != OAuthCheckInconclusive {
		t.Errorf("failing server = %v, want %s with the probe", err, CatalogErrProbe)
	}

	_, err = CreateFromCatalog(context.Background(), CatalogRequest{
		Def:            ServerDef{Name: "moved", Transport: TransportHTTP, URL: f.url("/mcp"), Enabled: true},
		Ref:            catalogRef(f.url("/mcp")),
		ObservedIssuer: "https://login.other.example/oauth",
	})
	if !errors.As(err, &ce) || ce.Code != CatalogErrIssuerMismatch || ce.Issuer != f.url("") || ce.Probe == nil {
		t.Errorf("issuer on another host = %v, want %s naming %s", err, CatalogErrIssuerMismatch, f.url(""))
	}
	if n := len(f.regs); n != 0 {
		t.Errorf("%d registrations during an add", n)
	}

	calls := 0
	old := catalogProbe
	catalogProbe = func(ctx context.Context, d ServerDef) ProbeResult { calls++; return old(ctx, d) }
	t.Cleanup(func() { catalogProbe = old })
	bad := []CatalogRequest{
		{Def: ServerDef{Name: "a", Transport: TransportHTTP, URL: f.url("/mcp")}, Ref: catalogRef(f.url("/other"))},
		{Def: ServerDef{Name: "b", Transport: TransportHTTP, URL: f.url("/mcp")}},
		{Def: stdioDef("c"), Ref: catalogRef("")},
	}
	for i, req := range bad {
		if _, err := CreateFromCatalog(context.Background(), req); !errors.As(err, &ce) || ce.Code != CatalogErrInvalid {
			t.Errorf("bad request %d = %v, want %s", i, err, CatalogErrInvalid)
		}
	}
	if calls != 0 {
		t.Errorf("an invalid request was tested %d times", calls)
	}
	if got := storedMCP(t); len(got) != 0 {
		t.Errorf("a refused add stored %+v", got)
	}
}

// The URL form never sets or changes a catalog reference; a changed URL drops it.
func TestPlainCreateAndUpdateIgnoreCatalogRef(t *testing.T) {
	withTempHome(t)
	ref := catalogRef("https://mcp.example.com/mcp")
	plain, err := Create(ServerDef{Name: "plain", Transport: TransportHTTP, URL: "https://mcp.example.com/mcp", Enabled: true, CatalogRef: &ref})
	if err != nil || plain.CatalogRef != nil {
		t.Fatalf("plain create = %+v %v, want no reference", plain.CatalogRef, err)
	}
	if _, err := Update(plain.ID, ServerDef{Name: "plain", Transport: TransportHTTP, URL: plain.URL, Enabled: true, CatalogRef: &ref}); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(plain.ID); got.CatalogRef != nil {
		t.Errorf("an update added a reference: %+v", got.CatalogRef)
	}

	real := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/mcp", Version: "1", URL: "https://cat.example.com/mcp", Issuer: "https://as.example", AddedAt: 5}
	cat, err := create(ServerDef{Name: "cat", Transport: TransportHTTP, URL: real.URL, Enabled: true, CatalogRef: &real})
	if err != nil {
		t.Fatal(err)
	}
	forged := real
	forged.Issuer = "https://forged.example"
	if _, err := Update(cat.ID, ServerDef{Name: "renamed", Transport: TransportHTTP, URL: real.URL, Enabled: true, CatalogRef: &forged}); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(cat.ID); got.Name != "renamed" || got.CatalogRef == nil || *got.CatalogRef != real {
		t.Errorf("an edit of another field = %+v, want the stored reference kept as it was", got.CatalogRef)
	}
	if _, err := Update(cat.ID, ServerDef{Name: "renamed", Transport: TransportHTTP, URL: "https://elsewhere.example.com/mcp", Enabled: true, CatalogRef: &forged}); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(cat.ID); got.CatalogRef != nil {
		t.Errorf("a URL change kept the reference: %+v", got.CatalogRef)
	}
}

var catalogSeq int

// catalogServer stores a catalog definition on the fake whose add recorded ref's issuer.
func catalogServer(t *testing.T, f *asFake, issuer string, noOAuth bool) string {
	t.Helper()
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/mcp", Version: "1", URL: f.url("/mcp"), Issuer: issuer, NoOAuth: noOAuth}
	catalogSeq++
	d, err := create(ServerDef{Name: fmt.Sprintf("catalog-%d", catalogSeq), Transport: TransportHTTP, URL: f.url("/mcp"), Auth: AuthOAuth, Enabled: true, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Delete(d.ID) })
	return d.ID
}

func pendingAuthCount() int {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	return len(pendingAuths)
}

// A sign-in that finds another issuer than the add recorded, or any issuer where it found no
// OAuth, stops before the authorization server is asked for anything and before a state is
// kept. The recorded issuer signs in as before.
func TestCatalogSignInStopsOnAnotherIssuer(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	for _, c := range []struct {
		issuer  string
		noOAuth bool
	}{{"https://as.other.example", false}, {"", true}} {
		id := catalogServer(t, f, c.issuer, c.noOAuth)
		_, err := StartOAuth(context.Background(), id, startReq(nil))
		var oe *OAuthError
		if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerChanged || oe.Issuer != f.url("") || oe.Status != http.StatusConflict {
			t.Fatalf("recorded %q noOAuth %v: start = %v, want %s naming %s", c.issuer, c.noOAuth, err, OAuthErrCatalogIssuerChanged, f.url(""))
		}
	}
	if n, p := len(f.regs), pendingAuthCount(); n != 0 || p != 0 {
		t.Errorf("a stopped sign-in made %d registrations and kept %d states", n, p)
	}

	// The root "/" spelling of the recorded issuer is the same one.
	id := catalogServer(t, f, f.url("/"), false)
	if _, err := StartOAuth(context.Background(), id, startReq(nil)); err != nil {
		t.Errorf("the recorded issuer = %v, want the sign-in to start", err)
	}
}

// A confirmation records the issuer discovery selects now, and only that one; the sign-in then
// starts.
func TestConfirmCatalogIssuer(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, "https://as.other.example", false)

	_, err := ConfirmCatalogIssuer(context.Background(), id, "https://as.third.example")
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerStale || oe.Issuer != f.url("") {
		t.Fatalf("confirming an issuer discovery does not select = %v", err)
	}
	if got, _ := Get(id); got.CatalogRef.Issuer != "https://as.other.example" {
		t.Fatalf("a refused confirmation recorded %q", got.CatalogRef.Issuer)
	}

	out, err := ConfirmCatalogIssuer(context.Background(), id, f.url(""))
	if err != nil || out.CatalogRef.Issuer != f.url("") || out.CatalogRef.NoOAuth {
		t.Fatalf("confirm = %+v %v", out.CatalogRef, err)
	}
	if got, _ := Get(id); got.CatalogRef.Issuer != f.url("") {
		t.Errorf("stored issuer = %q", got.CatalogRef.Issuer)
	}
	if _, err := StartOAuth(context.Background(), id, startReq(nil)); err != nil {
		t.Errorf("start after confirming = %v", err)
	}

	plain := registerServer(t, f)
	if _, err := ConfirmCatalogIssuer(context.Background(), plain, f.url("")); !errors.As(err, &oe) || oe.Code != OAuthErrNotCatalog {
		t.Errorf("confirming a plain definition = %v, want %s", err, OAuthErrNotCatalog)
	}
}

func TestEgressHosts(t *testing.T) {
	rep := &OAuthReport{
		MetadataURL: "https://mcp.example.com/.well-known/oauth-protected-resource/mcp",
		Selected:    "https://Login.Example.com/",
		Servers: []OAuthServer{
			{Issuer: "https://unused.example"},
			{Issuer: "https://Login.Example.com/", ep: asEndpoints{
				authorization: "https://browser-only.example/authorize",
				token:         "https://token.example:8443/token",
				registration:  "https://login.example.com/register",
			}},
		},
	}
	want := []string{"mcp.example.com", "login.example.com", "token.example"}
	if got := egressHosts("https://MCP.example.com./mcp", rep); !reflect.DeepEqual(got, want) {
		t.Errorf("egress = %v, want %v (no authorization endpoint, each once)", got, want)
	}
	if got := egressHosts("https://mcp.example.com/mcp", nil); !reflect.DeepEqual(got, []string{"mcp.example.com"}) {
		t.Errorf("no OAuth = %v", got)
	}
}

func TestIssuerHostsAgree(t *testing.T) {
	cases := []struct {
		observed, selected string
		want               bool
	}{
		{"https://login.example.com/…", "https://Login.Example.com.:443/tenant/v2", true},
		{"https://login.example.com/", "https://login.other.example/", false},
		{"", "https://login.example.com/", true},
		{"not a url", "https://login.example.com/", true},
	}
	for _, c := range cases {
		if got := issuerHostsAgree(c.observed, c.selected); got != c.want {
			t.Errorf("issuerHostsAgree(%q, %q) = %v", c.observed, c.selected, got)
		}
	}
}
