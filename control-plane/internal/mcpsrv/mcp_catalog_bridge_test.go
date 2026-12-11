package mcpsrv

// A tenant definition pinned by the MCP catalog (ADR 0150 decisions 5 and 6, #6081) reaches the
// confidential-client bridge only at its recorded issuer, compared exactly: https://as/realm and
// https://as/realm/ are two authorization servers, in the grant, the client, the pin, the
// metadata document and the metadata cache alike.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// realmAS is an authorization server whose metadata documents are answered per path, so each
// discovery candidate can name its own issuer. Every document names its own token and revocation
// endpoints (/token and /revoke followed by the document's path), so a test can tell which
// document a request was sent by.
type realmAS struct {
	srv   *httptest.Server
	mu    sync.Mutex
	meta  map[string]string // path -> issuer the document names; absent = 404
	asked []string          // metadata paths requested
	sent  []string          // token and revocation requests, as "/token<doc path>" or "/revoke<doc path>"
}

func newRealmAS(t *testing.T) *realmAS {
	s := &realmAS{meta: map[string]string{}}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/token/") || strings.HasPrefix(r.URL.Path, "/revoke/") {
			s.sent = append(s.sent, r.URL.Path)
			_, _ = w.Write([]byte(`{"access_token":"at","token_type":"Bearer"}`))
			return
		}
		s.asked = append(s.asked, r.URL.Path)
		iss, ok := s.meta[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss,
			"token_endpoint": s.srv.URL + "/token" + r.URL.Path, "revocation_endpoint": s.srv.URL + "/revoke" + r.URL.Path})
	}))
	t.Cleanup(s.srv.Close)
	old := bridgeHTTP
	bridgeHTTP = func() *http.Client {
		c := s.srv.Client()
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	t.Cleanup(func() { bridgeHTTP = old })
	bridgeMetaMu.Lock()
	bridgeMetaCache = map[string]asMetaEntry{}
	bridgeMetaMu.Unlock()
	return s
}

// The discovery candidates for https://host/realm, in the order discoverAS tries them.
const (
	candRFC8414    = "/.well-known/oauth-authorization-server/realm"
	candOIDCInsert = "/.well-known/openid-configuration/realm"
	candOIDCAppend = "/realm/.well-known/openid-configuration"
)

// catalogBridgeRow stores row s1 of tenant-a with a confidential client at issuer, pinned by the
// catalog at pin ("" = no reference).
func catalogBridgeRow(t *testing.T, a ServerAPI, ctx context.Context, issuer, pin string) {
	t.Helper()
	row := store.MCPServerRow{
		ID: "s1", TenantID: "tenant-a", Name: "hosted", Transport: "http", URL: bridgeResource, Targets: "session",
		Enabled: true, Auth: mcpAuthOAuth, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}
	b := mcpServerBody{Auth: mcpAuthOAuth, OAuthClient: &mcpOAuthClientBody{Issuer: issuer, ClientID: "corp", ClientSecret: "s3cret"}}
	if err := a.resolveOAuthClient(ctx, "tenant-a", b, nil, &row); err != nil {
		t.Fatal(err)
	}
	if pin != "" {
		row.Catalog = store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/hosted",
			Version: "1.0.0", URL: bridgeResource, Issuer: pin}
	}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
}

func refreshForm(issuer string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"rt"}, "resource": {bridgeResource},
		"issuer": {issuer}, "client_id": {"corp"}}
}

func revokeForm(issuer string) url.Values {
	return url.Values{"token": {"rt"}, "issuer": {issuer}, "client_id": {"corp"}}
}

