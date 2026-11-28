package mcpreg

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

const googleServiceDisabled = `{"error":{"code":403,"message":"Google Slides API has not been used in project 1 before or it is disabled. Visit https://evil.example/x","status":"PERMISSION_DENIED",` +
	`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED","domain":"googleapis.com","metadata":{"service":"slides.googleapis.com","consumer":"projects/1"}}]}}`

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
			`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`,
			[]string{"lacks a permission"}, RefusalInsufficientScope, "", ""},
		{"permission denied", nil, `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`,
			[]string{"permission denied"}, RefusalPermissionDenied, "", ""},
	} {
		for _, flagged := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: " (unflagged)", true: " (flagged)"}[flagged], func(t *testing.T) {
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
				if resp.Header.Get("Www-Authenticate") != "" || strings.Contains(b, "evil.example") || strings.Contains(b, "has not been used") {
					t.Errorf("the upstream's challenge or message reached the CLI: %v %q", resp.Header, b)
				}
				got := LastRefusal(relayTestID)
				if got == nil || got.Kind != tc.kind || got.Service != tc.service || got.Scope != tc.scope || got.At == 0 {
					t.Fatalf("last refusal = %+v", got)
				}
				if st := statusOf(t, relayTestID); st.LastRefusal == nil || st.LastRefusal.Kind != tc.kind {
					t.Errorf("status lacks the refusal: %+v", st.LastRefusal)
				}
			})
		}
	}
}

// What the relay cannot name is passed on as before (a 403 and the server's body), and a call that
// goes through forgets an earlier refusal.
func TestRelayLeavesAnUnnamedRefusalAndClearsOnSuccess(t *testing.T) {
	clearRefusal(relayTestID)
	e := newRelayEnv(t, newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		switch n {
		case 0:
			refuseWith(http.StatusForbidden, nil, `{"error":"nope"}`)(w, r, n)
		case 1:
			refuseWith(http.StatusForbidden, nil, googleServiceDisabled)(w, r, n)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{}}`)
		}
	}))
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	if b := readAll(t, resp); resp.StatusCode != http.StatusForbidden || b != `{"error":"nope"}` {
		t.Fatalf("an unnamed refusal came out as HTTP %d %q", resp.StatusCode, b)
	}
	if LastRefusal(relayTestID) != nil {
		t.Fatal("an unnamed refusal was recorded")
	}
	resp = e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	readAll(t, resp)
	if LastRefusal(relayTestID) == nil {
		t.Fatal("the named refusal was not recorded")
	}
	resp = e.do(http.MethodPost, relayPath(), strings.NewReader(elicitCallBody), sseHeaders)
	readAll(t, resp)
	if r := LastRefusal(relayTestID); r != nil {
		t.Fatalf("a call that went through left %+v", r)
	}
}

// A finished sign-in is what fixes a missing scope, so it forgets those refusals and no others.
func TestFinishedSignInForgetsScopeRefusalsOnly(t *testing.T) {
	noteRefusal("s1", Refusal{Kind: RefusalInsufficientScope, Scope: "x", At: 1})
	noteRefusal("s2", Refusal{Kind: RefusalServiceDisabled, Service: "docsmcp.googleapis.com", At: 1})
	t.Cleanup(func() { clearRefusal("s1"); clearRefusal("s2") })
	clearScopeRefusals()
	if LastRefusal("s1") != nil || LastRefusal("s2") == nil {
		t.Fatalf("s1 = %+v, s2 = %+v", LastRefusal("s1"), LastRefusal("s2"))
	}
}
