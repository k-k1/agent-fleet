package mcpreg

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const googleServiceDisabled = `{"error":{"code":403,"message":"Google Slides API has not been used in project 1 before or it is disabled. Visit https://evil.example/x","status":"PERMISSION_DENIED",` +
	`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"slides.googleapis.com","consumer":"projects/1"}}]}}`

// asGoogle makes the test's local upstream count as a Google API host for the test.
func asGoogle(t *testing.T) {
	t.Helper()
	old := googleHostFn
	googleHostFn = func(u string) bool { return strings.HasPrefix(u, "http://127.0.0.1") }
	t.Cleanup(func() { googleHostFn = old })
}

// heldRefusal reads the stored refusal whatever sign-in it belongs to.
func putRefusal(id string, r Refusal, key, gen string) {
	r.key, r.gen, r.resource = key, gen, "res"
	refusalMu.Lock()
	refusals[id] = r
	refusalMu.Unlock()
}

func heldRefusal(id string) bool {
	refusalMu.Lock()
	defer refusalMu.Unlock()
	_, ok := refusals[id]
	return ok
}

func refuseWith(status int, header map[string]string, body string) func(w http.ResponseWriter, r *http.Request, n int) {
	return func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// A 403 whose reason the relay can name reaches the CLI as text in a 502 that says what to do, never
// as a 403 (a sign-in problem to a CLI) and never with the upstream's challenge or message.
func TestRelayTellsTheCLIWhyAnUpstreamRefused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		header  map[string]string
		body    string
		want    []string
		kind    string
		service string
		scope   string
	}{
		{"service disabled", nil, googleServiceDisabled, []string{"slides.googleapis.com", "not enabled", "not a sign-in problem"}, RefusalServiceDisabled, "slides.googleapis.com", ""},
		{"service named by something that is not a Google host", nil,
			strings.Replace(googleServiceDisabled, "slides.googleapis.com", "evil.example.com", 1),
			[]string{"not enabled"}, RefusalServiceDisabled, "", ""},
		{"insufficient scope with the scope in the challenge",
			map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`},
			`{"error":{"code":403,"status":"PERMISSION_DENIED"}}`,
			[]string{"gmail.modify", "lacks"}, RefusalInsufficientScope, "", "https://www.googleapis.com/auth/gmail.modify"},
		{"insufficient scope named only by the reason", nil,
			`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT","domain":"googleapis.com"}]}}`,
			[]string{"lacks a permission"}, RefusalInsufficientScope, "", ""},
		{"scope named by a URL the upstream chose",
			map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://evil.example/x?token=abc123 gmail.modify"`},
			`{"error":{"code":403}}`,
			[]string{"lacks a permission this call needs"}, RefusalInsufficientScope, "", ""},
		{"a scope the grant already lists is named",
			map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="mcp:read"`},
			`{"error":{"code":403}}`,
			[]string{"lacks the permission mcp:read"}, RefusalInsufficientScope, "", "mcp:read"},
		{"a missing scope named by the challenge when the body is past the bound",
			map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`},
			strings.Repeat("x", maxRefusalBody+10),
			[]string{"gmail.modify"}, RefusalInsufficientScope, "", "https://www.googleapis.com/auth/gmail.modify"},
		{"permission denied", nil, `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`,
			[]string{"permission denied"}, RefusalPermissionDenied, "", ""},
	} {
		for _, flagged := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: " (unflagged)", true: " (flagged)"}[flagged], func(t *testing.T) {
				asGoogle(t)
				resetElicitations(t)
				clearRefusal(relayTestID)
				e := newRelayEnv(t, newUpstream(t, refuseWith(http.StatusForbidden, tc.header, tc.body)))
				if flagged {
					flagElicitation(t, ElicitationRelay)
				}
				resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
				b := readAll(t, resp)
				if resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("CLI got HTTP %d %q", resp.StatusCode, b)
				}
				for _, w := range tc.want {
					if !strings.Contains(b, w) {
						t.Errorf("text %q lacks %q", b, w)
					}
				}
				if resp.Header.Get("Www-Authenticate") != "" || strings.Contains(b, "evil.example") || strings.Contains(b, "abc123") || strings.Contains(b, "has not been used") {
					t.Errorf("the upstream's challenge or message reached the CLI: %v %q", resp.Header, b)
				}
				got := LastRefusal(relayTestID)
				if got == nil || got.Kind != tc.kind || got.Service != tc.service || got.Scope != tc.scope || got.At == 0 {
					t.Fatalf("last refusal = %+v", got)
				}
				st := statusOf(t, relayTestID)
				if st.LastRefusal == nil || st.LastRefusal.Kind != tc.kind {
					t.Errorf("status lacks the refusal: %+v", st.LastRefusal)
				} else if j, _ := json.Marshal(st.LastRefusal); strings.Contains(string(j), "evil.example") || strings.Contains(string(j), "abc123") {
					t.Errorf("the status carries the upstream's text: %s", j)
				}
			})
		}
	}
}