// An earlier candidate that answers for .../realm/ must not be taken for .../realm, nor the other
// way round; a later exact one is, and the request goes to the endpoint that document names.
// Both the token and the revocation request are checked.
func TestCatalogBridgeTakesOnlyMetadataForTheExactIssuer(t *testing.T) {
	cases := []struct {
		name   string
		issuer string            // the row's client, the grant and the pin
		meta   map[string]string // candidate path -> suffix appended to the server URL as the issuer named
		via    string            // the document whose endpoints must be used; "" = none (502)
	}{
		{"realm answered as realm/ only", "/realm", map[string]string{candRFC8414: "/realm/"}, ""},
		{"realm/ answered as realm only", "/realm/", map[string]string{candRFC8414: "/realm"}, ""},
		{"earlier candidate realm/, later exact", "/realm",
			map[string]string{candRFC8414: "/realm/", candOIDCInsert: "/realm"}, candOIDCInsert},
		{"earlier candidates realm/, last exact", "/realm",
			map[string]string{candRFC8414: "/realm/", candOIDCInsert: "/realm/", candOIDCAppend: "/realm"}, candOIDCAppend},
		{"exact first", "/realm", map[string]string{candRFC8414: "/realm", candOIDCInsert: "/realm"}, candRFC8414},
	}
	for _, c := range cases {
		for _, op := range []string{"token", "revoke"} {
			t.Run(c.name+" "+op, func(t *testing.T) {
				a, ctx := newMCPServerAPITest(t, true)
				as := newRealmAS(t)
				for p, suffix := range c.meta {
					as.meta[p] = as.srv.URL + suffix
				}
				iss := as.srv.URL + c.issuer
				catalogBridgeRow(t, a, ctx, iss, iss)
				f := refreshForm(iss)
				if op == "revoke" {
					f = revokeForm(iss)
				}
				w := bridgeCall(a, op, "tenant-a", f)
				if c.via == "" {
					if w.Code != http.StatusBadGateway || len(as.sent) != 0 {
						t.Fatalf("%d %s; sent %v", w.Code, w.Body, as.sent)
					}
					return
				}
				if w.Code != 200 || len(as.sent) != 1 || as.sent[0] != "/"+op+c.via {
					t.Fatalf("%d %s; sent %v, want /%s%s", w.Code, w.Body, as.sent, op, c.via)
				}
			})
		}
	}
}

