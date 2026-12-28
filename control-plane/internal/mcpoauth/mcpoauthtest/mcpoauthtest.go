// Package mcpoauthtest is what the tests of the /mcp authorization server on both sides of the seam
// share: a member in a fresh store, and a client that walks discovery, consent and the token
// endpoint over HTTP. It does not import mcpoauth, whose own tests use it, so the paths are written
// out here as a client sees them.
package mcpoauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/oauthwire"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

const (
	Base           = "https://af.example.com"
	Resource       = Base + "/mcp"
	MemoryResource = Base + "/mcp/memory"
	Issuer         = Base + "/mcp-oauth"
	// LoopbackCB is the redirect of a client that runs on the member's machine.
	LoopbackCB = "http://127.0.0.1:53682/callback"

	authorizePath = "/mcp-oauth/authorize"
	consentPath   = "/mcp-oauth/consent"
	TokenPath     = "/mcp-oauth/token"
	RegisterPath  = "/mcp-oauth/register"
	RevokePath    = "/mcp-oauth/revoke"
	PRMPath       = "/.well-known/oauth-protected-resource/mcp"
	MemoryPRMPath = "/.well-known/oauth-protected-resource/mcp/memory"
	MetadataPath  = "/.well-known/oauth-authorization-server/mcp-oauth"
)

// MemberKey is the gateway key of Env.Ident.
const MemberKey = "dev-user"

// Env is a member of one tenant, and the client's side of the server mounted on Mux.
type Env struct {
	T      *testing.T
	Mux    *http.ServeMux
	Store  *store.SQL
	Ident  store.Identity
	Tenant store.Tenant
}

// New makes the store, the default tenant and its member. The caller mounts the server on Mux.
func New(t *testing.T) *Env {
	t.Helper()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dflt, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ident, err := st.UpsertIdentity(ctx, "", MemberKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureMembership(ctx, ident.ID, dflt.ID, "member"); err != nil {
		t.Fatal(err)
	}
	return &Env{T: t, Mux: http.NewServeMux(), Store: st, Ident: ident, Tenant: dflt}
}

func (e *Env) Do(method, target string, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, Base+target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.Mux.ServeHTTP(rec, req)
	return rec
}

func (e *Env) Post(path string, form url.Values) *httptest.ResponseRecorder {
	return e.Do(http.MethodPost, path, form.Encode(), nil)
}

// RegisterClient registers a DCR client with the given redirects and returns its id.
func (e *Env) RegisterClient(redirects ...string) string {
	e.T.Helper()
	b, _ := json.Marshal(redirects)
	body := `{"redirect_uris":` + string(b) + `,"client_name":"Test Client"}`
	rec := e.Do(http.MethodPost, RegisterPath, body, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated {
		e.T.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	return JSONField(e.T, rec, "client_id")
}

// JSONField is a string field of a JSON answer, "" when it has none.
func JSONField(t *testing.T, rec *httptest.ResponseRecorder, k string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", rec.Code, rec.Body)
	}
	s, _ := m[k].(string)
	return s
}

func (e *Env) AuthQuery(clientID, redirect, challenge string) url.Values {
	return url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {"st-1"},
		"scope": {"read write"}, "resource": {Resource},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
}

func (e *Env) Authorize(q url.Values) *httptest.ResponseRecorder {
	return e.Do(http.MethodGet, authorizePath+"?"+q.Encode(), "", nil)
}

var ticketRE = regexp.MustCompile(`name="ticket" value="([^"]+)"`)

// TicketFrom is the ticket of a consent page; any other answer fails the test.
func (e *Env) TicketFrom(rec *httptest.ResponseRecorder) string {
	e.T.Helper()
	m := ticketRE.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || m == nil {
		e.T.Fatalf("expected a consent page, got %d %s", rec.Code, rec.Body)
	}
	return m[1]
}

func (e *Env) Consent(ticket string, extra url.Values) *httptest.ResponseRecorder {
	f := url.Values{"ticket": {ticket}}
	for k, v := range extra {
		f[k] = v
	}
	return e.Do(http.MethodPost, consentPath, f.Encode(), map[string]string{"Origin": Base})
}

func (e *Env) MembershipID() string {
	ms, _ := e.Store.ListMemberships(context.Background(), e.Ident.ID)
	return ms[0].MembershipID
}

// LocationQuery is the query of a redirect; any other answer fails the test.
func LocationQuery(t *testing.T, rec *httptest.ResponseRecorder) url.Values {
	t.Helper()
	if rec.Code != http.StatusFound {
		t.Fatalf("want a redirect, got %d %s", rec.Code, rec.Body)
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// PKCEPair is a verifier and its S256 challenge.
func PKCEPair() (verifier, challenge string) {
	verifier = oauthwire.Random(32) // 43 chars of base64url
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// Tokens is a connection a client made.
type Tokens struct{ Access, Refresh, Scope, Code, Verifier string }

// Connect walks authorize, consent and the code exchange as the signed-in member.
func (e *Env) Connect(clientID, redirect, scope string) Tokens {
	e.T.Helper()
	return e.ConnectTo(clientID, redirect, scope, Resource)
}

// ConnectTo is Connect for a given resource.
func (e *Env) ConnectTo(clientID, redirect, scope, resource string) Tokens {
	e.T.Helper()
	verifier, challenge := PKCEPair()
	q := e.AuthQuery(clientID, redirect, challenge)
	q.Set("resource", resource)
	if scope != "" {
		q.Set("scope", scope)
	}
	ticket := e.TicketFrom(e.Authorize(q))
	granted := "write"
	if scope == "read" {
		granted = "read"
	}
	lq := LocationQuery(e.T, e.Consent(ticket, url.Values{"membership": {e.MembershipID()}, "scope": {granted}}))
	code := lq.Get("code")
	if code == "" {
		e.T.Fatalf("no code in %v", lq)
	}
	rec := e.Post(TokenPath, url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID},
		"code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {resource}})
	if rec.Code != http.StatusOK {
		e.T.Fatalf("token: %d %s", rec.Code, rec.Body)
	}
	return Tokens{Access: JSONField(e.T, rec, "access_token"), Refresh: JSONField(e.T, rec, "refresh_token"),
		Scope: JSONField(e.T, rec, "scope"), Code: code, Verifier: verifier}
}

func (e *Env) MCPCall(token, method string) *httptest.ResponseRecorder {
	return e.MCPCallAt("/mcp", token, method)
}

func (e *Env) MCPCallAt(path, token, method string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q}`, method)
	hdr := map[string]string{"Content-Type": "application/json"}
	if token != "" {
		hdr["Authorization"] = "Bearer " + token
	}
	return e.Do(http.MethodPost, path, body, hdr)
}

func (e *Env) Refresh(clientID, rt string) *httptest.ResponseRecorder {
	return e.Post(TokenPath, url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {rt}})
}

// ToolNames is the set of tools a tools/list answer names.
func ToolNames(t *testing.T, rec *httptest.ResponseRecorder) map[string]bool {
	t.Helper()
	var out struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", rec.Code, rec.Body)
	}
	names := map[string]bool{}
	for _, tl := range out.Result.Tools {
		names[tl.Name] = true
	}
	return names
}
