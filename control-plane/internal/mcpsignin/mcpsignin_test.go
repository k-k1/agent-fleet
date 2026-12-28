package mcpsignin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// ADR 0119 P2. What is pinned: the state is single-use however the
// callback ends, the browser must be the member who started the sign-in, the code goes only
// to that member's Agent, and the redirect back to the Console carries the outcome and
// nothing the browser sent.

func auditRows(t *testing.T, st *store.SQL) []store.AuditLog {
	t.Helper()
	var out []store.AuditLog
	rows, err := st.DB().QueryContext(context.Background(),
		`SELECT actor_id, action, target, detail FROM audit_log WHERE action='mcp.client_oauth' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a store.AuditLog
		if err := rows.Scan(&a.ActorID, &a.Action, &a.Target, &a.Detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func location(t *testing.T, w *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (%s)", w.Code, w.Body.String())
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestMCPClientOAuthStartRecordsTheStateAndAsksTheAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// A member-chosen redirect or client must not reach the Agent: the body may carry the
	// registration path and a scope, nothing else.
	w, state := f.start(t, f.alice, `{"registration":"dcr","scope":"mcp:write","redirectUri":"https://evil.example.com/cb","clientName":"evil"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["authorize_url"] != "https://as.example.com/authorize?x=1" || resp["issuer"] != "https://as.example.com" || resp["registration"] != "cimd" {
		t.Errorf("response = %v", resp)
	}
	calls := f.alice.agent.CallsTo("/oauth/start")
	if len(calls) != 1 {
		t.Fatalf("agent calls = %d", len(calls))
	}
	b := calls[0].Body
	if len(state) != 64 || b["redirectUri"] != "https://af.example.com/oauth2/mcp/callback" ||
		b["cimdUrl"] != "https://af.example.com/oauth/mcp-client.json" || b["registration"] != "dcr" ||
		b["scope"] != "mcp:write" || b["clientName"] != "Agent Fleet" {
		t.Errorf("agent body = %v", b)
	}
	if calls[0].Path != "/mcp-servers/mcp-1/oauth/start" {
		t.Errorf("path = %s", calls[0].Path)
	}
	if len(f.bob.agent.Snapshot()) != 0 {
		t.Error("another member's Agent was called")
	}
	// The row binds member, membership, workspace and a 10-minute expiry, under a hash.
	st, ok, expired, err := f.st.TakeMCPClientOAuthState(context.Background(), state, time.Now().Unix())
	if err != nil || !ok || expired {
		t.Fatalf("state row: ok=%v expired=%v err=%v", ok, expired, err)
	}
	if st.IdentityID != f.alice.ws.Ident.ID || st.MembershipID != f.alice.ws.MV.MembershipID || st.WorkspaceID != "W-g-alice" ||
		st.ServerID != "mcp-1" || st.Issuer != "https://as.example.com" {
		t.Errorf("state = %+v", st)
	}
	if d := st.ExpiresAt - time.Now().Unix(); d < 590 || d > 600 {
		t.Errorf("expiry in %ds, want 600", d)
	}
	rows := auditRows(t, f.st)
	if len(rows) != 1 || rows[0].ActorID != f.alice.ws.Ident.ID || rows[0].Target != "hosted" ||
		!strings.Contains(rows[0].Detail, "event=started") || !strings.Contains(rows[0].Detail, "issuer=https://as.example.com") ||
		!strings.Contains(rows[0].Detail, "server=mcp-1") {
		t.Errorf("audit = %+v", rows)
	}
	if strings.Contains(rows[0].Detail, state) {
		t.Error("the state must not be audited")
	}
}

func TestMCPClientOAuthStartRelaysAgentRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.alice.agent.StartStatus = 409
	f.alice.agent.StartBody = `{"error":{"code":"client_id_needed","message":"enter one","issuer":"https://as.example.com","stray":"x"}}`
	w, state := f.start(t, f.alice, ``)
	if w.Code != 409 {
		t.Fatalf("status = %d", w.Code)
	}
	var e struct{ Error map[string]string }
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if e.Error["code"] != "client_id_needed" || e.Error["issuer"] != "https://as.example.com" || e.Error["stray"] != "" {
		t.Errorf("error = %v", e.Error)
	}
	if _, ok, _, _ := f.st.TakeMCPClientOAuthState(context.Background(), state, time.Now().Unix()); ok {
		t.Error("a refused start must leave no state behind")
	}
	if len(auditRows(t, f.st)) != 0 {
		t.Error("a refused start is not audited as started")
	}
}

func TestMCPClientOAuthStartNeedsAPublicBaseURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cp.base = ""
	w, _ := f.start(t, f.alice, ``)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no_public_base_url") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(f.alice.agent.Snapshot()) != 0 {
		t.Error("the Agent must not be asked without a callback URL")
	}
}

