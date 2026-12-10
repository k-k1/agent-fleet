package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// confirmWhileBlocked starts a confirmation of issuer while a request to the authorization server
// is held, and fails the test if it lands before release is closed. It returns the
// confirmation's result once it has.
func confirmWhileBlocked(t *testing.T, id, issuer string, release chan struct{}) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := ConfirmCatalogIssuer(context.Background(), id, issuer)
		done <- err
	}()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("the confirmation landed while the request was out: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	return <-done
}

// hold makes the first call block until release is closed, after closing entered.
func hold(entered, release chan struct{}) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
}

// A registration checked against the recorded issuer is sent before any confirmation lands; the
// sign-in it served is then refused when it would be stored.
func TestConfirmWaitsForARegistrationInFlight(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f, g := newASFake(t, nil), newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	entered, release := make(chan struct{}), make(chan struct{})
	f.regHook = hold(entered, release)
	started := make(chan error, 1)
	go func() {
		_, err := StartOAuth(context.Background(), id, startReq(nil))
		started <- err
	}()
	<-entered
	f.mu.Lock()
	f.authServers = []string{g.url("")}
	f.mu.Unlock()
	if err := confirmWhileBlocked(t, id, g.url(""), release); err != nil {
		t.Fatal(err)
	}
	wantCode(t, <-started, OAuthErrCatalogIssuerChanged)
	if n := pendingAuthCount(); n != 0 {
		t.Errorf("%d sign-ins kept after the confirmation", n)
	}
}

// A code exchange checked against the recorded issuer runs before any confirmation lands; its
// tokens are then revoked rather than stored.
func TestConfirmWaitsForACodeExchangeInFlight(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f, g := newASFake(t, nil), newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	req := startReq(nil)
	mustStart(t, id, req)
	entered, release := make(chan struct{}), make(chan struct{})
	block := hold(entered, release)
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		block()
		return 200, fmt.Sprintf(`{"access_token":"at-%d","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-%d"}`, n, n)
	}
	completed := make(chan error, 1)
	go func() {
		_, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
		completed <- err
	}()
	<-entered
	f.mu.Lock()
	f.authServers = []string{g.url("")}
	f.mu.Unlock()
	if err := confirmWhileBlocked(t, id, g.url(""), release); err != nil {
		t.Fatal(err)
	}
	wantCode(t, <-completed, OAuthErrStateMismatch)
	if st, _ := secrets.Load(); len(st.MCPOAuth) != 0 {
		t.Errorf("a grant at the old issuer was stored: %+v", st.MCPOAuth)
	}
	f.mu.Lock()
	revoked := len(f.revokes)
	f.mu.Unlock()
	if revoked != 1 {
		t.Errorf("%d revocations of the unstored tokens, want 1", revoked)
	}
}