// A body with no known kind is passed on as before (a 403 and the server's body). Another
// server's SERVICE_DISABLED is not about a Cloud project: it is at most a permission problem, and
// is never told as "enable this API".
func TestRelayDoesNotBlameTheCloudProjectForANonGoogleDisabled(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	e := newRelayEnv(t, newUpstream(t, refuseWith(http.StatusForbidden, nil, `{"error":"nope"}`)))
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	if b := readAll(t, resp); resp.StatusCode != http.StatusForbidden || b != `{"error":"nope"}` {
		t.Fatalf("an unnamed refusal came out as HTTP %d %q", resp.StatusCode, b)
	}
	if LastRefusal(relayTestID) != nil {
		t.Fatal("an unnamed refusal was recorded")
	}
	for name, body := range map[string]string{
		"another domain": strings.Replace(googleServiceDisabled, `"domain":"googleapis.com"`, `"domain":"evil.example"`, 1),
		"not ErrorInfo":  strings.Replace(googleServiceDisabled, "google.rpc.ErrorInfo", "google.rpc.Other", 1),
	} {
		t.Run(name, func(t *testing.T) {
			clearRefusal(relayTestID)
			e := newRelayEnv(t, newUpstream(t, refuseWith(http.StatusForbidden, nil, body)))
			resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
			b := readAll(t, resp)
			if r := LastRefusal(relayTestID); r == nil || r.Kind == RefusalServiceDisabled || r.Service != "" || strings.Contains(b, "Cloud project") || strings.Contains(b, "slides.googleapis.com") {
				t.Fatalf("blamed the Cloud project: %+v %q", r, b)
			}
		})
	}
}