func TestMCPClientOAuthStartWithoutHTTPSOffersNoCIMD(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cp.base = "http://127.0.0.1:8080"
	f.start(t, f.alice, ``)
	if got := f.alice.agent.CallsTo("/oauth/start")[0].Body["cimdUrl"]; got != "" {
		t.Errorf("cimdUrl = %q — CIMD needs an https client_id", got)
	}
}

func TestMCPClientOAuthCallbackCompletes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	w := f.callback(t, f.alice.session, "code=THE-AUTH-CODE&iss="+url.QueryEscape("https://as.example.com")+"&state="+state)
	loc := location(t, w)
	if loc.Path != "/" || loc.Host != "" || loc.Scheme != "" || loc.Query().Get("mcp_oauth") != "ok" ||
		loc.Query().Get("server") != "mcp-1" || loc.Query().Get("registration") != "cimd" {
		t.Errorf("Location = %s", loc)
	}
	if strings.Contains(loc.String(), "THE-AUTH-CODE") || strings.Contains(loc.String(), state) {
		t.Errorf("the redirect carries a code or state: %s", loc)
	}
	cb := f.alice.agent.CallsTo("/oauth/callback")
	if len(cb) != 1 || cb[0].Path != "/mcp-servers/mcp-1/oauth/callback" ||
		cb[0].Body["code"] != "THE-AUTH-CODE" || cb[0].Body["iss"] != "https://as.example.com" || cb[0].Body["state"] != state {
		t.Errorf("forwarded = %+v", cb)
	}
	rows := auditRows(t, f.st)
	if len(rows) != 2 || !strings.Contains(rows[1].Detail, "event=completed") || !strings.Contains(rows[1].Detail, "issuer=https://as.example.com") {
		t.Errorf("audit = %+v", rows)
	}
	for _, r := range rows {
		if strings.Contains(r.Detail, "THE-AUTH-CODE") || strings.Contains(r.Detail, state) {
			t.Errorf("audit carries a secret: %s", r.Detail)
		}
	}
}

func TestMCPClientOAuthStateIsSingleUse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	q := "code=c&state=" + state
	if loc := location(t, f.callback(t, f.alice.session, q)); loc.Query().Get("mcp_oauth") != "ok" {
		t.Fatalf("first callback: %s", loc)
	}
	loc := location(t, f.callback(t, f.alice.session, q))
	if loc.Query().Get("mcp_oauth") != "failed" || loc.Query().Get("reason") != "state_unknown" {
		t.Errorf("replay: %s", loc)
	}
	if n := len(f.alice.agent.CallsTo("/oauth/callback")); n != 1 {
		t.Errorf("the Agent saw %d callbacks, want 1", n)
	}
}

// A callback that fails still burns the state: a second try with it must find nothing.
func TestMCPClientOAuthFailedCallbackAlsoSpendsTheState(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	f.alice.agent.CallbackStatus = 400
	f.alice.agent.CallbackBody = `{"error":{"code":"iss_mismatch","message":"x","issuer":"https://as.example.com","registration":"cimd"}}`
	loc := location(t, f.callback(t, f.alice.session, "code=c&iss=https%3A%2F%2Fevil.example.com&state="+state))
	if loc.Query().Get("reason") != "iss_mismatch" {
		t.Errorf("Location = %s", loc)
	}
	f.alice.agent.CallbackStatus, f.alice.agent.CallbackBody = 200, `{"issuer":"https://as.example.com"}`
	loc = location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "state_unknown" {
		t.Errorf("retry: %s", loc)
	}
	rows := auditRows(t, f.st)
	if last := rows[len(rows)-1]; !strings.Contains(last.Detail, "event=failed") || !strings.Contains(last.Detail, "reason=iss_mismatch") {
		t.Errorf("audit = %+v", rows)
	}
}

