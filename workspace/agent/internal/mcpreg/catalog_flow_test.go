package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func plantGrant(t *testing.T, id, issuer, resource string) {
	t.Helper()
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: id, Issuer: issuer, Registration: OAuthRegDCR,
			ClientID: "c", TokenAuth: "none", TokenEndpoint: issuer + "/token", Resource: resource,
			AccessToken: "at-old", RefreshToken: "rt-old", ConnectedAt: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A confirmation moves the definition's sign-in to the new issuer: a sign-in opened at the old
// one never spends its code, the old issuer's grant is gone, and one written back later is not
// used. The sign-in then starts at the new issuer.
func TestConfirmEndsTheOldIssuersSignIns(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil) // the server and the issuer it records
	g := newASFake(t, nil) // the issuer it moves to
	id := catalogServer(t, f, f.url(""), false)
	req := startReq(nil)
	mustStart(t, id, req)
	plantGrant(t, id, f.url(""), f.url("/mcp"))
	if currentGrant(id) == nil {
		t.Fatal("fixture: the old issuer's grant does not apply before the confirmation")
	}

	f.mu.Lock()
	f.authServers = []string{g.url("")}
	f.mu.Unlock()
	if _, err := ConfirmCatalogIssuer(context.Background(), id, g.url("")); err != nil {
		t.Fatal(err)
	}
	if st, _ := secrets.Load(); len(st.MCPOAuth) != 0 {
		t.Errorf("the old issuer's grant survived the confirmation: %+v", st.MCPOAuth)
	}
	_, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	var oe *OAuthError
	if !errors.As(err, &oe) || (oe.Code != OAuthErrStateMismatch && oe.Code != OAuthErrStateUnknown) {
		t.Errorf("callback at the old issuer = %v", err)
	}
	if n := f.tokenCount(); n != 0 {
		t.Errorf("the old issuer was asked for %d tokens after the confirmation", n)
	}
	plantGrant(t, id, f.url(""), f.url("/mcp"))
	if gr := currentGrant(id); gr != nil {
		t.Errorf("a grant at the old issuer applies again: %+v", gr)
	}
	if res, err := StartOAuth(context.Background(), id, startReq(nil)); err != nil || res.Issuer != g.url("") {
		t.Errorf("start after confirming = %+v %v", res, err)
	}
}