// A refusal is about one request. Only a result for the same tool (or method) resolves it: an
// initialize, a notification, an error, an HTTP 202 or another tool does not, on a JSON or an
// event-stream answer alike.
func TestRelayResolvesARefusalOnlyBySuccessOfTheSameRequest(t *testing.T) {
	other := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"other_tool"}}`
	initialize := `{"jsonrpc":"2.0","id":9,"method":"initialize","params":{}}`
	notif := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	for _, v := range []struct {
		sse, flagged bool
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		sse := v.sse
		name := map[bool]string{false: "json", true: "stream"}[sse] + map[bool]string{false: "", true: " flagged"}[v.flagged]
		t.Run(name, func(t *testing.T) {
			asGoogle(t)
			resetElicitations(t)
			var mode string // what the upstream answers now
			answer := func(w http.ResponseWriter, r *http.Request, id string) {
				reply := map[string]string{
					"result":     `{"jsonrpc":"2.0","id":` + id + `,"result":{"content":[]}}`,
					"error":      `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-1,"message":"x"}}`,
					"iserror":    `{"jsonrpc":"2.0","id":` + id + `,"result":{"isError":true,"content":[{"type":"text","text":"Google Slides API has not been used"}]}}`,
					"incomplete": `{"jsonrpc":"2.0","id":` + id + `,"result":{"resultType":"input_required","inputRequests":{}}}`,
				}[mode]
				if sse {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: message\ndata: "+reply+"\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, reply)
			}
			e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
				switch mode {
				case "refuse":
					refuseWith(http.StatusForbidden, nil, googleServiceDisabled)(w, r, n)
				case "202":
					w.WriteHeader(http.StatusAccepted)
				default:
					b, _ := io.ReadAll(r.Body)
					id := "7"
					if strings.Contains(string(b), `"id":8`) {
						id = "8"
					} else if strings.Contains(string(b), `"id":9`) {
						id = "9"
					}
					answer(w, r, id)
				}
			}))
			if v.flagged {
				flagElicitation(t, ElicitationRelay)
			}
			send := func(body, m string) {
				mode = m
				resp := e.do(http.MethodPost, relayPath(), strings.NewReader(body), sseHeaders)
				readAll(t, resp)
			}
			clearRefusal(relayTestID)
			send(elicitCallBody, "refuse")
			if LastRefusal(relayTestID) == nil {
				t.Fatal("not recorded")
			}
			for _, c := range []struct{ what, body, mode string }{
				{"another tool", other, "result"},
				{"initialize", initialize, "result"},
				{"a notification", notif, "202"},
				{"the same tool with an error", elicitCallBody, "error"},
				{"the same tool with a failed tool result (HTTP 200, isError)", elicitCallBody, "iserror"},
				{"the same tool asking for more input", elicitCallBody, "incomplete"},
			} {
				send(c.body, c.mode)
				// The relay settles the state after it has copied the answer, which the client's read to
				// the end does not wait for: give a wrong resolution the time to show up.
				time.Sleep(30 * time.Millisecond)
				if LastRefusal(relayTestID) == nil {
					t.Fatalf("%s resolved the refusal", c.what)
				}
			}
			send(elicitCallBody, "result")
			eventually(t, func() bool { return LastRefusal(relayTestID) == nil }, "the same tool's result did not resolve it")
		})
	}
}

// A finished sign-in resolves a missing-scope refusal only for the servers the saved grant serves
// (a member of it, at its address) and only when the grant holds what was asked, from the completion
// itself.
func TestFinishedSignInResolvesOnlyWhatItServesAndGrants(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	other := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"),
		grantSetDef("t-c", f.url("/c/mcp"), c, "s:c"),
		grantSetDef("t-x", f.url("/x/mcp"), other, "s:x"),
	)
	// t-c is switched off while the shared sign-in is made: the grant does not serve it.
	if err := SetEnabled("t-c", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEnabled("t-c", true) })
	scopeRefusal := func(need ...string) Refusal { return Refusal{Kind: RefusalInsufficientScope, need: need, At: 1} }
	ids := []string{"t-a", "t-b", "t-c", "t-x", "t-y"}
	for _, id := range ids {
		t.Cleanup(func() { clearRefusal(id) })
	}
	note := func(id string, r Refusal) { putRefusal(id, r, "tools/call:m", "gen") }
	note("t-a", scopeRefusal("s:a"))
	note("t-b", scopeRefusal("s:zzz")) // not what this grant holds
	note("t-c", scopeRefusal("s:b"))   // in the group's union, but the grant does not serve t-c
	note("t-x", scopeRefusal())        // another client's server, asked-for names unknown
	note("t-y", Refusal{Kind: RefusalServiceDisabled, Service: "docsmcp.googleapis.com", At: 1})

	signInVia(t, f, "t-a") // the shared grant of t-a and t-b

	if heldRefusal("t-a") {
		t.Error("the served, granted refusal stayed")
	}
	for id, why := range map[string]string{
		"t-b": "a refusal for a scope the grant lacks was cleared",
		"t-c": "a server the new grant does not serve was cleared by the group's union",
		"t-x": "another grant's server was cleared by an unrelated sign-in",
		"t-y": "a disabled API is not fixed by a sign-in",
	} {
		if !heldRefusal(id) {
			t.Error(why)
		}
	}
}

// Disconnecting ends the sign-in a refusal concerned, for every server of a shared grant; it is
// memory only and nothing of it is stored.
func TestDisconnectForgetsTheRefusalsOfTheWholeSharedGrant(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	other := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"),
		grantSetDef("t-x", f.url("/x/mcp"), other, "s:x"),
	)
	signInVia(t, f, "t-a")
	shared := grantGeneration(currentGrant("t-a"))
	for id, gen := range map[string]string{"t-a": shared, "t-b": shared, "t-x": "another-sign-in"} {
		t.Cleanup(func() { clearRefusal(id) })
		putRefusal(id, Refusal{Kind: RefusalServiceDisabled, Service: "docsmcp.googleapis.com", At: 1}, "tools/call:m", gen)
	}
	if _, err := DisconnectOAuth(context.Background(), "t-b"); err != nil { // from the other member
		t.Fatal(err)
	}
	if heldRefusal("t-a") || heldRefusal("t-b") {
		t.Error("a member of the ended shared grant kept its refusal")
	}
	if !heldRefusal("t-x") {
		t.Error("a server of another sign-in lost its refusal")
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(data); strings.Contains(string(b), "docsmcp.googleapis.com") || strings.Contains(string(b), "service_disabled") {
		t.Error("a refusal was written to the store")
	}
}

// An upstream that is not at a Google API host cannot make the Agent speak for Google: its own
// ErrorInfo and a made-up name under Google's scope prefix are neither shown to the CLI nor kept.
func TestRelayDoesNotTakeANonGoogleUpstreamForGoogle(t *testing.T) {
	clearRefusal(relayTestID)
	hdr := map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify https://www.googleapis.com/auth/madeup"`}
	e := newRelayEnv(t, newUpstream(t, refuseWith(http.StatusForbidden, hdr, googleServiceDisabled)))
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	b := readAll(t, resp)
	r := LastRefusal(relayTestID)
	if r == nil || r.Kind == RefusalServiceDisabled || r.Service != "" || r.Scope != "" {
		t.Fatalf("refusal = %+v", r)
	}
	for _, bad := range []string{"slides.googleapis.com", "Cloud project", "madeup", "gmail.modify"} {
		if strings.Contains(b, bad) {
			t.Errorf("the CLI was told %q by a server that is not Google: %q", bad, b)
		}
	}
}

