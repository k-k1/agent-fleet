package mcpreg

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestProbeReportsAnAuthenticatedRefusalOnlyForABoundGrant(t *testing.T) {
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

	r := probeGrantRefusal(ctx, d)
	if r == nil || r.Kind != RefusalServiceDisabled || r.Service != "slides.googleapis.com" {
		t.Fatalf("refusal = %+v", r)
	}
	if LastRefusal(relayTestID) == nil {
		t.Error("the refusal was not recorded for the Console")
	}
	if r := probeGrantRefusal(ctx, d); r != nil {
		t.Fatalf("an answered call reported %+v", r)
	}
	if LastRefusal(relayTestID) != nil {
		t.Error("an answered call left the refusal")
	}

	// A listing is not the success of a refused call of another tool.
	noteRefusal(relayTestID, Refusal{Kind: RefusalPermissionDenied, At: 1}, "tools/call:x")
	if r := probeGrantRefusal(ctx, d); r != nil || LastRefusal(relayTestID) == nil {
		t.Fatalf("a listing resolved a tool call's refusal: %+v / %+v", r, LastRefusal(relayTestID))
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
		if r := probeGrantRefusal(ctx, def); r != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if elsewhere.count() != 0 {
		t.Errorf("the grant's token was sent to another URL (%d requests)", elsewhere.count())
	}
	if up.count() != before {
		t.Errorf("a call that must not be made reached the server (%d -> %d)", before, up.count())
	}
}

// The test's ordinary entry runs the authenticated call too, also for a server that answers the
// unauthenticated listing with 401 (the usual protected server), and a named missing scope is
// recorded as the step-up the row offers.
func TestProbeEntryReportsARefusalForAProtectedServerWithAGrant(t *testing.T) {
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
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="https://www.googleapis.com/auth/gmail.modify"`)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`)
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
			Resource: f.url("/mcp"), Scope: "mcp:read", AccessToken: "tok", RefreshToken: "rt", ExpiresAt: now + 3600, ConnectedAt: now,
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	res := Probe(context.Background(), def)
	if res.Code != codeOAuthRequired || res.OAuth == nil {
		t.Fatalf("the unauthenticated test should still read OAuth required: %+v", res)
	}
	if res.Refusal == nil || res.Refusal.Kind != RefusalInsufficientScope || res.Refusal.Scope != "https://www.googleapis.com/auth/gmail.modify" {
		t.Fatalf("refusal = %+v", res.Refusal)
	}
	if st := statusOf(t, def.ID); st.State != OAuthStateNeedsMoreOAu || st.StepUpScope != "https://www.googleapis.com/auth/gmail.modify" {
		t.Errorf("the row is not offered the step-up: %+v", st)
	}
}
