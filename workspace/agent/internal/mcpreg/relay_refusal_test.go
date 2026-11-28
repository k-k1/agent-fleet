package mcpreg

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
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
	for _, sse := range []bool{false, true} {
		name := map[bool]string{false: "json", true: "stream"}[sse]
		t.Run(name, func(t *testing.T) {
			var mode string // what the upstream answers now
			answer := func(w http.ResponseWriter, r *http.Request, id string) {
				reply := map[string]string{
					"result": `{"jsonrpc":"2.0","id":` + id + `,"result":{}}`,
					"error":  `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-1,"message":"x"}}`,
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
			} {
				send(c.body, c.mode)
				if LastRefusal(relayTestID) == nil {
					t.Fatalf("%s resolved the refusal", c.what)
				}
			}
			send(elicitCallBody, "result")
			if LastRefusal(relayTestID) != nil {
				t.Fatal("the same tool's result did not resolve it")
			}
		})
	}
}

// A finished sign-in resolves a missing-scope refusal only for the servers its grant covers and
// only when the grant holds what was asked, from the completion itself, shared or own.
func TestFinishedSignInResolvesOnlyWhatItCoversAndGrants(t *testing.T) {
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	other := &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-2"}
	distributeSet(t,
		grantSetDef("t-a", f.url("/mcp"), c, "s:a"),
		grantSetDef("t-b", f.url("/b/mcp"), c, "s:b"),
		grantSetDef("t-x", f.url("/x/mcp"), other, "s:x"),
	)
	scopeRefusal := func(need ...string) Refusal { return Refusal{Kind: RefusalInsufficientScope, need: need, At: 1} }
	for _, id := range []string{"t-a", "t-b", "t-x", "t-y"} {
		t.Cleanup(func() { clearRefusal(id) })
	}
	noteRefusal("t-a", scopeRefusal("s:a"), "tools/call:m")
	noteRefusal("t-b", scopeRefusal("s:zzz"), "tools/call:m") // not what this grant holds
	noteRefusal("t-x", scopeRefusal(), "tools/call:m")        // another client's server, asked-for names unknown
	noteRefusal("t-y", Refusal{Kind: RefusalServiceDisabled, Service: "docsmcp.googleapis.com", At: 1}, "tools/call:m")

	signInVia(t, f, "t-a") // the shared grant of t-a and t-b

	if LastRefusal("t-a") != nil {
		t.Error("the covered, granted refusal stayed")
	}
	if LastRefusal("t-b") == nil {
		t.Error("a refusal for a scope the grant lacks was cleared")
	}
	if LastRefusal("t-x") == nil {
		t.Error("another grant's server was cleared by an unrelated sign-in")
	}
	if LastRefusal("t-y") == nil {
		t.Error("a disabled API is not fixed by a sign-in")
	}
}