// Without a pin the bridge keeps its loose comparison: the same document is accepted, so the
// refusals above are the pin's doing.
func TestUnpinnedBridgeStillToleratesATrailingSlash(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	as.meta[candRFC8414] = as.srv.URL + "/realm/"
	iss := as.srv.URL + "/realm"
	catalogBridgeRow(t, a, ctx, iss, "")
	if w := bridgeCall(a, "token", "tenant-a", refreshForm(iss)); w.Code != 200 || len(as.sent) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The loose and the exact discovery of one issuer are cached apart, in both orders: with the
// first candidate answering for .../realm/ and the second exactly, each keeps its own document.
func TestCatalogBridgeCachesExactAndLooseApart(t *testing.T) {
	for _, exactFirst := range []bool{false, true} {
		as := newRealmAS(t)
		as.meta[candRFC8414] = as.srv.URL + "/realm/"
		as.meta[candOIDCInsert] = as.srv.URL + "/realm"
		iss := as.srv.URL + "/realm"
		order := []bool{false, true}
		if exactFirst {
			order = []bool{true, false}
		}
		got := map[bool]string{}
		for _, strict := range order {
			m, err := discoverAS(context.Background(), iss, strict)
			if err != nil {
				t.Fatalf("exactFirst=%v strict=%v: %v", exactFirst, strict, err)
			}
			got[strict] = m.Token
		}
		if got[true] != as.srv.URL+"/token"+candOIDCInsert || got[false] != as.srv.URL+"/token"+candRFC8414 {
			t.Errorf("exactFirst=%v: exact %s, loose %s", exactFirst, got[true], got[false])
		}
		// Both answers now come from the cache.
		n := len(as.asked)
		for _, strict := range []bool{true, false} {
			if m, _ := discoverAS(context.Background(), iss, strict); m.Token != got[strict] {
				t.Errorf("exactFirst=%v strict=%v: cached %s", exactFirst, strict, m.Token)
			}
		}
		if len(as.asked) != n {
			t.Errorf("exactFirst=%v: the second round was not served from the cache", exactFirst)
		}
	}
}

// Through the bridge: a loose entry cached for .../realm from a .../realm/ document is never
// served to the pinned row.
func TestCatalogBridgeDoesNotReadTheLooseCache(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	as.meta[candRFC8414] = as.srv.URL + "/realm/"
	iss := as.srv.URL + "/realm"
	if _, err := discoverAS(ctx, iss, false); err != nil {
		t.Fatalf("loose discovery: %v", err)
	}
	catalogBridgeRow(t, a, ctx, iss, iss)
	for _, op := range []string{"token", "revoke"} {
		f := refreshForm(iss)
		if op == "revoke" {
			f = revokeForm(iss)
		}
		if w := bridgeCall(a, op, "tenant-a", f); w.Code != http.StatusBadGateway || len(as.sent) != 0 {
			t.Fatalf("%s: the pinned row used the loose cache entry: %d %s, sent %v", op, w.Code, w.Body, as.sent)
		}
	}
}

// The grant's issuer, the client's and the pin must be the same authorization server, exactly;
// a pin that recorded no OAuth admits no grant at all. Refused before anything is sent.
func TestCatalogBridgeRefusesAGrantOffThePin(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	realm := as.srv.URL + "/realm"
	as.meta[candRFC8414] = realm
	cases := []struct {
		name, client, pin, grant string
	}{
		{"grant realm/", realm, realm, realm + "/"},
		{"client realm/", realm + "/", realm, realm},
		{"pin realm/", realm, realm + "/", realm},
		{"pin of no OAuth", realm, realm, realm},
		// A Control Plane from before the pin's columns saved the URL alone: the reference is stale.
		{"pin recorded for another URL", realm, realm, realm},
	}
	for _, c := range cases {
		_, _ = a.cp.(testCP).store.(*store.SQL).DB().ExecContext(ctx, `DELETE FROM mcp_server`)
		catalogBridgeRow(t, a, ctx, c.client, c.pin)
		set := map[string]string{"pin of no OAuth": `catalog_no_oauth=1`, "pin recorded for another URL": `catalog_url='https://old.example/mcp'`}[c.name]
		if set != "" {
			if _, err := a.cp.(testCP).store.(*store.SQL).DB().ExecContext(ctx, `UPDATE mcp_server SET `+set); err != nil {
				t.Fatal(err)
			}
		}
		for _, op := range []string{"token", "revoke"} {
			f := refreshForm(c.grant)
			if op == "revoke" {
				f = revokeForm(c.grant)
			}
			if w := bridgeCall(a, op, "tenant-a", f); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unauthorized_client") {
				t.Errorf("%s %s: %d %s", c.name, op, w.Code, w.Body)
			}
		}
	}
	if len(as.sent) != 0 || len(as.asked) != 0 {
		t.Fatalf("the AS was reached: sent %v, metadata %v", as.sent, as.asked)
	}
}

// An origin issuer is the one place a trailing "/" names the same server, on both sides.
func TestCatalogIssuerEquivalent(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://as.example", "https://as.example/", true},
		{"https://as.example/realm", "https://as.example/realm", true},
		{"https://as.example/realm", "https://as.example/realm/", false},
		{"https://as.example/realm/", "https://as.example/realm", false},
		{"http://as.example", "http://as.example/", false},
		{"https://as.example?x", "https://as.example?x/", false},
		// No normalization beyond the origin's "/": case, a default port and percent-encoding
		// each make another issuer, as RFC 8414 compares them.
		{"https://AS.example", "https://as.example", false},
		{"https://as.example:443", "https://as.example", false},
		{"https://as.example:443/", "https://as.example", false},
		{"https://as.example/Realm", "https://as.example/realm", false},
		{"https://as.example/re%61lm", "https://as.example/realm", false},
		{"https://as.example/a%2Fb", "https://as.example/a/b", false},
		{"https://as.example", "https://other.example", false},
	} {
		if got := catalogIssuerEquivalent(c.a, c.b); got != c.want {
			t.Errorf("%q vs %q: %v", c.a, c.b, got)
		}
	}
}

