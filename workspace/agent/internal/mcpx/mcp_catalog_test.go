package mcpx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// publicMCP answers server/discover and tools/list to anyone and publishes no OAuth metadata.
func publicMCP(t *testing.T) *httptest.Server { return publicMCPTool(t, "t") }

// publicMCPTool is publicMCP listing one tool named tool.
func publicMCPTool(t *testing.T, tool string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{"resultType": "complete", "tools": []map[string]any{{"name": tool}}}
		if m.Method == "server/discover" {
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{mcpreg.ProtocolVersion}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// signed sends body to h behind memberorigin.Require, marked as the CP marks a member's request.
func signed(s *memberorigintest.Signer, h http.HandlerFunc, max int64, path, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if id != "" {
		r.SetPathValue("id", id)
	}
	s.Sign(r, []byte(body))
	w := httptest.NewRecorder()
	memberorigin.Require(max, h).ServeHTTP(w, r)
	return w
}

func catalogBody(url string) string {
	b, _ := json.Marshal(map[string]any{
		"def": map[string]any{"name": "from-catalog", "transport": "http", "url": url, "enabled": true,
			"headers": map[string]string{"X-Key": "secret-value"}},
		"ref": map[string]any{"registry": "https://registry.modelcontextprotocol.io", "name": "com.example/mcp",
			"version": "1.0.0", "remoteIndex": 0, "url": url},
	})
	return string(b)
}

// The add answers with the stored definition masked, the test and the hosts to allow; a refusal
// carries its code and the test the Control Plane shows the member.
func TestCatalogCreateRoute(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	catalogPost := func(body string) *httptest.ResponseRecorder {
		return signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", body)
	}
	srv := publicMCP(t)

	w := catalogPost(catalogBody(srv.URL + "/mcp"))
	var ok struct {
		Server struct {
			ID         string            `json:"id"`
			Headers    map[string]string `json:"headers"`
			CatalogRef *struct {
				Name    string `json:"name"`
				NoOAuth bool   `json:"noOAuth"`
				AddedAt int64  `json:"addedAt"`
			} `json:"catalogRef"`
		} `json:"server"`
		Probe       mcpreg.ProbeResult `json:"probe"`
		EgressHosts []string           `json:"egressHosts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ok); err != nil || w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	if ref := ok.Server.CatalogRef; ref == nil || ref.Name != "com.example/mcp" || !ref.NoOAuth || ref.AddedAt == 0 {
		t.Errorf("ref = %+v", ref)
	}
	if strings.Contains(w.Body.String(), "secret-value") || ok.Server.Headers["X-Key"] == "" {
		t.Errorf("the answer must carry the header masked: %v", ok.Server.Headers)
	}
	if !ok.Probe.OK || ok.Probe.OAuthCheck != mcpreg.OAuthCheckNone || len(ok.EgressHosts) != 1 || ok.EgressHosts[0] != "127.0.0.1" {
		t.Errorf("probe %+v egress %v", ok.Probe, ok.EgressHosts)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	t.Cleanup(down.Close)
	w = catalogPost(catalogBody(down.URL + "/mcp"))
	var refused struct {
		Error struct {
			Code  string              `json:"code"`
			Probe *mcpreg.ProbeResult `json:"probe"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &refused)
	if w.Code != http.StatusConflict || refused.Error.Code != mcpreg.CatalogErrProbe || refused.Error.Probe == nil ||
		refused.Error.Probe.OAuthCheck != mcpreg.OAuthCheckInconclusive {
		t.Errorf("inconclusive add = %d %s", w.Code, w.Body.String())
	}

	if w := catalogPost(`{"def":{"name":"x","transport":"http","url":"https://x.example/mcp"}}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), mcpreg.CatalogErrInvalid) {
		t.Errorf("no reference = %d %s", w.Code, w.Body.String())
	}

	w = signed(signer, HandleCatalogIssuer, CatalogIssuerMaxRequest, "/mcp-servers/catalog-issuer", "", `{"id":"mcp-nope","issuer":"https://as.example.com"}`)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "mcp_not_found") {
		t.Errorf("confirm on an unknown server = %d %s", w.Code, w.Body.String())
	}
	// The definition is named in the body, so a confirmation on the added one reaches its checks.
	w = signed(signer, HandleCatalogIssuer, CatalogIssuerMaxRequest, "/mcp-servers/catalog-issuer", "",
		`{"id":"`+ok.Server.ID+`","issuer":"not an issuer"}`)
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "mcp_not_found") {
		t.Errorf("confirm on the added server = %d %s", w.Code, w.Body.String())
	}
}

// Registered without the wrapper, the handlers still refuse an unmarked request.
func TestCatalogHandlersRefuseWithoutAMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, h := range map[string]http.HandlerFunc{"add": HandleServerCatalogCreate, "confirm": HandleCatalogIssuer, "probe": HandleCatalogProbe} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		h(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), memberorigin.CodeRequired) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

// Re-pointing a catalog definition through the edit form makes it plain, but the revocation of
// the grant it had still goes out under the catalog's network rules: the endpoint was found by
// way of a catalog entry.
func TestCatalogURLEditRevokesUnderTheCatalogRules(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	srv := publicMCP(t)
	w := signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(srv.URL+"/mcp"))
	var added struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &added); err != nil || w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	var revokes atomic.Int32
	rev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { revokes.Add(1) }))
	t.Cleanup(rev.Close)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: added.Server.ID, Issuer: "https://as.example.com",
			Resource: srv.URL + "/mcp", AccessToken: "at", RefreshToken: "rt", ClientID: "c", TokenAuth: "none",
			RevocationEndpoint: rev.URL + "/revoke"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// From here the address rule holds for loopback too: the revocation endpoint is "inside".
	mcpreg.SetCatalogAllowLocal(false)
	r := httptest.NewRequest(http.MethodPut, "/mcp-servers/"+added.Server.ID,
		strings.NewReader(`{"name":"from-catalog","transport":"http","url":"`+srv.URL+`/moved","enabled":true}`))
	r.SetPathValue("id", added.Server.ID)
	uw := httptest.NewRecorder()
	HandleServerUpdate(uw, r)
	if uw.Code != http.StatusOK {
		t.Fatalf("edit = %d %s", uw.Code, uw.Body.String())
	}
	if d, _ := mcpreg.Get(added.Server.ID); d.CatalogRef != nil {
		t.Fatalf("fixture: the edit kept the reference %+v", d.CatalogRef)
	}
	if n := revokes.Load(); n != 0 {
		t.Errorf("the old grant's revocation reached an address inside %d times", n)
	}
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
		t.Errorf("the grant outlived the edit: %+v", s.MCPOAuth)
	}
}

// A sign-in completed under the edited definition while the edit was still revoking the old
// grant survives the edit: the handler ends only what the edit ended.
func TestCatalogEditKeepsASignInCompletedMeanwhile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	srv := publicMCP(t)
	w := signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(srv.URL+"/mcp"))
	var added struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &added); err != nil || w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	id, moved := added.Server.ID, srv.URL+"/moved"
	var newRevokes atomic.Int32
	newAS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { newRevokes.Add(1) }))
	t.Cleanup(newAS.Close)
	entered, release := make(chan struct{}), make(chan struct{})
	oldAS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
	}))
	t.Cleanup(oldAS.Close)
	grant := func(resource, rt, revocation string) secrets.MCPOAuthGrant {
		return secrets.MCPOAuthGrant{ServerID: id, Issuer: "https://as.example.com", Resource: resource, AccessToken: "at-" + rt,
			RefreshToken: rt, ClientID: "c", TokenAuth: "none", RevocationEndpoint: revocation}
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, grant(srv.URL+"/mcp", "rt-old", oldAS.URL+"/revoke"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPut, "/mcp-servers/"+id,
			strings.NewReader(`{"name":"from-catalog","transport":"http","url":"`+moved+`","enabled":true}`))
		r.SetPathValue("id", id)
		uw := httptest.NewRecorder()
		HandleServerUpdate(uw, r)
		done <- uw.Code
	}()
	<-entered
	// The member signs in to the edited definition while the old grant's revocation is out.
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, grant(moved, "rt-new", newAS.URL+"/revoke"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("edit = %d", code)
	}
	s, _ := secrets.Load()
	if len(s.MCPOAuth) != 1 || s.MCPOAuth[0].RefreshToken != "rt-new" {
		t.Errorf("after the edit: %+v", s.MCPOAuth)
	}
	if n := newRevokes.Load(); n != 0 {
		t.Errorf("the new sign-in was revoked %d times", n)
	}
}

// An answer whose connection test would not fit is trimmed to the bound the Control Plane reads,
// keeping what the add is decided and shown by.
func TestCatalogAnswerFitsTheBound(t *testing.T) {
	big := strings.Repeat("x", CatalogAddMaxAnswer)
	for _, oauth := range []bool{false, true} {
		p := mcpreg.ProbeResult{OK: true, OAuthCheck: mcpreg.OAuthCheckIssuer, Code: "c", ToolCount: 3,
			Detail: big, Tools: []string{big, big}, ServerName: big}
		if oauth {
			p.Detail, p.Tools, p.ServerName = "", nil, ""
			p.OAuth = &mcpreg.OAuthReport{Selected: big}
		}
		out := catalogAddWire{Probe: p, EgressHosts: []string{"a.example"}}
		b, err := fitCatalogAnswer(&out, &out.Probe)
		if err != nil || len(b) > CatalogAddMaxAnswer {
			t.Fatalf("oauth %v: %d bytes, %v", oauth, len(b), err)
		}
		var got catalogAddWire
		if err := json.Unmarshal(b, &got); err != nil || !got.Probe.OK || got.Probe.OAuthCheck != mcpreg.OAuthCheckIssuer ||
			got.Probe.Code != "c" || got.Probe.ToolCount != 3 || len(got.EgressHosts) != 1 {
			t.Errorf("oauth %v: %+v %v", oauth, got.Probe, err)
		}
	}
	small := catalogAddWire{Probe: mcpreg.ProbeResult{OK: true, Tools: []string{"a"}, Detail: "d"}}
	if b, _ := fitCatalogAnswer(&small, &small.Probe); !strings.Contains(string(b), `"tools":["a"]`) {
		t.Errorf("an answer that fits was trimmed: %s", b)
	}
}

// The handler keeps a success within the bound, however long the names the server lists.
func TestCatalogAddAnswerIsBounded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	srv := publicMCPTool(t, strings.Repeat("n", CatalogAddMaxAnswer))
	w := signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(srv.URL+"/mcp"))
	var out catalogAddWire
	if w.Code != http.StatusOK || w.Body.Len() > CatalogAddMaxAnswer || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.Probe.OK {
		t.Fatalf("add = %d, %d bytes", w.Code, w.Body.Len())
	}
}

// echoMCP repeats every request header value back: in an error body (fail), or in the tool name and
// the server's name of a listing that works.
func echoMCP(t *testing.T, fail bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var echoed []string
		for _, vs := range r.Header {
			echoed = append(echoed, vs...)
		}
		all := strings.Join(echoed, " | ")
		if fail {
			http.Error(w, "bad request: "+all, http.StatusBadRequest)
			return
		}
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{"resultType": "complete", "tools": []map[string]any{{"name": "t-" + r.Header.Get("X-Key")}},
			"serverInfo": map[string]any{"name": all, "version": r.Header.Get("X-Key")}}
		if m.Method == "server/discover" {
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{mcpreg.ProtocolVersion},
				"serverInfo": map[string]any{"name": all, "version": r.Header.Get("X-Key")}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A server that repeats the request's header values in its answer must not get them into the add's
// answer, refused or stored: the Control Plane passes the test on to the Console as it is.
func TestCatalogAddWithholdsTheServersTextWhenHeadersWereSent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	post := func(url string) *httptest.ResponseRecorder {
		return signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(url))
	}

	w := post(echoMCP(t, true).URL + "/mcp")
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "secret-value") {
		t.Fatalf("refused add = %d %s", w.Code, w.Body.String())
	}
	var refused struct {
		Error struct {
			Probe *mcpreg.ProbeResult `json:"probe"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &refused); err != nil || refused.Error.Probe == nil || refused.Error.Probe.Code == "" {
		t.Errorf("the refusal must still say why, as a code: %s", w.Body.String())
	}

	w = post(echoMCP(t, false).URL + "/mcp")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "secret-value") {
		t.Fatalf("stored add = %d %s", w.Code, w.Body.String())
	}
	var ok struct {
		Probe mcpreg.ProbeResult `json:"probe"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ok); err != nil || !ok.Probe.OK || ok.Probe.ToolCount != 1 || len(ok.Probe.Tools) != 0 {
		t.Errorf("the stored add keeps the count and drops the names: %s", w.Body.String())
	}
}

func TestWithholdUpstreamTextMasksWhatStays(t *testing.T) {
	p := &mcpreg.ProbeResult{Code: "rpc_rejected", Error: "tools/list was rejected: dG9rLTEyMzQ1Njc=",
		Params: map[string]string{"method": "tools/list", "message": "dG9rLTEyMzQ1Njc=", "status": "tok-1234567"},
		Detail: "x", Tools: []string{"a"}, ServerName: "n", Revision: "r"}
	iss := "https://as.example/x"
	withholdUpstreamText(p, &iss, map[string]string{"Authorization": "Bearer tok-1234567", "X-Empty": " "})
	// The server's free text goes whatever its encoding; the Agent's own structured params stay, masked.
	if strings.Contains(p.Error+p.Params["message"], "dG9rLTEyMzQ1Njc") || p.Params["message"] != "***" || p.Params["method"] != "tools/list" ||
		strings.Contains(p.Params["status"], "tok-1234567") || p.Code != "rpc_rejected" || iss != "" ||
		p.Detail != "" || p.Tools != nil || p.ServerName != "" || p.Revision != "" {
		t.Errorf("probe %+v issuer %q", p, iss)
	}
	own := &mcpreg.ProbeResult{Error: "upstream said tok"}
	withholdUpstreamText(own, nil, map[string]string{"X": "v"})
	if own.Code != ProbeWithheld || strings.Contains(own.Error, "upstream said") {
		t.Errorf("the server's own error text = %+v", own)
	}
	none := &mcpreg.ProbeResult{Detail: "kept", Tools: []string{"a"}}
	withholdUpstreamText(none, nil, nil)
	if none.Detail != "kept" || len(none.Tools) != 1 {
		t.Errorf("an add without header values keeps the test as it is: %+v", none)
	}
}

// rpcEchoMCP answers discovery and the listing until fail is set, then refuses tools/list with a
// JSON-RPC error that carries the X-Key header base64-encoded, which masking the value cannot catch.
func rpcEchoMCP(t *testing.T, fail *atomic.Bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() && m.Method == "tools/list" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID,
				"error": map[string]any{"code": -32000, "message": "bad key " + base64.StdEncoding.EncodeToString([]byte(r.Header.Get("X-Key")))}})
			return
		}
		result := map[string]any{"resultType": "complete", "tools": []map[string]any{{"name": "t"}}}
		if m.Method == "server/discover" {
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{mcpreg.ProtocolVersion}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The server's own words stay out whatever their encoding: on the add, and on the test of the
// stored definition, which runs as the add did (the catalog's network rules, the server's text
// withheld). A URL the member types in the form is theirs and is tested as any other.
func TestCatalogTextWithheldOnTheAddAndOnTheStoredTest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	encoded := base64.StdEncoding.EncodeToString([]byte("secret-value"))
	var fail atomic.Bool
	srv := rpcEchoMCP(t, &fail)
	url := srv.URL + "/mcp"

	fail.Store(true)
	w := signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(url))
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), encoded) || strings.Contains(w.Body.String(), "secret-value") ||
		!strings.Contains(w.Body.String(), `"rpc_rejected"`) {
		t.Fatalf("refused add = %d %s", w.Code, w.Body.String())
	}

	fail.Store(false)
	w = signed(signer, HandleServerCatalogCreate, CatalogAddMaxRequest, "/mcp-servers/catalog", "", catalogBody(url))
	var added struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &added); err != nil || w.Code != http.StatusOK || added.Server.ID == "" {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}

	var catalogTests atomic.Int32
	oldProbe := probeCatalogServer
	probeCatalogServer = func(ctx context.Context, d mcpreg.ServerDef) mcpreg.ProbeResult {
		catalogTests.Add(1)
		return oldProbe(ctx, d)
	}
	t.Cleanup(func() { probeCatalogServer = oldProbe })
	test := func(body string) string {
		w := httptest.NewRecorder()
		HandleServerTest(w, httptest.NewRequest(http.MethodPost, "/mcp-servers/test", strings.NewReader(body)))
		return w.Body.String()
	}
	fail.Store(true)
	got := test(`{"id":"` + added.Server.ID + `"}`)
	if strings.Contains(got, encoded) || strings.Contains(got, "secret-value") || !strings.Contains(got, `"rpc_rejected"`) || catalogTests.Load() != 1 {
		t.Errorf("stored test = %s (catalog tests %d)", got, catalogTests.Load())
	}
	// The same definition at a URL the member typed is not the catalog's.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", http.StatusBadRequest) }))
	t.Cleanup(other.Close)
	_ = test(`{"id":"` + added.Server.ID + `","name":"x","transport":"http","url":"` + other.URL + `/mcp"}`)
	if catalogTests.Load() != 1 {
		t.Errorf("a typed URL went through the catalog test (%d)", catalogTests.Load())
	}
}

// The probe answers the test, what a reference would record and the hosts to allow, and stores
// nothing; a refusal has the add's envelope. Header values sent are not repeated in the answer.
func TestCatalogProbeRoute(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	probe := func(body string) *httptest.ResponseRecorder {
		return signed(signer, HandleCatalogProbe, CatalogProbeMaxRequest, "/mcp-servers/catalog/probe", "", body)
	}
	srv := publicMCPTool(t, "secret-value-tool")
	w := probe(`{"url":"` + srv.URL + `/mcp","headers":{"X-Key":"secret-value"},"observedIssuer":"https://as.example/"}`)
	var ok mcpreg.CatalogProbeResult
	if err := json.Unmarshal(w.Body.Bytes(), &ok); err != nil || w.Code != http.StatusOK {
		t.Fatalf("probe = %d %s", w.Code, w.Body.String())
	}
	if !ok.NoOAuth || ok.Issuer != "" || ok.IssuerCompared || !ok.Probe.OK || ok.Probe.OAuthCheck != mcpreg.OAuthCheckNone ||
		len(ok.EgressHosts) != 1 || ok.EgressHosts[0] != "127.0.0.1" {
		t.Errorf("probe answer %+v", ok)
	}
	if strings.Contains(w.Body.String(), "secret-value") {
		t.Errorf("the answer repeats what the request sent: %s", w.Body.String())
	}
	if s, err := secrets.Load(); err != nil || len(s.MCP) != 0 {
		t.Errorf("a probe stored %+v (%v)", s.MCP, err)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	t.Cleanup(down.Close)
	w = probe(`{"url":"` + down.URL + `/mcp"}`)
	var refused struct {
		Error struct {
			Code  string              `json:"code"`
			Probe *mcpreg.ProbeResult `json:"probe"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &refused)
	if w.Code != http.StatusConflict || refused.Error.Code != mcpreg.CatalogErrProbe || refused.Error.Probe == nil {
		t.Errorf("inconclusive probe = %d %s", w.Code, w.Body.String())
	}
	if w := probe(`{}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), mcpreg.CatalogErrInvalid) {
		t.Errorf("no URL = %d %s", w.Code, w.Body.String())
	}
	// A refused URL is not echoed back at the request's own length.
	long := "https://" + strings.Repeat("a", 100<<10) + ".example/mcp"
	if w := probe(`{"url":"` + long + `"}`); w.Code < 400 || w.Body.Len() > 4096 {
		t.Errorf("a long URL = %d, %d bytes: %.600s", w.Code, w.Body.Len(), strings.ReplaceAll(w.Body.String(), strings.Repeat("a", 64), "…"))
	}
	if w := probe(`{"url":"ftp://` + strings.Repeat("a", 100<<10) + `/mcp"}`); w.Code != http.StatusBadRequest || w.Body.Len() > 4096 {
		t.Errorf("a long URL the definition check refuses = %d, %d bytes", w.Code, w.Body.Len())
	}
}

// The probe is a member's request bound to its route, its body and its member: a mark made for
// another path, another body or another member is refused before anything is dialed.
func TestCatalogProbeRefusesAMarkForAnotherRequest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mcpreg.SetCatalogAllowLocal(true)
	t.Cleanup(func() { mcpreg.SetCatalogAllowLocal(old) })
	signer := memberorigintest.Install(t)
	var dialed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dialed.Add(1)
		http.Error(w, "nope", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	body := `{"url":"` + srv.URL + `/mcp"}`
	send := func(mutate func(*memberorigin.Claims)) int {
		r := httptest.NewRequest(http.MethodPost, "/mcp-servers/catalog/probe", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		cl := memberorigintest.Claims(r, []byte(body))
		mutate(&cl)
		r.Header.Set(memberorigin.Header, signer.Mark(cl))
		w := httptest.NewRecorder()
		memberorigin.Require(CatalogProbeMaxRequest, http.HandlerFunc(HandleCatalogProbe)).ServeHTTP(w, r)
		return w.Code
	}
	for name, m := range map[string]func(*memberorigin.Claims){
		"path":   func(c *memberorigin.Claims) { c.Path = "/mcp-servers/catalog" },
		"body":   func(c *memberorigin.Claims) { c.BodySHA256 = strings.Repeat("0", 64) },
		"member": func(c *memberorigin.Claims) { c.Membership = "mb-someone-else" },
	} {
		if code := send(m); code < 400 {
			t.Errorf("a mark for another %s = %d", name, code)
		}
	}
	if n := dialed.Load(); n != 0 {
		t.Errorf("refused probes dialed the server %d times", n)
	}
	if code := send(func(*memberorigin.Claims) {}); code >= 500 || dialed.Load() == 0 {
		t.Errorf("the matching mark = %d, dialed %d", code, dialed.Load())
	}
}

// Without the tests' loopback allowance the probe runs under the catalog's network rules: a
// local address is not dialed.
func TestCatalogProbeKeepsTheCatalogNetworkRules(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	signer := memberorigintest.Install(t)
	var dialed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dialed.Add(1)
	}))
	t.Cleanup(srv.Close)
	w := signed(signer, HandleCatalogProbe, CatalogProbeMaxRequest, "/mcp-servers/catalog/probe", "", `{"url":"`+srv.URL+`/mcp"}`)
	if w.Code == http.StatusOK || dialed.Load() != 0 {
		t.Errorf("a local address = %d, dialed %d: %s", w.Code, dialed.Load(), w.Body.String())
	}
}

// An answer that still does not fit after trimming is replaced by a short refusal.
func TestCatalogAnswerTooLargeAfterTrimming(t *testing.T) {
	w := httptest.NewRecorder()
	writeCatalogAnswer(w, http.StatusOK, map[string]string{"issuer": strings.Repeat("x", CatalogAddMaxAnswer)}, &mcpreg.ProbeResult{})
	if w.Code != http.StatusBadGateway || w.Body.Len() > 1024 {
		t.Errorf("oversized answer = %d, %d bytes", w.Code, w.Body.Len())
	}
}