// A renewal reads the grant again and spends its refresh token before any confirmation lands;
// the confirmation then removes the renewed grant.
func TestConfirmWaitsForARenewalInFlight(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f, g := newASFake(t, nil), newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{{ServerID: id, Issuer: f.url(""), Registration: OAuthRegDCR, ClientID: "c",
			TokenAuth: "none", TokenEndpoint: f.url("/token"), Resource: f.url("/mcp"), AccessToken: "at-old",
			RefreshToken: "rt-old", ExpiresAt: 1, ConnectedAt: 1}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	block := hold(entered, release)
	f.tokenReply = func(n int, _ url.Values) (int, string) {
		block()
		return 200, fmt.Sprintf(`{"access_token":"at-%d","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-%d"}`, n, n)
	}
	renewed := make(chan error, 1)
	go func() {
		_, _, _, err := refreshGrantGen(context.Background(), id, "")
		renewed <- err
	}()
	<-entered
	f.mu.Lock()
	f.authServers = []string{g.url("")}
	f.mu.Unlock()
	if err := confirmWhileBlocked(t, id, g.url(""), release); err != nil {
		t.Fatal(err)
	}
	<-renewed
	if st, _ := secrets.Load(); len(st.MCPOAuth) != 0 {
		t.Errorf("the old issuer's renewed grant survived the confirmation: %+v", st.MCPOAuth)
	}
}

// switchable is a remote server that is public until protected is set, then challenges every
// request with metadata naming as's issuer.
type switchable struct {
	srv       *httptest.Server
	protected atomic.Bool
}

func newSwitchable(t *testing.T, as *asFake) *switchable {
	t.Helper()
	s := &switchable{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/prm" && s.protected.Load():
			writeTestJSON(w, map[string]any{"resource": s.srv.URL + "/mcp", "authorization_servers": []string{as.url("")}})
		case r.URL.Path != "/mcp" || r.Method != http.MethodPost:
			http.NotFound(w, r)
		case s.protected.Load():
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.srv.URL+`/prm"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		default:
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&m)
			result := `{"tools":[]}`
			if m.Method == "server/discover" {
				result = `{"resultType":"complete","supportedVersions":["` + ProtocolVersion + `"]}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":`+result+`}`)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// The way from a public catalog server to one that signs in: added with no OAuth, it later
// challenges; the sign-in stops naming the issuer, the member confirms it, and the definition
// becomes an OAuth one that signs in there. Its static headers go with the move.
func TestCatalogNoOAuthServerTakesUpOAuth(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	s := newSwitchable(t, f)
	res, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "public", Transport: TransportHTTP, URL: s.srv.URL + "/mcp", Enabled: true,
			Headers: map[string]string{"X-Key": "k"}},
		Ref: catalogRef(s.srv.URL + "/mcp"),
	})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Server.ID
	if res.Server.Auth != "" || !res.Server.CatalogRef.NoOAuth {
		t.Fatalf("added as %q %+v", res.Server.Auth, res.Server.CatalogRef)
	}
	s.protected.Store(true)
	_, err = StartOAuth(context.Background(), id, startReq(nil))
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerChanged || oe.Issuer != f.url("") {
		t.Fatalf("start on the now protected server = %v", err)
	}
	if len(f.regs) != 0 {
		t.Errorf("%d registrations before the confirmation", len(f.regs))
	}
	out, err := ConfirmCatalogIssuer(context.Background(), id, f.url(""))
	if err != nil {
		t.Fatal(err)
	}
	if out.Auth != AuthOAuth || out.CatalogRef.NoOAuth || out.CatalogRef.Issuer != f.url("") || len(out.Headers) != 0 {
		t.Errorf("after the confirmation: auth %q ref %+v headers %v", out.Auth, out.CatalogRef, out.Headers)
	}
	req := startReq(nil)
	mustStart(t, id, req)
	if _, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if currentGrant(id) == nil {
		t.Error("no grant after signing in at the confirmed issuer")
	}
}