// Member B's browser holding member A's state must fail, and must not deliver the code to
// anyone's Agent as a completion.
func TestMCPClientOAuthCrossMemberCallbackFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	loc := location(t, f.callback(t, f.bob.session, "code=ALICES-CODE&state="+state))
	if loc.Query().Get("mcp_oauth") != "failed" || loc.Query().Get("reason") != "session" {
		t.Fatalf("Location = %s", loc)
	}
	for _, c := range append(f.alice.agent.CallsTo("/oauth/callback"), f.bob.agent.CallsTo("/oauth/callback")...) {
		if c.Body["code"] != "" {
			t.Errorf("the code was forwarded: %+v", c)
		}
	}
	if len(f.bob.agent.Snapshot()) != 0 {
		t.Error("Bob's Agent was called")
	}
	// The state is burnt: Alice herself cannot use it afterwards.
	loc = location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "state_unknown" {
		t.Errorf("Alice after the refusal: %s", loc)
	}
	rows := auditRows(t, f.st)
	if last := rows[len(rows)-1]; last.ActorID != f.alice.ws.Ident.ID || !strings.Contains(last.Detail, "reason=session") {
		t.Errorf("audit = %+v", rows)
	}
}

func TestMCPClientOAuthCallbackWithoutASessionFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	loc := location(t, f.callback(t, nil, "code=c&state="+state))
	if loc.Query().Get("reason") != "session" {
		t.Errorf("Location = %s", loc)
	}
	if len(f.alice.agent.CallsTo("/oauth/callback")) != 1 { // only the abandon notice
		t.Errorf("calls = %+v", f.alice.agent.Snapshot())
	}
	if c := f.alice.agent.CallsTo("/oauth/callback")[0]; c.Body["code"] != "" || c.Body["error"] == "" {
		t.Errorf("the Agent must be told to drop the verifier, not given a code: %+v", c)
	}
}

func TestMCPClientOAuthExpiredStateFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	// Age the row past its expiry.
	if _, err := f.st.DB().ExecContext(context.Background(), `UPDATE mcp_client_oauth_state SET expires_at=?`, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	loc := location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "state_expired" {
		t.Errorf("Location = %s", loc)
	}
	for _, c := range f.alice.agent.CallsTo("/oauth/callback") {
		if c.Body["code"] != "" {
			t.Error("an expired state must not forward the code")
		}
	}
	var n int
	if err := f.st.DB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM mcp_client_oauth_state`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("rows left = %d", n)
	}
}

func TestMCPClientOAuthUnknownOrMissingState(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, q := range []string{"code=c", "code=c&state=", "code=c&state=never-issued", "code=c&state=" + strings.Repeat("a", 9000)} {
		loc := location(t, f.callback(t, f.alice.session, q))
		if loc.Query().Get("reason") != "state_unknown" {
			t.Errorf("%.40s: Location = %s", q, loc)
		}
	}
	if len(f.alice.agent.Snapshot()) != 0 {
		t.Error("nothing may reach an Agent for a state nobody issued")
	}
}

// The redirect is a fixed origin-relative path. Nothing the browser sends picks where it
// goes, and nothing the Agent (or the authorization server behind it) says is echoed.
func TestMCPClientOAuthRedirectCannotBeSteered(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	f.alice.agent.CallbackStatus = 502
	f.alice.agent.CallbackBody = `{"error":{"code":"https://evil.example.com/x","message":"see https://evil.example.com","registration":"//evil.example.com","issuer":"https://evil.example.com"}}`
	q := "code=c&state=" + state +
		"&next=https%3A%2F%2Fevil.example.com&redirect=//evil.example.com&redirect_uri=https%3A%2F%2Fevil.example.com" +
		"&return_to=%2F%2Fevil.example.com&server=https%3A%2F%2Fevil.example.com&reason=https%3A%2F%2Fevil.example.com"
	w := f.callback(t, f.alice.session, q)
	raw := w.Header().Get("Location")
	if !strings.HasPrefix(raw, "/?") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "evil") {
		t.Fatalf("Location = %q", raw)
	}
	loc := location(t, w)
	if loc.Host != "" || loc.Scheme != "" || loc.Query().Get("reason") != "failed" || loc.Query().Get("server") != "mcp-1" {
		t.Errorf("Location = %s", loc)
	}
	if loc.Query().Get("registration") != "cimd" {
		t.Errorf("an unknown registration must fall back to the recorded one: %s", loc)
	}
}

// Of the AS's error codes only invalid_target is forwarded as itself (the Agent then stops asking
// that group for several servers at once); any other is the generic authorization_error.
func TestMCPClientOAuthForwardsOnlyInvalidTarget(t *testing.T) {
	t.Parallel()
	for asErr, want := range map[string]string{"invalid_target": "invalid_target", "access_denied": "authorization_error", "invalid_target_x": "authorization_error"} {
		f := newFixture(t)
		_, state := f.start(t, f.alice, ``)
		f.alice.agent.CallbackStatus = 400
		f.alice.agent.CallbackBody = `{"error":{"code":"authorization_denied","message":"no"}}`
		f.callback(t, f.alice.session, "error="+asErr+"&state="+state)
		cb := f.alice.agent.CallsTo("/oauth/callback")
		if len(cb) != 1 || cb[0].Body["error"] != want || cb[0].Body["code"] != "" {
			t.Errorf("%s: forwarded = %+v, want error %q", asErr, cb, want)
		}
	}
}

func TestMCPClientOAuthProviderErrorForwardsNoText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	f.alice.agent.CallbackStatus = 400
	f.alice.agent.CallbackBody = `{"error":{"code":"authorization_denied","message":"no"}}`
	w := f.callback(t, f.alice.session, "error=access_denied&error_description=EVIL-TEXT&code=STRAY&state="+state)
	loc := location(t, w)
	if loc.Query().Get("reason") != "authorization_denied" {
		t.Errorf("Location = %s", loc)
	}
	cb := f.alice.agent.CallsTo("/oauth/callback")
	if len(cb) != 1 || cb[0].Body["error"] == "" || cb[0].Body["code"] != "" {
		t.Errorf("forwarded = %+v", cb)
	}
	for _, c := range f.alice.agent.Snapshot() {
		for _, v := range c.Body {
			if strings.Contains(v, "EVIL-TEXT") {
				t.Error("the authorization server's text was forwarded")
			}
		}
	}
	if strings.Contains(w.Header().Get("Location"), "EVIL-TEXT") {
		t.Error("the authorization server's text reached the redirect")
	}
}

func TestMCPClientOAuthCallbackWithADeadAgentFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	f.alice.agent.Server.Close()
	loc := location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "workspace_unreachable" {
		t.Errorf("Location = %s", loc)
	}
}

func TestMCPClientOAuthDisconnectIsAudited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	do := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodDelete, "/api/mcp-servers/mcp-1/oauth", nil)
		r.SetPathValue("id", "mcp-1")
		w := httptest.NewRecorder()
		f.api.Disconnect(w, r, f.alice.ws)
		return w
	}
	if w := do(); w.Code != 200 || !strings.Contains(w.Body.String(), `"revoked":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rows := auditRows(t, f.st)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "event=disconnected") ||
		!strings.Contains(rows[0].Detail, "issuer=https://as.example.com") || rows[0].ActorID != f.alice.ws.Ident.ID {
		t.Fatalf("audit = %+v", rows)
	}
	f.alice.agent.DisconnectBody = `{"serverId":"mcp-1","hadGrant":false,"revoked":false}`
	do()
	if n := len(auditRows(t, f.st)); n != 1 {
		t.Errorf("disconnecting nothing must not be audited (rows = %d)", n)
	}
}