// pinnedPeerRow stores row id of tenant-a at rawURL with the same confidential client as s1 (corp
// at issuer), pinned at pin when pin is not "".
func pinnedPeerRow(t *testing.T, a ServerAPI, ctx context.Context, id, name, rawURL, issuer, pin string) {
	t.Helper()
	row := store.MCPServerRow{
		ID: id, TenantID: "tenant-a", Name: name, Transport: "http", URL: rawURL, Targets: "session",
		Enabled: true, Auth: mcpAuthOAuth, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}
	b := mcpServerBody{Auth: mcpAuthOAuth, OAuthClient: &mcpOAuthClientBody{Issuer: issuer, ClientID: "corp", ClientSecret: "s3cret"}}
	if err := a.resolveOAuthClient(ctx, "tenant-a", b, nil, &row); err != nil {
		t.Fatal(err)
	}
	if pin != "" {
		row.Catalog = store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/" + name,
			Version: "1.0.0", URL: rawURL, Issuer: pin}
	}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
}

func bridgeCallID(a ServerAPI, op, id string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/internal/mcp-servers/"+id+"/oauth/"+op, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	mv := store.MembershipView{MembershipID: "m1", TenantID: "tenant-a"}
	if op == "token" {
		a.OAuthToken(w, r, mv)
	} else {
		a.OAuthRevoke(w, r, mv)
	}
	return w
}

// A pinned definition never shares a grant, at the bridge as in the Agent's groups: a resource set
// that names it is refused whether the request comes through the pinned row or through a plain
// one with the same client, before any metadata or credential leaves.
func TestCatalogBridgeRefusesASharedSetWithAPinnedRow(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	realm := as.srv.URL + "/realm"
	as.meta[candRFC8414] = realm
	const plainURL, pinnedURL = "https://plain.example.com/mcp", "https://pinned.example.com/mcp"
	pinnedPeerRow(t, a, ctx, "plain", "plain", plainURL, realm, "")
	pinnedPeerRow(t, a, ctx, "pinned", "pinned", pinnedURL, realm, realm)
	pinnedPeerRow(t, a, ctx, "plain2", "plain2", "https://plain2.example.com/mcp", realm, "")
	// A plain row with the client at the pinned row's own URL: a set through the pinned row must
	// not pass on its account.
	pinnedPeerRow(t, a, ctx, "twin", "twin", pinnedURL, realm, "")
	set := func(urls ...string) url.Values {
		f := refreshForm(realm)
		f["resource"] = urls
		return f
	}
	for name, c := range map[string]struct {
		id   string
		form url.Values
	}{
		"through the plain row, pinned peer": {"plain", set(plainURL, pinnedURL)},
		"through the pinned row, plain peer": {"pinned", set(pinnedURL, plainURL)},
	} {
		if w := bridgeCallID(a, "token", c.id, c.form); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown_resource") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(as.sent) != 0 || len(as.asked) != 0 {
		t.Fatalf("the AS was reached: sent %v, metadata %v", as.sent, as.asked)
	}
	// Two plain rows with the client still share, and each pinned row still signs in alone.
	if w := bridgeCallID(a, "token", "plain", set(plainURL, "https://plain2.example.com/mcp")); w.Code != 200 {
		t.Fatalf("plain set: %d %s", w.Code, w.Body)
	}
	if w := bridgeCallID(a, "token", "pinned", set(pinnedURL)); w.Code != 200 {
		t.Fatalf("pinned alone: %d %s", w.Code, w.Body)
	}
}