// A legacy server whose initialize is public and whose session-bound requests challenge: the
// sign-in finds that challenge as the connection test does.
func TestSignInFindsALegacySessionChallenge(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/meta/prm" {
			writeTestJSON(w, map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{f.url("")}})
			return
		}
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		switch m.Method {
		case "server/discover":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"error":{"code":-32601,"message":"Method not found"}}`)
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"protocolVersion":"`+ProtocolVersionLegacy+`","serverInfo":{"name":"legacy","version":"1"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+srv.URL+`/meta/prm"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	if res := Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: srv.URL + "/mcp", Enabled: true}); res.OAuthCheck != OAuthCheckIssuer {
		t.Fatalf("fixture: the test finds %q", res.OAuthCheck)
	}
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: srv.URL + "/mcp", Issuer: f.url("")}
	d, err := create(ServerDef{Name: "legacy", Transport: TransportHTTP, URL: ref.URL, Auth: AuthOAuth, Enabled: true, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := StartOAuth(context.Background(), d.ID, startReq(nil)); err != nil || res.Issuer != f.url("") {
		t.Errorf("start = %+v %v", res, err)
	}
	if _, err := ConfirmCatalogIssuer(context.Background(), d.ID, f.url("")); err != nil {
		t.Errorf("confirm = %v", err)
	}
}

// A catalog definition's registration, code exchange and renewal go out under the catalog's
// address rule: an endpoint inside the workspace's network is refused when it is dialled.
func TestCatalogOAuthRequestsKeepTheAddressRule(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	const inside = "https://10.255.255.1"
	refusedBy := func(name string, run func()) {
		t.Helper()
		before := catalogRefused.Load()
		run()
		if catalogRefused.Load() == before {
			t.Errorf("%s: nothing was refused", name)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	reg := newASFake(t, map[string]any{"registration_endpoint": inside + "/register"})
	refusedBy("registration", func() {
		if _, err := StartOAuth(ctx, catalogServer(t, reg, reg.url(""), false), startReq(nil)); err == nil {
			t.Error("a sign-in registered at an address inside")
		}
	})

	tok := newASFake(t, map[string]any{"token_endpoint": inside + "/token"})
	id := catalogServer(t, tok, tok.url(""), false)
	req := startReq(nil)
	mustStart(t, id, req)
	refusedBy("code exchange", func() {
		if _, err := CompleteOAuth(ctx, id, CompleteRequest{State: req.State, Code: "c", Iss: tok.url("")}); err == nil {
			t.Error("a code was exchanged at an address inside")
		}
	})

	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{{ServerID: id, Issuer: tok.url(""), Registration: OAuthRegDCR, ClientID: "c",
			TokenAuth: "none", TokenEndpoint: inside + "/token", Resource: tok.url("/mcp"), AccessToken: "at-old",
			RefreshToken: "rt-old", ExpiresAt: 1, ConnectedAt: 1}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refusedBy("renewal", func() {
		if _, _, _, err := refreshGrantGen(ctx, id, ""); err == nil {
			t.Error("a renewal went to an address inside")
		}
	})
}

// Only a request the proxy was chosen for skips the address rule: a direct request to the
// proxy's own address is refused like any other.
func TestCatalogProxyExceptionOnlyForProxiedRequests(t *testing.T) {
	var proxied atomic.Int32
	px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(px.Close)
	pxURL, _ := url.Parse(px.URL)
	old := catalogProxy
	catalogProxy = func() func(*url.URL) (*url.URL, error) {
		return func(u *url.URL) (*url.URL, error) {
			if u.Hostname() == "public.example" {
				return pxURL, nil
			}
			return nil, nil
		}
	}
	t.Cleanup(func() { catalogProxy = old })
	SetCatalogAllowLocal(false)
	t.Cleanup(func() { SetCatalogAllowLocal(true) })

	c := &http.Client{Transport: catalogTransport(nil)}
	resp, err := c.Get("http://public.example/mcp")
	if err != nil {
		t.Fatalf("through the proxy: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot || proxied.Load() != 1 {
		t.Fatalf("through the proxy: %d, %d proxied", resp.StatusCode, proxied.Load())
	}
	if _, err := c.Get(px.URL + "/direct"); !errors.Is(err, errCatalogAddress) {
		t.Errorf("a direct request to the proxy's address = %v", err)
	}
	if proxied.Load() != 1 {
		t.Errorf("the direct request reached the proxy's address")
	}
}

// The record of catalog definitions only ever loses an id after the store has been written:
// a failed removal or re-pointing leaves it, so the definition still fails closed after an older
// Agent's rewrite. A lost definition re-pointed on purpose becomes plain; an unreadable record is
// not written over.
func TestCatalogRecordFailsClosed(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	real := updateSecrets
	updateSecrets = func(func(*secrets.Data) error) error { return errors.New("disk full") }
	if err := Delete(id); err == nil {
		t.Fatal("delete succeeded on a failing store")
	}
	d, _ := Get(id)
	d.URL = f.url("/elsewhere")
	if _, err := Update(id, d); err == nil {
		t.Fatal("edit succeeded on a failing store")
	}
	updateSecrets = real
	if !catalogListed(id) {
		t.Fatal("a failed write removed the record")
	}

	// Lost, then re-pointed on purpose.
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCP {
			s.MCP[i].CatalogRef = nil
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, _ = Get(id)
	if !catalogRefLost(d) {
		t.Fatalf("fixture: %+v", d.CatalogRef)
	}
	d.CatalogRef = nil
	d.URL = f.url("/elsewhere")
	if _, err := Update(id, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(id); got.CatalogRef != nil || catalogListed(id) {
		t.Errorf("a lost definition re-pointed on purpose still reads as %+v", got.CatalogRef)
	}

	// An unreadable record refuses a catalog add and is left as it is.
	if err := os.WriteFile(catalogIDsPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newGoogleFake(t)
	g.prm = ""
	if _, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "added", Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true},
		Ref: catalogRef(g.url("/mcp")),
	}); err == nil {
		t.Error("a catalog add went through with an unreadable record")
	}
	if b, _ := os.ReadFile(catalogIDsPath()); string(b) != "{not json" {
		t.Errorf("the unreadable record was written over: %q", b)
	}
}

func catalogListed(id string) bool {
	ids, _ := loadCatalogIDs()
	return ids[id]
}

// A confirmation that moves the issuer away and back while a code exchange has returned but its
// grant is not stored yet still ends that sign-in: the issuer reads the same, the generation does
// not.
func TestCatalogSignInEndsOnAConfirmationRoundTrip(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f, g := newASFake(t, nil), newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	req := startReq(nil)
	mustStart(t, id, req)
	completeAfterExchange = func() {
		completeAfterExchange = func() {}
		for _, as := range []*asFake{g, f} {
			f.mu.Lock()
			f.authServers = []string{as.url("")}
			f.mu.Unlock()
			if _, err := ConfirmCatalogIssuer(context.Background(), id, as.url("")); err != nil {
				t.Errorf("confirm %s: %v", as.url(""), err)
			}
		}
	}
	t.Cleanup(func() { completeAfterExchange = func() {} })
	_, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if gr := currentGrant(id); gr != nil {
		t.Errorf("a grant from before the confirmations was stored: %+v", gr)
	}
	f.mu.Lock()
	revoked := len(f.revokes)
	f.mu.Unlock()
	if revoked != 1 {
		t.Errorf("%d revocations of the unstored tokens, want 1", revoked)
	}
}

// With the record unreadable, a remote definition that has no reference may be a catalog one an
// older Agent rewrote: it is held as lost (no sign-in, no grant, not handed to a session) until
// the record can be read.
func TestUnreadableRecordHoldsUnreferencedRemotes(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	_ = newRelayEnv(t, up)
	resetOAuthState(t)
	f := newASFake(t, nil)
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/mcp", Version: "1", URL: f.url("/mcp"), Issuer: f.url("")}
	d, err := create(ServerDef{Name: "rewritten", Transport: TransportHTTP, URL: f.url("/mcp"), Auth: AuthOAuth,
		Enabled: true, Targets: Targets{Session: true}, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	plantGrant(t, d.ID, f.url(""), f.url("/mcp"))
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCP {
			s.MCP[i].CatalogRef = nil
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A record that does not parse, and JSON that parses but holds no list of ids, alike.
	for _, payload := range []string{"{not json", "null", "{}", `{"ids":null}`} {
		if err := os.WriteFile(catalogIDsPath(), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Get(d.ID)
		if err != nil || !catalogRefLost(got) {
			t.Errorf("%s: get = %+v %v, want it held as lost", payload, got.CatalogRef, err)
			continue
		}
		if gr := currentGrant(d.ID); gr != nil {
			t.Errorf("%s: a grant applies: %+v", payload, gr)
		}
		_, err = StartOAuth(context.Background(), d.ID, startReq(nil))
		wantCode(t, err, OAuthErrCatalogRefLost)
		defs, err := ForSession(session.KindClaude)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range defs {
			if s.ID == d.ID {
				t.Errorf("%s: handed to a session: %+v", payload, s)
			}
		}
		if err := markCatalogID("mcp-other"); err == nil {
			t.Errorf("%s: a record without ids took a new id", payload)
		}
		if b, _ := os.ReadFile(catalogIDsPath()); string(b) != payload {
			t.Errorf("%s: the record was written over: %q", payload, b)
		}
	}
}

// legacySessionServer is a legacy server whose initialize and first tools/list answer and whose
// later session-bound tools/list answers 401 with challenge.
func legacySessionServer(t *testing.T, challenge func(base string) string, extra http.HandlerFunc) *httptest.Server {
	t.Helper()
	var lists atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			if extra != nil {
				extra(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		switch m.Method {
		case "server/discover":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"error":{"code":-32601,"message":"Method not found"}}`)
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"protocolVersion":"`+ProtocolVersionLegacy+`","serverInfo":{"name":"legacy","version":"1"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			if lists.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"tools":[{"name":"t"}]}}`)
				return
			}
			w.Header().Set("WWW-Authenticate", challenge(srv.URL))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A legacy server that lists its tools once and challenges the session's later requests is
// protected: the test reports its issuer, and a challenge it cannot read leaves OAuth unsettled
// rather than "none".
func TestLegacySessionChallengeAfterAFirstListing(t *testing.T) {
	f := newASFake(t, nil)
	var srv *httptest.Server
	srv = legacySessionServer(t, func(base string) string { return `Bearer resource_metadata="` + base + `/meta/prm"` },
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/meta/prm" {
				writeTestJSON(w, map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{f.url("")}})
				return
			}
			http.NotFound(w, r)
		})
	res := Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: srv.URL + "/mcp", Enabled: true})
	if res.OAuthCheck != OAuthCheckIssuer || res.OAuth == nil || res.OAuth.Selected != f.url("") {
		t.Errorf("with metadata: %q %+v", res.OAuthCheck, res.OAuth)
	}

	bare := legacySessionServer(t, func(string) string { return "Bearer" }, nil)
	res = Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: bare.URL + "/mcp", Enabled: true})
	if res.OAuthCheck == OAuthCheckNone {
		t.Errorf("an unreadable session challenge settled OAuth as none: %+v", res)
	}
}

// A catalog definition re-pointed or taken off OAuth through the edit form loses its grant in the
// edit's own store write. Whether or not the edit's revocation got through, a disconnect or a
// renewal that follows finds no grant to send out under the plain definition.
func TestCatalogEditEndsTheSignInInTheSameWrite(t *testing.T) {
	for name, change := range map[string]func(d *ServerDef, f *asFake){
		"url":  func(d *ServerDef, f *asFake) { d.URL = f.url("/moved") },
		"auth": func(d *ServerDef, _ *asFake) { d.Auth = "" },
	} {
		t.Run(name, func(t *testing.T) {
			withTempHome(t)
			resetOAuthState(t)
			f := newASFake(t, nil)
			var outbound atomic.Int32
			inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { outbound.Add(1) }))
			t.Cleanup(inside.Close)
			id := catalogServer(t, f, f.url(""), false)
			if err := secrets.Update(func(s *secrets.Data) error {
				s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: id, Issuer: f.url(""), Registration: OAuthRegDCR,
					ClientID: "c", TokenAuth: "none", TokenEndpoint: inside.URL + "/token", RevocationEndpoint: inside.URL + "/revoke",
					Resource: f.url("/mcp"), AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1, ConnectedAt: 1})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// The grant's endpoints are "inside" from here on: the edit's own revocation is refused.
			SetCatalogAllowLocal(false)
			t.Cleanup(func() { SetCatalogAllowLocal(true) })
			d, _ := Get(id)
			change(&d, f)
			refused := catalogRefused.Load()
			if _, err := Update(id, d); err != nil {
				t.Fatal(err)
			}
			if catalogRefused.Load() == refused {
				t.Error("the edit's revocation was not sent under the catalog's rules")
			}
			if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
				t.Errorf("the grant outlived the edit's write: %+v", s.MCPOAuth)
			}
			_, _ = DisconnectOAuth(context.Background(), id)
			_, _, _, _ = refreshGrantGen(context.Background(), id, "")
			if n := outbound.Load(); n != 0 {
				t.Errorf("%d requests reached the old grant's endpoints without the catalog's rules", n)
			}
		})
	}
}

