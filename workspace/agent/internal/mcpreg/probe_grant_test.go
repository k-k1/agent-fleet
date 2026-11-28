package mcpreg

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// noteCurrent records a refusal for the server's current sign-in and address, as a call made now would.
func noteCurrent(t *testing.T, id string, r Refusal, key string) {
	t.Helper()
	g := currentGrant(id)
	if g == nil {
		t.Fatal("no grant")
	}
	noteRefusal(id, r, key, grantGeneration(g), g.Resource)
}

func TestProbeReportsAnAuthenticatedRefusalOnlyForABoundGrant(t *testing.T) {
	asGoogle(t)
	clearRefusal(relayTestID)
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("Authorization") != "Bearer tok-initial" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if n == 0 {
			refuseWith(http.StatusForbidden, nil, googleServiceDisabled)(w, r, n)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
	})
	newRelayEnv(t, up)
	d, _, err := relayTarget(relayTestID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	r := probeWithGrant(ctx, d).refusal
	if r == nil || r.Kind != RefusalServiceDisabled || r.Service != "slides.googleapis.com" {
		t.Fatalf("refusal = %+v", r)
	}
	if LastRefusal(relayTestID) == nil {
		t.Error("the refusal was not recorded for the Console")
	}
	if gp := probeWithGrant(ctx, d); gp.refusal != nil || gp.listing == nil {
		t.Fatalf("an answered listing reported %+v", gp)
	}
	if LastRefusal(relayTestID) != nil {
		t.Error("an answered call left the refusal")
	}

	// A listing is not the success of a refused call of another tool.
	noteCurrent(t, relayTestID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/call:x")
	if gp := probeWithGrant(ctx, d); gp.refusal != nil || LastRefusal(relayTestID) == nil {
		t.Fatalf("a listing resolved a tool call's refusal: %+v / %+v", gp, LastRefusal(relayTestID))
	}
	clearRefusal(relayTestID)

	// Not this grant's URL (a form edited to point elsewhere), no id (an unsaved form), or not OAuth:
	// nothing is sent.
	before := up.count()
	elsewhere := newUpstream(t, okFor("never"))
	moved := d
	moved.URL = elsewhere.srv.URL + "/mcp?tenant=a"
	noID := d
	noID.ID = ""
	static := d
	static.Auth = ""
	for name, def := range map[string]ServerDef{"moved": moved, "no id": noID, "static": static} {
		if gp := probeWithGrant(ctx, def); gp.refusal != nil || gp.listing != nil {
			t.Errorf("%s: %+v", name, gp)
		}
	}
	if elsewhere.count() != 0 {
		t.Errorf("the grant's token was sent to another URL (%d requests)", elsewhere.count())
	}
	if up.count() != before {
		t.Errorf("a call that must not be made reached the server (%d -> %d)", before, up.count())
	}
}

// protectedProbe stands up a server that answers an unauthenticated call with an OAuth challenge and
// the member's grant with whatever authed does, and saves a grant for it.
func protectedProbe(t *testing.T, authed func(w http.ResponseWriter, r *http.Request)) ServerDef {
	t.Helper()
	withTempCLIHomes(t)
	resetOAuthState(t)
	clearRefusal("mcp-probe01")
	f := newOAuthFake(t)
	f.challenge = `Bearer realm="mcp", resource_metadata="%PRM%"`
	issuer := f.url("")
	f.docs["/prm"] = f.prm(issuer)
	f.docs["/.well-known/oauth-authorization-server"] = asDoc(issuer, map[string]any{"registration_endpoint": issuer + "/register"})
	plain := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" && r.Header.Get("Authorization") == "Bearer tok" {
			authed(w, r)
			return
		}
		plain.ServeHTTP(w, r)
	})
	def := ServerDef{ID: "mcp-probe01", Name: "p", Origin: OriginUser, Transport: TransportHTTP, URL: f.url("/mcp"), Auth: AuthOAuth, Enabled: true, Targets: Targets{Session: true}}
	now := time.Now().Unix()
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCP = []ServerDef{def}
		s.MCPOAuth = []secrets.MCPOAuthGrant{{
			ServerID: def.ID, Issuer: issuer, Registration: OAuthRegDCR, ClientID: "c", TokenAuth: "none",
			Resource: f.url("/mcp"), Scope: "mcp:read", AccessToken: "tok", RefreshToken: "rt", ExpiresAt: now + 3600, ConnectedAt: now, SignInID: "gen-1",
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return def
}

// The test's ordinary entry runs the authenticated call too, also for a server that answers the
// unauthenticated listing with 401 (the usual protected server). A refusal is reported and a named
// missing scope recorded as the step-up; once the grant's listing comes back the test succeeds,
// keeping the OAuth findings, instead of going back to "sign-in required".
func TestProbeEntryFollowsAProtectedServerFromRefusedToListed(t *testing.T) {
	asGoogle(t)
	var mode atomic.Value
	mode.Store("refuse")
	def := protectedProbe(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "refuse":
			refuseWith(http.StatusForbidden, map[string]string{"WWW-Authenticate": `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`},
				`{"error":{"code":403,"status":"PERMISSION_DENIED"}}`)(w, r, 0)
		case "json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"},{"name":"b"}]}}`)
		case "stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"a\"}]}}\n\n")
		}
	})
	ctx := context.Background()

	res := Probe(ctx, def)
	if res.Code != codeOAuthRequired || res.OAuth == nil {
		t.Fatalf("the unauthenticated test should still read OAuth required: %+v", res)
	}
	if res.Refusal == nil || res.Refusal.Kind != RefusalInsufficientScope || res.Refusal.Scope != "https://www.googleapis.com/auth/gmail.modify" {
		t.Fatalf("refusal = %+v", res.Refusal)
	}
	if st := statusOf(t, def.ID); st.State != OAuthStateNeedsMoreOAu || st.StepUpScope != "https://www.googleapis.com/auth/gmail.modify" {
		t.Errorf("the row is not offered the step-up: %+v", st)
	}

	for want, count := range map[string]int{"json": 2, "stream": 1} {
		mode.Store(want)
		res = Probe(ctx, def)
		if !res.OK || res.ToolCount != count || res.Code == codeOAuthRequired || res.Refusal != nil {
			t.Fatalf("%s listing: %+v", want, res)
		}
		if res.OAuth == nil || !res.OAuth.Required {
			t.Errorf("%s listing lost the OAuth findings: %+v", want, res.OAuth)
		}
	}
	if LastRefusal(def.ID) != nil {
		t.Error("the listing left the refusal")
	}
}

// A slow answer to a call made before a new sign-in is not about the new sign-in: it must neither set
// the step-up nor leave a refusal on it. The 403's headers arrive first and its body waits for the new
// sign-in, so the check cannot be made on the headers alone.
func TestProbeAnswerForAnOldSignInDoesNotTouchTheNewOne(t *testing.T) {
	asGoogle(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var def ServerDef
	def = protectedProbe(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`)
		w.WriteHeader(http.StatusForbidden)
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`)
	})
	done := make(chan ProbeResult, 1)
	go func() { done <- Probe(context.Background(), def) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the authenticated call never reached the server")
	}
	// Signed in again meanwhile (another tab): a new sign-in of the same server.
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth[0].SignInID = "gen-2"
		s.MCPOAuth[0].ConnectedAt++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	res := <-done
	if res.Refusal == nil {
		t.Fatal("the test still reports what the server answered")
	}
	if st := statusOf(t, def.ID); st.State != OAuthStateConnected || st.StepUpScope != "" || st.LastRefusal != nil {
		t.Errorf("the old call's answer reached the new sign-in: %+v", st)
	}
}

// What counts as the listing: a finished result with a tools array (an empty one too). A failed,
// unfinished or malformed result is not a success and does not resolve a refusal; a stream the server
// keeps open after its answer does not hold the test.
func TestProbeListingMustBeAFinishedToolList(t *testing.T) {
	asGoogle(t)
	var body atomic.Value
	hold := make(chan struct{})
	def := protectedProbe(t, func(w http.ResponseWriter, r *http.Request) {
		b := body.Load().(string)
		if strings.HasPrefix(b, "stream:") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+strings.TrimPrefix(b, "stream:")+"\n\n")
			w.(http.Flusher).Flush()
			<-hold // the stream stays open after the answer
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, b)
	})
	t.Cleanup(func() { close(hold) }) // after the server's own cleanup is registered, so it runs first
	ok := func(result string) string { return `{"jsonrpc":"2.0","id":1,"result":` + result + `}` }
	for _, tc := range []struct {
		name, body string
		listed     bool
		count      int
	}{
		{"a tool list", ok(`{"tools":[{"name":"a"}]}`), true, 1},
		{"an empty list", ok(`{"tools":[]}`), true, 0},
		{"a failed result", ok(`{"isError":true,"content":[],"tools":[]}`), false, 0},
		{"an unfinished result", ok(`{"resultType":"input_required","tools":[]}`), false, 0},
		{"tools of the wrong type", ok(`{"tools":"nope"}`), false, 0},
		{"no tools member", ok(`{}`), false, 0},
		{"an error", `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"x"}}`, false, 0},
		{"a stream that stays open", "stream:" + ok(`{"tools":[{"name":"a"},{"name":"b"}]}`), true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body.Store(tc.body)
			noteCurrent(t, def.ID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/list")
			start := time.Now()
			res := Probe(context.Background(), def)
			if time.Since(start) > 3*time.Second {
				t.Fatal("the test waited for the stream to close")
			}
			if res.OK != tc.listed || res.ToolCount != tc.count {
				t.Fatalf("result = %+v", res)
			}
			if (LastRefusal(def.ID) == nil) != tc.listed {
				t.Errorf("refusal resolved = %v, want %v", LastRefusal(def.ID) == nil, tc.listed)
			}
		})
	}
}

// A refusal is dropped when the definition is re-pointed, and when the sign-in is replaced.
func TestRefusalIsNotShownForAnotherAddressOrSignIn(t *testing.T) {
	newRelayEnv(t, newUpstream(t, okFor("tok-initial")))
	noteCurrent(t, relayTestID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/call:x")
	if LastRefusal(relayTestID) == nil {
		t.Fatal("a current refusal is hidden")
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth[0].SignInID = "another-sign-in"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if LastRefusal(relayTestID) != nil {
		t.Error("a refusal of the previous sign-in is shown")
	}
	_ = strings.TrimSpace
}