// An administrator's save cannot move what a pin describes: a changed issuer (here only by the
// path's "/", with the same client id), a raw URL change the Agent would call the same URL, or
// OAuth turned off are refused with nothing stored, so the bridge stays exact for the grants the
// Agent still holds and revokes. Removing the definition ends them: its id answers nothing.
func TestPinnedDefinitionEditIsRefusedAndOldGrantsStayExact(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	a = NewServerAPI(cp)
	as := newRealmAS(t)
	realm := as.srv.URL + "/realm"
	as.meta[candRFC8414] = realm
	catalogBridgeRow(t, a, ctx, realm, realm)
	before, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
	put := func(body map[string]any) *httptest.ResponseRecorder {
		body["tenant_slug"], body["name"] = "a", "hosted"
		body["targets"], body["enabled"] = map[string]any{"session": true}, true
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPut, "/api/admin/mcp-servers/s1", strings.NewReader(string(raw)))
		r.SetPathValue("id", "s1")
		w := httptest.NewRecorder()
		a.AdminUpsert(w, r)
		return w
	}
	client := func(iss string) map[string]any {
		return map[string]any{"issuer": iss, "client_id": "corp", "client_secret": "n3w"}
	}
	for name, body := range map[string]map[string]any{
		"issuer realm/": {"url": bridgeResource, "auth": mcpAuthOAuth, "oauth_client": client(realm + "/")},
		"host case":     {"url": "https://M.example.com/mcp", "auth": mcpAuthOAuth, "oauth_client": client(realm)},
		"default port":  {"url": "https://m.example.com:443/mcp", "auth": mcpAuthOAuth, "oauth_client": client(realm)},
		"OAuth off":     {"url": bridgeResource},
	} {
		if w := put(body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), codeMCPCatalogPinned) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	after, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
	if after.Revision != before.Revision || after.Catalog != before.Catalog || after.OAuthIssuer != realm || after.URL != bridgeResource {
		t.Fatalf("a refused save changed the row: %+v", after)
	}
	// The grant made at the pin is still revoked exactly; one naming realm/ never gets through.
	if w := bridgeCall(a, "revoke", "tenant-a", revokeForm(realm+"/")); w.Code != http.StatusBadRequest {
		t.Fatalf("realm/ revoke: %d %s", w.Code, w.Body)
	}
	if w := bridgeCall(a, "revoke", "tenant-a", revokeForm(realm)); w.Code != 200 || len(as.sent) != 1 || as.sent[0] != "/revoke"+candRFC8414 {
		t.Fatalf("pin revoke: %d %s, sent %v", w.Code, w.Body, as.sent)
	}
	// A save that keeps them is still a save.
	if w := put(map[string]any{"url": bridgeResource, "label": "Relabeled", "auth": mcpAuthOAuth, "oauth_client": client(realm)}); w.Code != 200 {
		t.Fatalf("relabel: %d %s", w.Code, w.Body)
	}
	if err := a.store.DeleteMCPServer(ctx, "tenant-a", "s1"); err != nil {
		t.Fatal(err)
	}
	if w := bridgeCall(a, "revoke", "tenant-a", revokeForm(realm)); w.Code != http.StatusBadRequest || len(as.sent) != 1 {
		t.Fatalf("after removal: %d %s, sent %v", w.Code, w.Body, as.sent)
	}
}

// The row a request came through is read before the tenant's list: a pinned row removed in
// between, with a plain twin left at its URL and a plain peer, still refuses the set it was asked
// for on its own account.
func TestSharedSetThroughAPinnedRowReadBeforeItsRemoval(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	realm := "https://as.example.com/realm"
	const pinnedURL, peerURL = "https://pinned.example.com/mcp", "https://plain.example.com/mcp"
	pinnedPeerRow(t, a, ctx, "pinned", "pinned", pinnedURL, realm, realm)
	pinnedPeerRow(t, a, ctx, "twin", "twin", pinnedURL, realm, "")
	pinnedPeerRow(t, a, ctx, "plain", "plain", peerURL, realm, "")
	read, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "pinned")
	if err := a.store.DeleteMCPServer(ctx, "tenant-a", "pinned"); err != nil {
		t.Fatal(err)
	}
	mv := store.MembershipView{MembershipID: "m1", TenantID: "tenant-a"}
	if a.resourcesOfClient(ctx, mv, read, []string{pinnedURL, peerURL}) {
		t.Fatal("a set was admitted for a pinned row read before its removal")
	}
	twin, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "twin")
	if !a.resourcesOfClient(ctx, mv, twin, []string{pinnedURL, peerURL}) {
		t.Fatal("the plain twin's own set is refused once the pinned row is gone")
	}
}