// An authorization server without a usable token endpoint cannot be signed in to: the catalog add
// does not store a definition it would have to sign in to, and a confirmation does not record it.
func TestCatalogRefusesAnIssuerWithoutEndpoints(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, map[string]any{"token_endpoint": nil})
	_, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "no-token", Transport: TransportHTTP, URL: f.url("/mcp"), Enabled: true},
		Ref: catalogRef(f.url("/mcp")),
	})
	var ce *CatalogError
	if !errors.As(err, &ce) || ce.Code != OAuthErrEndpoints || ce.Issuer != f.url("") {
		t.Errorf("add = %v", err)
	}
	if got := storedMCP(t); len(got) != 0 {
		t.Errorf("stored = %+v", got)
	}
	id := catalogServer(t, f, "", true)
	_, err = ConfirmCatalogIssuer(context.Background(), id, f.url(""))
	wantCode(t, err, OAuthErrEndpoints)
	if d, _ := Get(id); !d.CatalogRef.NoOAuth || d.CatalogRef.Issuer != "" {
		t.Errorf("recorded = %+v", d.CatalogRef)
	}
}

// A renewal the AS answered but whose write failed leaves the live refresh token in memory only.
// An edit that ends the catalog grant revokes that one, not the spent token in the store, and
// leaves no rotation behind.
func TestCatalogEditRevokesTheRotatedToken(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = []secrets.MCPOAuthGrant{{ServerID: id, Issuer: f.url(""), Registration: OAuthRegDCR, ClientID: "c",
			TokenAuth: "none", TokenEndpoint: f.url("/token"), RevocationEndpoint: f.url("/revoke"), Resource: f.url("/mcp"),
			AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 1, ConnectedAt: 1}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.tokenReply = func(int, url.Values) (int, string) {
		return 200, `{"access_token":"at-live","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-live"}`
	}
	real := updateSecrets
	updateSecrets = func(func(*secrets.Data) error) error { return errors.New("disk full") }
	_, _, _, err := refreshGrantGen(context.Background(), id, "")
	updateSecrets = real
	if err == nil {
		t.Fatal("fixture: the renewal's write did not fail")
	}
	rotatedMu.Lock()
	held := len(rotated)
	rotatedMu.Unlock()
	if held != 1 {
		t.Fatalf("fixture: %d rotations held", held)
	}
	d, _ := Get(id)
	d.URL = f.url("/moved")
	if _, err := Update(id, d); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var tokens []string
	for _, v := range f.revokes {
		tokens = append(tokens, v.Get("token"))
	}
	f.mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "rt-live" {
		t.Errorf("revoked %v, want the live refresh token only", tokens)
	}
	rotatedMu.Lock()
	held = len(rotated)
	rotatedMu.Unlock()
	if held != 0 {
		t.Errorf("%d rotations left after the grant ended", held)
	}
}
