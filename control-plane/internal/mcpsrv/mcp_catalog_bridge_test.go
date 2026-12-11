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
// discovery candidate can name its own issuer.
type realmAS struct {
	srv    *httptest.Server
	mu     sync.Mutex
	meta   map[string]string // path -> issuer the document names; absent = 404
	asked  []string
	tokens int
}

func newRealmAS(t *testing.T) *realmAS {
	s := &realmAS{meta: map[string]string{}}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.URL.Path == "/token" {
			s.tokens++
			_, _ = w.Write([]byte(`{"access_token":"at","token_type":"Bearer"}`))
			return
		}
		s.asked = append(s.asked, r.URL.Path)
		iss, ok := s.meta[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss, "token_endpoint": s.srv.URL + "/token"})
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

// The discovery candidates for https://host/realm are, in order, RFC 8414 path insertion, OIDC
// path insertion and OIDC appending. An earlier one that answers for .../realm/ must not be
// taken for .../realm, nor the other way round; a later exact one is.
func TestCatalogBridgeTakesOnlyMetadataForTheExactIssuer(t *testing.T) {
	cases := []struct {
		name      string
		issuer    string            // the row's client, the grant and the pin
		meta      map[string]string // path -> suffix appended to the server URL as the issuer named
		want      int               // HTTP status
		wantToken bool
	}{
		{"realm answered as realm/ only", "/realm",
			map[string]string{"/.well-known/oauth-authorization-server/realm": "/realm/"}, http.StatusBadGateway, false},
		{"realm/ answered as realm only", "/realm/",
			map[string]string{"/.well-known/oauth-authorization-server/realm": "/realm"}, http.StatusBadGateway, false},
		{"earlier candidate realm/, later exact", "/realm",
			map[string]string{
				"/.well-known/oauth-authorization-server/realm": "/realm/",
				"/.well-known/openid-configuration/realm":       "/realm",
			}, http.StatusOK, true},
		{"earlier candidates realm/, last exact", "/realm",
			map[string]string{
				"/.well-known/oauth-authorization-server/realm": "/realm/",
				"/.well-known/openid-configuration/realm":       "/realm/",
				"/realm/.well-known/openid-configuration":       "/realm",
			}, http.StatusOK, true},
		{"exact", "/realm",
			map[string]string{"/.well-known/oauth-authorization-server/realm": "/realm"}, http.StatusOK, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, ctx := newMCPServerAPITest(t, true)
			as := newRealmAS(t)
			for p, suffix := range c.meta {
				as.meta[p] = as.srv.URL + suffix
			}
			iss := as.srv.URL + c.issuer
			catalogBridgeRow(t, a, ctx, iss, iss)
			w := bridgeCall(a, "token", "tenant-a", refreshForm(iss))
			if w.Code != c.want || (as.tokens != 0) != c.wantToken {
				t.Fatalf("%d %s; token requests %d", w.Code, w.Body, as.tokens)
			}
		})
	}
}

// Without a pin the bridge keeps its loose comparison: the same document is accepted, so the
// refusals above are the pin's doing.
func TestUnpinnedBridgeStillToleratesATrailingSlash(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	as.meta["/.well-known/oauth-authorization-server/realm"] = as.srv.URL + "/realm/"
	iss := as.srv.URL + "/realm"
	catalogBridgeRow(t, a, ctx, iss, "")
	if w := bridgeCall(a, "token", "tenant-a", refreshForm(iss)); w.Code != 200 || as.tokens != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// A loose entry cached for .../realm (from an unpinned row answered as .../realm/) is never
// served to a pinned row: the two are cached apart.
func TestCatalogBridgeDoesNotReadTheLooseCache(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	as.meta["/.well-known/oauth-authorization-server/realm"] = as.srv.URL + "/realm/"
	iss := as.srv.URL + "/realm"
	if _, err := discoverAS(ctx, iss, false); err != nil {
		t.Fatalf("loose discovery: %v", err)
	}
	catalogBridgeRow(t, a, ctx, iss, iss)
	if w := bridgeCall(a, "token", "tenant-a", refreshForm(iss)); w.Code != http.StatusBadGateway || as.tokens != 0 {
		t.Fatalf("the pinned row used the loose cache entry: %d %s, tokens %d", w.Code, w.Body, as.tokens)
	}
}

// The grant's issuer, the client's and the pin must be the same authorization server, exactly;
// a pin that recorded no OAuth admits no grant at all. Refused before anything is sent.
func TestCatalogBridgeRefusesAGrantOffThePin(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	as := newRealmAS(t)
	realm := as.srv.URL + "/realm"
	as.meta["/.well-known/oauth-authorization-server/realm"] = realm
	cases := []struct {
		name, client, pin, grant string
		noOAuth                  bool
	}{
		{"grant realm/", realm, realm, realm + "/", false},
		{"client realm/", realm + "/", realm, realm, false},
		{"pin realm/", realm, realm + "/", realm, false},
		{"pin of no OAuth", realm, realm, realm, true},
	}
	for _, c := range cases {
		_, _ = a.cp.(testCP).store.(*store.SQL).DB().ExecContext(ctx, `DELETE FROM mcp_server`)
		catalogBridgeRow(t, a, ctx, c.client, c.pin)
		if c.noOAuth {
			if _, err := a.cp.(testCP).store.(*store.SQL).DB().ExecContext(ctx, `UPDATE mcp_server SET catalog_no_oauth=1`); err != nil {
				t.Fatal(err)
			}
		}
		for _, op := range []string{"token", "revoke"} {
			f := refreshForm(c.grant)
			if op == "revoke" {
				f = url.Values{"token": {"rt"}, "issuer": {c.grant}, "client_id": {"corp"}}
			}
			if w := bridgeCall(a, op, "tenant-a", f); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unauthorized_client") {
				t.Errorf("%s %s: %d %s", c.name, op, w.Code, w.Body)
			}
		}
	}
	if as.tokens != 0 || len(as.asked) != 0 {
		t.Fatalf("the AS was reached: %d token request(s), metadata %v", as.tokens, as.asked)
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
		{"https://as.example", "https://other.example", false},
	} {
		if got := catalogIssuerEquivalent(c.a, c.b); got != c.want {
			t.Errorf("%q vs %q: %v", c.a, c.b, got)
		}
	}
}