func TestRefusalScopesAreShownOnlyFromAKnownSet(t *testing.T) {
	ch := func(scope string) []string {
		return []string{`Bearer error="insufficient_scope", scope="` + scope + `"`}
	}
	google := refusalContext{google: true, known: map[string]bool{"mine:read": true}}
	for _, tc := range []struct {
		name, scope, want string
		ctx               refusalContext
	}{
		{"a published Google scope", "https://www.googleapis.com/auth/gmail.modify", "https://www.googleapis.com/auth/gmail.modify", google},
		{"a made-up name under Google's prefix", "https://www.googleapis.com/auth/madeup", "", google},
		{"a name the definition lists", "mine:read", "mine:read", google},
		{"a published Google scope on a non-Google server", "https://www.googleapis.com/auth/gmail.modify", "", refusalContext{known: map[string]bool{}}},
		{"a list with one unknown name", "mine:read other:thing", "", google},
		{"a list of known names", "mine:read https://www.googleapis.com/auth/drive.file", "mine:read https://www.googleapis.com/auth/drive.file", google},
	} {
		r, ok := parseRefusal(nil, ch(tc.scope), tc.ctx)
		if !ok || r.Kind != RefusalInsufficientScope || r.Scope != tc.want {
			t.Errorf("%s: %+v (%v), want scope %q", tc.name, r, ok, tc.want)
		}
		if len(r.need) == 0 {
			t.Errorf("%s: the internal step-up names were dropped", tc.name)
		}
	}
	if r, ok := parseRefusal([]byte(googleServiceDisabled), nil, refusalContext{known: map[string]bool{}}); !ok || r.Kind == RefusalServiceDisabled {
		t.Errorf("a self-declared Google ErrorInfo from a non-Google server: %+v", r)
	}
}

// eventually polls for a state the relay settles after the answer has been sent.
func eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal(msg)
}