func TestMCPClientOAuthCIMDDocument(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := httptest.NewRequest(http.MethodGet, "https://af.example.com/oauth/mcp-client.json", nil)
	w := httptest.NewRecorder()
	f.api.CIMD(w, r)
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if doc["client_id"] != "https://af.example.com/oauth/mcp-client.json" || doc["client_id"] != r.URL.String() {
		t.Errorf("client_id must be the document's own URL: %v", doc["client_id"])
	}
	if doc["client_name"] != "Agent Fleet" || doc["token_endpoint_auth_method"] != "none" ||
		strings.Join(stringsOf(doc["redirect_uris"]), ",") != "https://af.example.com/oauth2/mcp/callback" ||
		strings.Join(stringsOf(doc["grant_types"]), ",") != "authorization_code,refresh_token" {
		t.Errorf("doc = %v", doc)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("content type %q", w.Header().Get("Content-Type"))
	}
	// The brand names the client.
	f.cp.name = "[staging] Agent Fleet"
	w = httptest.NewRecorder()
	f.api.CIMD(w, r)
	_ = json.Unmarshal(w.Body.Bytes(), &doc)
	if doc["client_name"] != "[staging] Agent Fleet" {
		t.Errorf("client_name = %v", doc["client_name"])
	}
	// No https base URL, no document.
	f.cp.base = "http://af.example.com"
	w = httptest.NewRecorder()
	f.api.CIMD(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("status %d without https", w.Code)
	}
}