// The callback is checked against the recorded issuer before the code is spent, whatever ended
// or did not end the stored sign-in.
func TestCatalogCallbackChecksTheIssuerBeforeTheExchange(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	req := startReq(nil)
	mustStart(t, id, req)
	// Recorded elsewhere behind the sign-in's back (the pending entry is not dropped).
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCP {
			if s.MCP[i].ID == id {
				r := *s.MCP[i].CatalogRef
				r.Issuer = "https://as.other.example"
				s.MCP[i].CatalogRef = &r
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := CompleteOAuth(context.Background(), id, CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	wantCode(t, err, OAuthErrStateMismatch)
	if n := f.tokenCount(); n != 0 {
		t.Errorf("%d token requests for a sign-in at an issuer no longer recorded", n)
	}
}

// Definition writes read and write in one transaction: a toggle or an edit never puts back the
// reference as it was before a confirmation that landed in between.
func TestDefinitionWritesKeepAConfirmationMadeMeanwhile(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	real := updateSecrets
	for name, write := range map[string]func() error{
		"toggle": func() error { return SetEnabled(id, false) },
		"edit": func() error {
			d, _ := Get(id)
			d.TimeoutMS = 4321
			_, err := Update(id, d)
			return err
		},
	} {
		confirmed := "https://confirmed.example/" + name
		var once sync.Once
		updateSecrets = func(fn func(*secrets.Data) error) error {
			once.Do(func() {
				_ = real(func(s *secrets.Data) error {
					for i := range s.MCP {
						if s.MCP[i].ID == id {
							r := *s.MCP[i].CatalogRef
							r.Issuer = confirmed
							s.MCP[i].CatalogRef = &r
						}
					}
					return nil
				})
			})
			return real(fn)
		}
		if err := write(); err != nil {
			t.Fatal(err)
		}
		updateSecrets = real
		if got, _ := Get(id); got.CatalogRef == nil || got.CatalogRef.Issuer != confirmed {
			t.Errorf("%s undid the confirmation: %+v", name, got.CatalogRef)
		}
	}
}

// A confirmation records only on the version of the definition its discovery ran on: one that
// changed meanwhile (another confirmation) is not overwritten.
func TestConfirmRefusesADefinitionChangedDuringDiscovery(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, "https://as.old.example", false)
	f.asFails = func(n int) bool {
		if n == 1 {
			_ = secrets.Update(func(s *secrets.Data) error {
				for i := range s.MCP {
					if s.MCP[i].ID == id {
						r := *s.MCP[i].CatalogRef
						r.Issuer = "https://as.meanwhile.example"
						s.MCP[i].CatalogRef = &r
						s.MCP[i].UpdatedAt++
					}
				}
				return nil
			})
		}
		return false
	}
	_, err := ConfirmCatalogIssuer(context.Background(), id, f.url(""))
	wantCode(t, err, OAuthErrStateMismatch)
	if got, _ := Get(id); got.CatalogRef.Issuer != "https://as.meanwhile.example" {
		t.Errorf("the confirmation overwrote a change made during its discovery: %q", got.CatalogRef.Issuer)
	}
}

// The confirmation's refusals: a plain definition is a conflict, a discovery that got no answer
// is a failure, and one that answered with no issuer (or another) says the confirmed one is stale.
func TestConfirmRefusals(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	_, err := ConfirmCatalogIssuer(context.Background(), registerServer(t, f), f.url(""))
	var oe *OAuthError
	if !errors.As(err, &oe) || oe.Code != OAuthErrNotCatalog || oe.Status != http.StatusConflict {
		t.Errorf("plain definition = %v", err)
	}

	id := catalogServer(t, f, f.url(""), false)
	f.mu.Lock()
	f.authServers = []string{}
	f.mu.Unlock()
	_, err = ConfirmCatalogIssuer(context.Background(), id, f.url(""))
	if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerStale || oe.Status != http.StatusConflict || oe.Issuer != "" {
		t.Errorf("discovery answered with no issuer = %v", err)
	}

	broken := newOAuthFake(t)
	broken.challenge = `Bearer resource_metadata="%PRM%"`
	broken.raw["/prm"] = "not json"
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: broken.url("/mcp"), Issuer: "https://as.example"}
	d, err := create(ServerDef{Name: "broken", Transport: TransportHTTP, URL: ref.URL, Auth: AuthOAuth, Enabled: true, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ConfirmCatalogIssuer(context.Background(), d.ID, "https://as.example")
	if !errors.As(err, &oe) || oe.Code != OAuthErrDiscovery || oe.Status != http.StatusUnprocessableEntity {
		t.Errorf("discovery that got no answer = %v", err)
	}
}

// A server found to sign in through OAuth is stored as an OAuth definition even when it lists
// tools to anyone: a session reaches it only through the relay, never at its own URL.
func TestCatalogCreateWithAnIssuerIsAlwaysSignedInThroughTheAgent(t *testing.T) {
	withTempHome(t)
	g := newGoogleFake(t) // public tools/list, metadata naming an issuer
	res, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "public-oauth", Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true, Targets: Targets{Session: true}},
		Ref: catalogRef(g.url("/mcp")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Probe.OK || res.Server.Auth != AuthOAuth || res.Server.CatalogRef.Issuer == "" {
		t.Fatalf("probe ok %v auth %q ref %+v", res.Probe.OK, res.Server.Auth, res.Server.CatalogRef)
	}
	defs, err := ForSession(session.KindClaude)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.ID == res.Server.ID {
			t.Errorf("handed to a session without a sign-in: %+v", d)
		}
	}
}

// A catalog definition the add found no OAuth for reaches a session only through the relay,
// which sends its static headers and never passes a later challenge on.
func TestCatalogOpenDefinitionOnlyThroughTheRelay(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="http://127.0.0.1:1/prm"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	e := newRelayEnv(t, up)
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/open", Version: "1", URL: up.srv.URL + "/open", NoOAuth: true}
	d, err := create(ServerDef{Name: "open", Transport: TransportHTTP, URL: ref.URL, Enabled: true,
		Headers: map[string]string{"X-Key": "static"}, Targets: Targets{Session: true}, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	defs, err := ForSession(session.KindClaude)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range defs {
		if s.ID != d.ID {
			continue
		}
		found = true
		if strings.Contains(s.URL, up.srv.URL) || s.Headers["X-Key"] != "" || s.Headers[RelayKeyHeader] == "" {
			t.Errorf("handed out as %s %v, want the relay URL and key only", s.URL, s.Headers)
		}
	}
	if !found {
		t.Fatal("the open catalog definition is not handed to a session")
	}

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	resp := e.do(http.MethodPost, relayPathPrefix+d.ID, strings.NewReader(body), map[string]string{"Authorization": "Bearer cli-own"})
	readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first call = %d", resp.StatusCode)
	}
	if h := up.at(0).Header; h.Get("X-Key") != "static" || h.Get("Authorization") != "" {
		t.Errorf("upstream saw X-Key %q Authorization %q", h.Get("X-Key"), h.Get("Authorization"))
	}
	resp = e.do(http.MethodPost, relayPathPrefix+d.ID, strings.NewReader(body), nil)
	text := readAll(t, resp)
	if resp.StatusCode == http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "" || !strings.Contains(text, "confirm") {
		t.Errorf("a later 401 reached the CLI as %d %q %s", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), text)
	}
}

// statelessServer answers server/discover, and tools/list with list, with no OAuth metadata.
func statelessServer(t *testing.T, list func(w http.ResponseWriter, id json.RawMessage)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Method == "server/discover" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"resultType":"complete","supportedVersions":["`+ProtocolVersion+`"]}}`)
			return
		}
		list(w, m.ID)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp"
}

// Only a real tools/list answer (the request's id, a tools array) settles "no OAuth".
func TestOAuthCheckNoneNeedsARealToolList(t *testing.T) {
	answer := func(body string) func(w http.ResponseWriter, id json.RawMessage) {
		return func(w http.ResponseWriter, id json.RawMessage) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "%ID%", string(id)))
		}
	}
	for name, c := range map[string]struct {
		list func(w http.ResponseWriter, id json.RawMessage)
		want string
	}{
		"tools array":     {answer(`{"jsonrpc":"2.0","id":%ID%,"result":{"tools":[]}}`), OAuthCheckNone},
		"empty 200":       {func(w http.ResponseWriter, _ json.RawMessage) { w.WriteHeader(http.StatusOK) }, OAuthCheckInconclusive},
		"202":             {func(w http.ResponseWriter, _ json.RawMessage) { w.WriteHeader(http.StatusAccepted) }, OAuthCheckInconclusive},
		"no tools field":  {answer(`{"jsonrpc":"2.0","id":%ID%,"result":{}}`), OAuthCheckInconclusive},
		"tools not array": {answer(`{"jsonrpc":"2.0","id":%ID%,"result":{"tools":{}}}`), OAuthCheckInconclusive},
		"another id":      {answer(`{"jsonrpc":"2.0","id":99,"result":{"tools":[]}}`), OAuthCheckInconclusive},
	} {
		res := Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: statelessServer(t, c.list), Enabled: true})
		if res.OAuthCheck != c.want {
			t.Errorf("%s: check %q (ok %v), want %q", name, res.OAuthCheck, res.OK, c.want)
		}
	}
}

// A metadata document for another resource does not end the lookup: the root document for this
// one, further down the list, is found.
func TestPublicLookupSkipsAnotherResourcesDocument(t *testing.T) {
	g := newGoogleFake(t)
	mine := g.prm
	g.prm = strings.Replace(mine, `"resource": "`+g.url("/mcp")+`"`, `"resource": "`+g.url("/private")+`"`, 1)
	if g.prm == mine {
		t.Fatal("fixture rewrite did not apply")
	}
	g.rootPRM = mine
	res := Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true})
	if res.OAuthCheck != OAuthCheckIssuer || res.OAuth == nil || res.OAuth.Selected == "" {
		t.Errorf("check %q oauth %+v, want the root document's issuer", res.OAuthCheck, res.OAuth)
	}
}

// A 401 with no challenge is an OAuth server when its well-known metadata says so; without
// any, it stays inconclusive (TestProbeOAuthCheck).
func TestPlain401WithWellKnownMetadataIsAnIssuer(t *testing.T) {
	f := newOAuthFake(t)
	f.docs["/.well-known/oauth-protected-resource/mcp"] = f.prm(f.url(""))
	f.docs["/.well-known/oauth-authorization-server"] = asDoc(f.url(""), nil)
	res := Probe(context.Background(), ServerDef{Transport: TransportHTTP, URL: f.url("/mcp"), Enabled: true})
	if res.OAuthCheck != OAuthCheckIssuer || res.OAuth == nil || res.OAuth.Selected != f.url("") {
		t.Errorf("check %q oauth %+v", res.OAuthCheck, res.OAuth)
	}
}

// Sign-in and confirmation find the challenge where the test does: a server whose
// server/discover is public and whose tools/list challenges, naming metadata at a URL no
// well-known lookup would try.
func TestSignInFindsALaterChallenge(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&m)
			if m.Method == "server/discover" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{"resultType":"complete","supportedVersions":["`+ProtocolVersion+`"]}}`)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+srv.URL+`/meta/prm"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/meta/prm":
			writeTestJSON(w, map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{f.url("")}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: srv.URL + "/mcp", Issuer: f.url("")}
	d, err := create(ServerDef{Name: "later", Transport: TransportHTTP, URL: ref.URL, Auth: AuthOAuth, Enabled: true, CatalogRef: &ref})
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

func TestCatalogAddrBlocked(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "10.1.2.3": true, "172.16.0.1": true, "192.168.1.1": true, "169.254.169.254": true,
		"100.64.0.1": true, "0.0.0.0": true, "::1": true, "fe80::1": true, "fd00::1": true, "::ffff:127.0.0.1": true,
		"224.0.0.1": true, "8.8.8.8": false, "2001:4860:4860::8888": false, "1.1.1.1": false,
	} {
		if got := catalogAddrBlocked(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s blocked = %v, want %v", addr, got, want)
		}
	}
}

// The catalog's network rules: a local address is refused when the connection is made, and a
// redirect to another origin is not followed.
func TestCatalogNetRefusesLocalAddressesAndOtherOrigins(t *testing.T) {
	withTempHome(t)
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)
	jump := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(jump.Close)
	_, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "jump", Transport: TransportHTTP, URL: jump.URL + "/mcp", Enabled: true},
		Ref: catalogRef(jump.URL + "/mcp"),
	})
	var ce *CatalogError
	if !errors.As(err, &ce) || ce.Code != CatalogErrProbe {
		t.Errorf("redirecting server = %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the redirect to another origin was followed %d times", n)
	}

	SetCatalogAllowLocal(false)
	t.Cleanup(func() { SetCatalogAllowLocal(true) })
	g := newGoogleFake(t)
	_, err = CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "local", Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true},
		Ref: catalogRef(g.url("/mcp")),
	})
	if !errors.As(err, &ce) || ce.Code != CatalogErrProbe || ce.Probe == nil || !strings.Contains(ce.Probe.Error, "local or private") {
		t.Errorf("loopback server = %v", err)
	}
	g.mu.Lock()
	n := len(g.hits)
	g.mu.Unlock()
	if n != 0 {
		t.Errorf("the loopback server was reached %d times", n)
	}
	if got := storedMCP(t); len(got) != 0 {
		t.Errorf("stored %+v", got)
	}
}

// A definition that an older Agent rewrote without its reference fails closed: it is not handed
// to a session and not signed in to, an edit does not make it plain, and removing it clears the
// record.
func TestCatalogRefLostUnderAnOlderAgent(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	id := catalogServer(t, f, f.url(""), false)
	plantGrant(t, id, f.url(""), f.url("/mcp"))
	// What an older Agent's rewrite leaves: the row without the field it does not know.
	if err := secrets.Update(func(s *secrets.Data) error {
		for i := range s.MCP {
			s.MCP[i].CatalogRef = nil
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := Get(id)
	if err != nil || d.CatalogRef == nil || !d.CatalogRef.Lost {
		t.Fatalf("get = %+v %v, want the reference marked lost", d.CatalogRef, err)
	}
	if gr := currentGrant(id); gr != nil {
		t.Errorf("a grant applies to a definition that lost its reference: %+v", gr)
	}
	_, err = StartOAuth(context.Background(), id, startReq(nil))
	wantCode(t, err, OAuthErrCatalogRefLost)
	d.TimeoutMS = 4321
	if _, err := Update(id, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(id); got.CatalogRef == nil || !got.CatalogRef.Lost {
		t.Errorf("an edit made the definition plain: %+v", got.CatalogRef)
	}
	if s, _ := secrets.Load(); s.MCP[0].CatalogRef != nil {
		t.Errorf("the lost mark was stored: %+v", s.MCP[0].CatalogRef)
	}
	if err := Delete(id); err != nil {
		t.Fatal(err)
	}
	if catalogListed(id) {
		t.Error("removing the definition left its record")
	}

	// Re-pointed on purpose through the URL form: a plain definition from then on.
	id = catalogServer(t, f, f.url(""), false)
	d, _ = Get(id)
	d.URL = f.url("/elsewhere")
	if _, err := Update(id, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(id); got.CatalogRef != nil {
		t.Errorf("a re-pointed definition reads as %+v", got.CatalogRef)
	}
}

// A catalog add with static headers still looks for the server's OAuth metadata: one that
// publishes it as well is refused rather than stored as "no OAuth", and one that publishes none
// is stored as the header credential alone.
func TestCatalogCreateWithHeadersLooksForOAuthMetadata(t *testing.T) {
	withTempHome(t)
	g := newGoogleFake(t) // public tools/list, metadata naming an issuer
	_, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "hdr-oauth", Transport: TransportHTTP, URL: g.url("/mcp"), Enabled: true,
			Headers: map[string]string{"X-Key": "k"}, Targets: Targets{Session: true}},
		Ref: catalogRef(g.url("/mcp")),
	})
	var ce *CatalogError
	if !errors.As(err, &ce) || ce.Code != CatalogErrHeadersWithOAuth || ce.Probe == nil || ce.Probe.OAuthCheck != OAuthCheckIssuer {
		t.Fatalf("headers and OAuth metadata = %v", err)
	}
	reg, _ := Load()
	for _, d := range reg.Servers {
		if d.Origin == OriginUser {
			t.Errorf("stored %+v", d)
		}
	}

	url := statelessServer(t, func(w http.ResponseWriter, id json.RawMessage) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(id)+`,"result":{"tools":[]}}`)
	})
	res, err := CreateFromCatalog(context.Background(), CatalogRequest{
		Def: ServerDef{Name: "hdr-only", Transport: TransportHTTP, URL: url, Enabled: true,
			Headers: map[string]string{"X-Key": "k"}, Targets: Targets{Session: true}},
		Ref: catalogRef(url),
	})
	if err != nil || res.Probe.OAuthCheck != OAuthCheckNone || !res.Server.CatalogRef.NoOAuth {
		t.Fatalf("headers without metadata = %+v %v", res.Probe, err)
	}
}