// A success of a call made with an older sign-in, arriving after a newer sign-in's refusal of the same
// tool, does not clear it.
func TestRelaySuccessOfAnOldSignInDoesNotClearTheNewRefusal(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 { // the old sign-in's call, held
			started <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`)
			return
		}
		refuseWith(http.StatusForbidden, nil, googleServiceDisabled)(w, r, n)
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
		readAll(t, resp)
	}()
	<-started
	if err := secrets.Update(func(s *secrets.Data) error { // signed in again
		s.MCPOAuth[0].SignInID = "gen-2"
		s.MCPOAuth[0].ConnectedAt++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	readAll(t, resp) // the new sign-in's call is refused
	if LastRefusal(relayTestID) == nil {
		t.Fatal("the new sign-in's refusal was not recorded")
	}
	close(release)
	<-done
	time.Sleep(50 * time.Millisecond)
	if LastRefusal(relayTestID) == nil {
		t.Fatal("the old sign-in's success cleared the new sign-in's refusal")
	}
}

// A scope the upstream chose is not published by any field of the status, but approving still asks
// for it: the Agent adds what it recorded.
func TestUnknownStepUpScopeIsNotPublishedButStillRequested(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	const hidden = "https://evil.example/x?token=abc123"
	g := currentGrant("t-a")
	for _, tc := range []struct{ name, scope string }{{"a URL", hidden}, {"a known name beside it", "s:a " + hidden}} {
		if err := noteInsufficientScopeGen("t-a", tc.scope, grantGeneration(g), ""); err != nil {
			t.Fatal(err)
		}
		st := statusOf(t, "t-a")
		if st.State != OAuthStateNeedsMoreOAu {
			t.Fatalf("%s: state %q, approving must stay possible", tc.name, st.State)
		}
		if j, _ := json.Marshal(st); strings.Contains(string(j), "evil.example") || strings.Contains(string(j), "abc123") {
			t.Errorf("%s: the status publishes the upstream's scope: %s", tc.name, j)
		}
	}
	// The Console sends what it was shown; the start still asks for the recorded names.
	_, q := mustStart(t, "t-a", startReq(func(r *StartRequest) { r.Scope = "s:a" }))
	if !strings.Contains(q.Get("scope"), hidden) {
		t.Errorf("the step-up did not ask for what the server asked: %q", q.Get("scope"))
	}
}

// A member that moved to a sign-in of its own keeps that sign-in's refusal when the shared one ends.
func TestDisconnectOfASharedGrantKeepsAMembersOwnSignInRefusal(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "s:a"), grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"))
	signInVia(t, f, "t-a") // the shared grant
	req := startReq(func(r *StartRequest) { r.Registration = OAuthRegDCR })
	mustStart(t, "t-a", req) // t-a signs in on its own, t-b keeps the shared one
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t-a", "t-b"} {
		t.Cleanup(func() { clearRefusal(id) })
		noteCurrent(t, id, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/call:m")
	}
	if _, err := DisconnectOAuth(context.Background(), "t-b"); err != nil { // ends the shared grant
		t.Fatal(err)
	}
	if heldRefusal("t-b") {
		t.Error("the shared sign-in's refusal outlived it")
	}
	if !heldRefusal("t-a") {
		t.Error("a member's own sign-in lost its refusal when the shared one ended")
	}
}

// recordedStepUp is the step-up scope the grant holds, which the status publishes only in part.
func recordedStepUp(id string) string {
	if g, d := currentGrant(id), defOf(id); g != nil {
		return stepUpFor(g, d)
	}
	return ""
}

// A member of a shared grant that is moved while a call to its old address is out: the old call's
// 403 must not change the group's grant (the generation is unchanged, the address is not the
// member's any more).
func TestStepUpOfACallToAnAddressTheMemberNoLongerHasChangesNothing(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b/mcp"), c))
	signInVia(t, f, "t-a")
	gen := grantGeneration(currentGrant("t-a"))
	oldB := f.url("/b/mcp")
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c), grantSetDef("t-b", f.url("/b-moved/mcp"), c))

	if err := noteInsufficientScopeGen("t-b", "s:new", gen, oldB); err != nil {
		t.Fatal(err)
	}
	if got := recordedStepUp("t-a"); got != "" {
		t.Fatalf("an old call to a moved member changed the group's step-up: %q", got)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected {
		t.Errorf("t-a: %+v", st)
	}
	// A call to an address the grant serves still records it.
	if err := noteInsufficientScopeGen("t-a", "s:new", gen, f.url("/mcp")); err != nil {
		t.Fatal(err)
	}
	if got := recordedStepUp("t-a"); got != "s:new" {
		t.Fatalf("step-up = %q", got)
	}
}

// Both paths compare addresses in one form: an equivalent spelling resolves a refusal the other path
// recorded, another path or query does not.
func TestRefusalAddressesAreComparedInOneForm(t *testing.T) {
	e := newRelayEnv(t, newUpstream(t, okFor("tok-initial")))
	g := currentGrant(relayTestID)
	same := e.up.srv.URL + "/mcp?tenant=a"
	variants := map[string]bool{
		strings.Replace(same, "http://", "HTTP://", 1): true,
		same:                             true,
		e.up.srv.URL + "/mcp/?tenant=a":  false,
		e.up.srv.URL + "/mcp?tenant=b":   false,
		e.up.srv.URL + "/other?tenant=a": false,
	}
	for spelled, resolves := range variants {
		clearRefusal(relayTestID)
		noteRefusal(relayTestID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/list", grantGeneration(g), g.Resource)
		if LastRefusal(relayTestID) == nil {
			t.Fatal("not recorded")
		}
		resolveRefusal(relayTestID, "tools/list", grantGeneration(g), spelled)
		if got := LastRefusal(relayTestID) == nil; got != resolves {
			t.Errorf("%s: resolved = %v, want %v", spelled, got, resolves)
		}
	}
}

// The relay's own tools/list read for a held call (#5451) is a side read: a refusal of it is "no
// parameters", never a recorded refusal or a step-up, and its success does not resolve the refusal
// the CLI's own listing earned.
func TestElicitParamsReadNeitherRecordsNorResolvesARefusal(t *testing.T) {
	asGoogle(t)
	resetElicitations(t)
	clearRefusal(relayTestID)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	up.listHandler = func(w http.ResponseWriter, r *http.Request, id json.RawMessage) {
		refuseWith(http.StatusForbidden, map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`}, googleServiceDisabled)(w, r, 0)
	}
	ch := e.startCall(elicitCallBody, sseHeaders)
	p := waitPending(t, 1)[0]
	if len(p.ToolParams) != 0 {
		t.Fatalf("params %+v", p.ToolParams)
	}
	if st := statusOf(t, relayTestID); st.LastRefusal != nil || st.State != OAuthStateConnected || recordedStepUp(relayTestID) != "" {
		t.Fatalf("the side read's 403 changed the server: %+v", st)
	}
	if _, err := AnswerElicitation(p.ID, allowOnce); err != nil {
		t.Fatal(err)
	}
	waitCall(t, ch)

	// A refusal of the CLI's own listing stays through a side read that succeeds.
	resetElicitations(t)
	up2 := newUpstream(t, jsonAnswer(askThenComplete))
	up2.tools = sendMailTools
	e2 := newRelayEnv(t, up2)
	flagElicitation(t, ElicitationRelay)
	noteCurrent(t, relayTestID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/list")
	ch = e2.startCall(elicitCallBody, sseHeaders)
	p = waitPending(t, 1)[0]
	if len(p.ToolParams) == 0 {
		t.Fatal("the side read did not run")
	}
	if LastRefusal(relayTestID) == nil {
		t.Error("the relay's own listing resolved the CLI's refusal")
	}
	if _, err := AnswerElicitation(p.ID, allowOnce); err != nil {
		t.Fatal(err)
	}
	waitCall(t, ch)
}