func stringsOf(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// A disconnect ends the sign-ins still open for that server: a tab left at the authorization
// server must not complete afterwards.
func TestMCPClientOAuthDisconnectEndsOpenSignIns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	r := httptest.NewRequest(http.MethodDelete, "/api/mcp-servers/mcp-1/oauth", nil)
	r.SetPathValue("id", "mcp-1")
	w := httptest.NewRecorder()
	f.api.Disconnect(w, r, f.alice.ws)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	loc := location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "state_unknown" {
		t.Errorf("Location = %s", loc)
	}
	for _, c := range f.alice.agent.CallsTo("/oauth/callback") {
		if c.Body["code"] != "" {
			t.Error("the code was forwarded after the disconnect")
		}
	}
}

// The Console's grant group digest goes to the Agent as sent, on both calls, and is absent from
// the Agent's request when the Console sent none (an older Console).
func TestMCPClientOAuthPassesTheGrantGroupToTheAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if w, _ := f.start(t, f.alice, `{"grantGroup":"abc123"}`); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	if w, _ := f.start(t, f.alice, `{}`); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	starts := f.alice.agent.CallsTo("/oauth/start")
	if len(starts) != 2 || starts[0].Body["grantGroup"] != "abc123" || starts[1].Body["grantGroup"] != "" {
		t.Fatalf("start bodies = %+v", starts)
	}
	if w, _ := f.start(t, f.alice, `{"grantGroup":"`+strings.Repeat("a", 129)+`"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an oversized digest: %d", w.Code)
	}

	del := func(query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodDelete, "/api/mcp-servers/mcp-1/oauth"+query, nil)
		r.SetPathValue("id", "mcp-1")
		w := httptest.NewRecorder()
		f.api.Disconnect(w, r, f.alice.ws)
		return w
	}
	if w := del("?grantGroup=abc%2B123"); w.Code != 200 {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	if w := del(""); w.Code != 200 {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	dels := f.alice.agent.CallsTo("/oauth")
	var queries []string
	for _, c := range dels {
		if c.Method == http.MethodDelete {
			queries = append(queries, c.Query)
		}
	}
	if len(queries) != 2 || queries[0] != "grantGroup=abc%2B123" || queries[1] != "" {
		t.Errorf("agent queries = %q", queries)
	}
}

// The Agent's grant_group_changed reaches the Console as a 409 with its code, from both calls. A
// refused disconnect leaves the member's open sign-in alone and is not audited.
func TestMCPClientOAuthRelaysGrantGroupChanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w, state := f.start(t, f.alice, `{"grantGroup":"abc"}`) // an open sign-in
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	body := `{"error":{"code":"grant_group_changed","message":"moved"}}`
	f.alice.agent.StartStatus, f.alice.agent.StartBody = 409, body
	w, _ = f.start(t, f.alice, `{"grantGroup":"abc"}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"grant_group_changed"`) {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	f.alice.agent.DisconnectStatus, f.alice.agent.DisconnectBody = 409, body
	dw := f.disconnect(f.alice, "?grantGroup=abc")
	if dw.Code != 409 || !strings.Contains(dw.Body.String(), `"grant_group_changed"`) {
		t.Fatalf("disconnect: %d %s", dw.Code, dw.Body.String())
	}
	if n := len(auditRows(t, f.st)); n != 1 { // the successful start only
		t.Errorf("audit rows = %d, want 1", n)
	}
	if _, ok, _, _ := f.st.TakeMCPClientOAuthState(context.Background(), state, time.Now().Unix()); !ok {
		t.Error("a refused disconnect dropped the open sign-in")
	}
}

func (f *fixture) disconnect(m *member, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodDelete, "/api/mcp-servers/mcp-1/oauth"+query, nil)
	r.SetPathValue("id", "mcp-1")
	w := httptest.NewRecorder()
	f.api.Disconnect(w, r, m.ws)
	return w
}

// A guard that is damaged on the way (bad encoding, repeated, empty, too long) or a start body that
// was cut off is refused before the Agent is called: read as "no guard" it would be the
// unconditional action the guard exists to prevent.
func TestMCPClientOAuthRefusesAMalformedGrantGroupGuard(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, q := range []string{"?grantGroup=%zz", "?grantGroup=a&grantGroup=b", "?grantGroup=", "?grantGroup=" + strings.Repeat("a", 129), "?grantGroup=a;b=c"} {
		if w := f.disconnect(f.alice, q); w.Code != http.StatusBadRequest {
			t.Errorf("DELETE %s: %d", q, w.Code)
		}
	}
	for name, body := range map[string]string{
		// Complete JSON by the 4 KiB mark, with more after it: only the size check refuses this.
		"oversized, valid prefix": `{"grantGroup":"abc"}` + strings.Repeat(" ", 5<<10) + `{"x":1}`,
		"alone without a digest":  `{"alone":true}`,
		"digest too long":         `{"grantGroup":"` + strings.Repeat("a", 129) + `"}`,
	} {
		if w, _ := f.start(t, f.alice, body); w.Code != http.StatusBadRequest {
			t.Errorf("start (%s): %d", name, w.Code)
		}
	}
	if n := len(f.alice.agent.Snapshot()); n != 0 {
		t.Fatalf("the Agent was called %d times for refused requests", n)
	}
	// What is valid still goes through: no guard, one guard, and a confirmed alone.
	if w := f.disconnect(f.alice, ""); w.Code != 200 {
		t.Errorf("plain DELETE: %d", w.Code)
	}
	if w, _ := f.start(t, f.alice, `{"grantGroup":"abc","alone":true}`); w.Code != 200 {
		t.Errorf("alone start: %d", w.Code)
	}
	if st := f.alice.agent.CallsTo("/oauth/start"); len(st) != 1 || !strings.Contains(st[0].Raw, `"alone":true`) {
		t.Errorf("alone not passed on: %+v", st)
	}
}

// The Agent's grant_group_changed at the callback reaches the Console as its own reason (the group
// changed while the sign-in was open), not as a generic failure.
func TestMCPClientOAuthCallbackRelaysGrantGroupChanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, `{"grantGroup":"abc"}`)
	f.alice.agent.CallbackStatus = 409
	f.alice.agent.CallbackBody = `{"error":{"code":"grant_group_changed","message":"moved"}}`
	loc := location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("mcp_oauth") != "failed" || loc.Query().Get("reason") != "grant_group_changed" {
		t.Errorf("Location = %s", loc)
	}
}

// A guarded disconnect ends the group's sign-ins, which the Agent has dropped; the member's other
// open sign-ins (here the row of this server) are not removed from the CP, as an unguarded one does.
func TestMCPClientOAuthGuardedDisconnectKeepsTheServersOpenSignIns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, kept := f.start(t, f.alice, `{"grantGroup":"abc","alone":true}`)
	if w := f.disconnect(f.alice, "?grantGroup=abc"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if _, ok, _, _ := f.st.TakeMCPClientOAuthState(context.Background(), kept, time.Now().Unix()); !ok {
		t.Error("a guarded disconnect removed the server's other open sign-in")
	}
	_, dropped := f.start(t, f.alice, ``)
	if w := f.disconnect(f.alice, ""); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if _, ok, _, _ := f.st.TakeMCPClientOAuthState(context.Background(), dropped, time.Now().Unix()); ok {
		t.Error("an unguarded disconnect left an open sign-in")
	}
}

// The state table is shared with the Teams sign-in: a Teams state sent here must reach no Agent.
func TestMCPClientOAuthCallbackRefusesATeamsState(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := time.Now().Unix()
	if err := f.st.PutMCPClientOAuthState(context.Background(), "teams-state", store.MCPClientOAuthState{
		IdentityID: f.alice.ws.Ident.ID, MembershipID: f.alice.ws.MV.MembershipID, TenantID: f.alice.ws.MV.TenantID,
		WorkspaceID: f.alice.ws.ID, ServerID: agentsignin.TeamsServerID, ExpiresAt: now + 60,
	}, now); err != nil {
		t.Fatal(err)
	}
	loc := location(t, f.callback(t, f.alice.session, "code=c&state=teams-state"))
	if loc.Query().Get("reason") != "state_unknown" || len(f.alice.agent.Snapshot()) != 0 {
		t.Errorf("Location = %s, Agent calls = %+v", loc, f.alice.agent.Snapshot())
	}
}

// The verifier is in the workspace that began the sign-in. One made since for the same membership
// must not get the code.
func TestMCPClientOAuthCallbackNeedsTheSameWorkspace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, state := f.start(t, f.alice, ``)
	replaced := f.alice.ws
	replaced.ID = "W-new"
	f.cp.workspaces[replaced.MV.MembershipID] = replaced
	loc := location(t, f.callback(t, f.alice.session, "code=c&state="+state))
	if loc.Query().Get("reason") != "workspace_unreachable" || len(f.alice.agent.CallsTo("/oauth/callback")) != 0 {
		t.Errorf("Location = %s, Agent calls = %+v", loc, f.alice.agent.Snapshot())
	}
}