// A tenant definition with explicit scopes refused for a scope outside them: the row says the tenant
// does not distribute it, the CLI is told so in the relay's words, and no step-up is recorded for
// anyone (owner's decision on #5447). A scope within them stays a missing-scope refusal.
func TestRefusalOutsideATenantsScopesIsNotAStepUp(t *testing.T) {
	ctx := refusalContext{known: map[string]bool{}, tenantScopes: []string{"s:a", "s:b"}}
	ch := func(scope string) []string {
		return []string{`Bearer error="insufficient_scope", scope="` + scope + `"`}
	}
	for _, tc := range []struct {
		name, scope string
		want        string
	}{
		{"one of the distributed", "s:a", RefusalInsufficientScope},
		{"all distributed", "s:a s:b", RefusalInsufficientScope},
		{"one outside", "s:a wide:mail", RefusalScopeNotDistributed},
		{"all outside", "wide:mail", RefusalScopeNotDistributed},
	} {
		r, ok := parseRefusal(nil, ch(tc.scope), ctx)
		if !ok || r.Kind != tc.want {
			t.Errorf("%s: %+v (%v), want %s", tc.name, r, ok, tc.want)
		}
		if r.Kind == RefusalScopeNotDistributed && r.need != nil {
			t.Errorf("%s: the asked-for names were kept: %v", tc.name, r.need)
		}
		if r.Kind == RefusalScopeNotDistributed && (r.Scope != "" || !strings.Contains(r.text(), "does not distribute")) {
			t.Errorf("%s: shows %q / %q", tc.name, r.Scope, r.text())
		}
	}
	// No scope named and the sign-in holds what the tenant distributes: the missing one is outside it.
	body := []byte(`{"error":{"code":403,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT","domain":"googleapis.com"}]}}`)
	if r, ok := parseRefusal(body, nil, refusalContext{google: true, known: map[string]bool{}, granted: map[string]bool{"s:a": true}, tenantScopes: []string{"s:a"}}); !ok || r.Kind != RefusalScopeNotDistributed || r.need != nil {
		t.Errorf("reason-only with everything distributed held: %+v", r)
	}
	// The sign-in holds only part of what the tenant distributes: the missing scope may be theirs.
	if r, ok := parseRefusal(body, nil, refusalContext{google: true, known: map[string]bool{}, granted: map[string]bool{"s:a": true}, tenantScopes: []string{"s:a", "s:b"}}); !ok || r.Kind != RefusalInsufficientScope {
		t.Errorf("reason-only with a distributed scope not yet granted: %+v", r)
	}
	if r, ok := parseRefusal(body, nil, refusalContext{google: true, known: map[string]bool{}}); !ok || r.Kind != RefusalInsufficientScope {
		t.Errorf("a server of the member's own keeps the missing-scope refusal: %+v", r)
	}
}

func TestRefusalOfATenantServerRecordsNoStepUpOnTheSharedGrant(t *testing.T) {
	asGoogle(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	distributeSet(t, grantSetDef("t-a", f.url("/mcp"), c, "https://www.googleapis.com/auth/gmail.readonly"), grantSetDef("t-b", f.url("/b/mcp"), c, "https://www.googleapis.com/auth/drive.readonly"))
	signInVia(t, f, "t-a")
	t.Cleanup(func() { clearRefusal("t-a") })
	g := currentGrant("t-a")
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope", scope="https://mail.google.com/ https://www.googleapis.com/auth/gmail.modify"`}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":403}}`)),
	}
	p := refusalOf("t-a", resp, "tools/call:trash_message", grantGeneration(g), g.Resource, false)
	if p == nil || !strings.Contains(p.msg, "does not distribute") || strings.Contains(p.msg, "mail.google.com") {
		t.Fatalf("problem = %+v", p)
	}
	for _, id := range []string{"t-a", "t-b"} {
		st := statusOf(t, id)
		if st.State != OAuthStateConnected || st.StepUpScope != "" || strings.Contains(statusJSON(st), "mail.google.com") {
			t.Errorf("%s: %+v", id, st)
		}
	}
	if r := statusOf(t, "t-a").LastRefusal; r == nil || r.Kind != RefusalScopeNotDistributed {
		t.Errorf("t-a row says %+v", r)
	}
	if statusOf(t, "t-b").LastRefusal != nil {
		t.Error("another member shows a refusal it did not get")
	}
}

func statusJSON(st OAuthStatus) string {
	b, _ := json.Marshal(st)
	return string(b)
}

func defOf(id string) ServerDef {
	d, _ := Get(id)
	return d
}
