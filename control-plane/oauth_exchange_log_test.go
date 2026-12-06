package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const exchangeLogPrefix = "oauth token exchange failed: "

// exchangeLog sends the standard logger to a buffer for the rest of the test.
func exchangeLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	t.Cleanup(captureLog(&buf))
	return &buf
}

// exchangeLines returns the token-exchange lines in buf, so another handler's logging cannot
// make or break an assertion.
func exchangeLines(buf *bytes.Buffer) []string {
	var out []string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, exchangeLogPrefix) {
			out = append(out, l)
		}
	}
	return out
}

// Token-shaped values assembled at run time, so no scanner sees a literal credential here.
var (
	leakDesc    = strings.Repeat("Zq9", 14)
	leakRefresh = strings.Repeat("Rt7x", 10)
)

// exchangeFixture is a member ready to finish a connection, with both providers' token
// endpoints pointed at h.
func exchangeFixture(t *testing.T, h http.HandlerFunc) (*mcpClientFixture, string) {
	t.Helper()
	f := newMCPClientFixture(t)
	connSeedApps(t, f)
	fastJiraRetry(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldJ, oldB := jiraTokenURL, bbTokenURL
	jiraTokenURL, bbTokenURL = srv.URL, srv.URL
	t.Cleanup(func() { jiraTokenURL, bbTokenURL = oldJ, oldB })
	ms, err := f.st.ListMemberships(context.Background(), f.alice.ident.ID)
	if err != nil || len(ms) == 0 {
		t.Fatal(err)
	}
	return f, ms[0].TenantID
}

// Each way the provider can refuse yields exactly one line, after Jira's retries, with the
// provider, tenant, status and error, and none of the credentials the answer held.
func TestTokenExchangeFailureIsLogged(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		retried    bool // Jira retries a transient status
		want       []string
		pageWanted string
	}{
		{"outage", 500,
			`{"error":"server_error","error_description":"degraded, ref ` + leakDesc + `","refresh_token":"` + leakRefresh + `"}`,
			true, []string{"status=500", `error="server_error"`, `error_description="degraded, ref [redacted]"`}, "server_error"},
		{"refused code", 400, `{"error":"invalid_grant","error_description":"code used"}`,
			false, []string{"status=400", `error="invalid_grant"`, `error_description="code used"`}, ""},
		// A short token in the answer is masked where the description echoes it.
		{"200 without access_token", 200, `{"refresh_token":"rtShort-9xk","error_description":"echo rtShort-9xk"}`,
			false, []string{"status=200", `error=""`, `error_description="echo [redacted]"`}, ""},
		// Past the 4 KiB the page clips to, the error code still comes from the whole answer.
		{"long error answer", 503, `{"error":"server_error","pad":"` + strings.Repeat("a ", 3000) + `"}`,
			true, []string{"status=503", `error="server_error"`}, ""},
	}
	for _, p := range connProviders {
		for _, c := range cases {
			t.Run(p.name+"/"+c.name, func(t *testing.T) {
				var hits atomic.Int32
				f, tenant := exchangeFixture(t, func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.body))
				})
				buf := exchangeLog(t)

				state := f.connStart(t, p, f.alice, "")
				w := f.connCallback(p, f.alice.session, "", state)
				if c.pageWanted != "" && !strings.Contains(w.Body.String(), c.pageWanted) {
					t.Errorf("the member's page lost the provider's error: %s", w.Body.String())
				}
				wantHits := 1
				if c.retried && p.name == "jira" {
					wantHits = jiraExchangeRetry.attempts
				}
				if int(hits.Load()) != wantHits {
					t.Errorf("token endpoint saw %d requests, want %d", hits.Load(), wantHits)
				}
				lines := exchangeLines(buf)
				if len(lines) != 1 {
					t.Fatalf("want one line for one failed exchange, got %q", lines)
				}
				for _, want := range append([]string{"provider=" + p.name, "tenant=" + tenant}, c.want...) {
					if !strings.Contains(lines[0], want) {
						t.Errorf("line %q lacks %s", lines[0], want)
					}
				}
				for _, leak := range []string{leakDesc, leakRefresh, "rtShort-9xk", "a a a"} {
					if strings.Contains(buf.String(), leak) {
						t.Errorf("%q reached the log: %s", leak, buf.String())
					}
				}
			})
		}
	}
}

// A transport failure has no status or body; the line names the endpoint's host and the
// error. A reset mid-body counts as one too, whatever the status line said.
func TestTokenExchangeTransportFailureIsLogged(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name+"/reset", func(t *testing.T) {
			f, tenant := exchangeFixture(t, func(http.ResponseWriter, *http.Request) {})
			_, done := resetThenServe(t, 1000, nil)
			t.Cleanup(done)
			bbTokenURL = jiraTokenURL
			buf := exchangeLog(t)

			f.connCallback(p, f.alice.session, "", f.connStart(t, p, f.alice, ""))
			lines := exchangeLines(buf)
			if len(lines) != 1 {
				t.Fatalf("want one line, got %q", lines)
			}
			if !strings.Contains(lines[0], "provider="+p.name+" tenant="+tenant+` transport error: "Post: `) {
				t.Errorf("line %q does not name the provider, tenant and the failed call", lines[0])
			}
		})
		t.Run(p.name+"/reset mid-body", func(t *testing.T) {
			f, _ := exchangeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_`))
			})
			buf := exchangeLog(t)

			f.connCallback(p, f.alice.session, "", f.connStart(t, p, f.alice, ""))
			lines := exchangeLines(buf)
			if len(lines) != 1 || !strings.Contains(lines[0], "transport error: ") || strings.Contains(lines[0], "status=") {
				t.Errorf("want one transport line, got %q", lines)
			}
		})
		// A redirect's error carries the provider's Location, query and all: in the URL when
		// it is refused, inside the inner error when it cannot be parsed.
		for name, loc := range map[string]string{
			"refused redirect":     "https://elsewhere.example/cb?leak=ab%2Fc",
			"unparseable Location": "https://elsewhere.example/%zz?leak=ab%2Fc",
		} {
			t.Run(p.name+"/"+name, func(t *testing.T) {
				f, _ := exchangeFixture(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", loc)
					w.WriteHeader(http.StatusTemporaryRedirect)
				})
				buf := exchangeLog(t)

				f.connCallback(p, f.alice.session, "", f.connStart(t, p, f.alice, ""))
				lines := exchangeLines(buf)
				if len(lines) != 1 || !strings.Contains(lines[0], "transport error: ") {
					t.Fatalf("want one transport line, got %q", lines)
				}
				if strings.Contains(buf.String(), "leak=") || strings.Contains(buf.String(), "elsewhere") {
					t.Errorf("the Location reached the log: %s", lines[0])
				}
			})
		}
	}
}

func TestLogTokenExchangeFailureScrubs(t *testing.T) {
	code, secret, basic := "prefix-abc/+x", "prefix-abc/+xdef<123>", "Y2lkOnNl/Y3JldA=="
	cases := []struct {
		name   string
		status int
		body   string
		err    error
		want   []string
		leaks  []string
	}{
		{"known values in the description", 401,
			`{"error":"invalid_client","error_description":"bad secret ` + secret + ` basic ` + basic + `"}`, nil,
			[]string{"status=401", `error="invalid_client"`, `"bad secret [redacted] basic [redacted]"`},
			[]string{"def", "Y3JldA"}},
		// Bitbucket gets the code form-encoded, Jira the secret JSON-escaped; either may come back.
		{"known values as encoded in the request", 400,
			`{"error":"invalid_grant","error_description":"got ` + url.QueryEscape(code) + ` and ` + `prefix-abc/+xdef\\u003c123\\u003e"}`, nil,
			[]string{`"got [redacted] and [redacted]"`}, []string{"2Bx", "def"}},
		// A token is masked in both fields, whatever its key's case and however often it repeats.
		{"tokens under any key", 400,
			`{"Refresh_Token":"rtA-short1","refresh_token":"rtB-short2","Error":"invalid_grant","error_description":"rtA-short1 rtB-short2"}`, nil,
			[]string{`error="invalid_grant"`, `error_description="[redacted] [redacted]"`}, []string{"rtA", "rtB"}},
		{"a token echoed as the error code", 200,
			`{"refresh_token":"rtShort-9xk","accessToken":"atShort-7q","error":"rtShort-9xk atShort-7q"}`, nil,
			[]string{`error="[redacted] [redacted]"`}, []string{"rtShort", "atShort"}},
		// A credential member is masked whatever it holds, the token after "Bearer " included.
		{"an authorization member", 400,
			`{"error":"invalid_client","authorization":"Bearer bShort-42","error_description":"sent bShort-42"}`, nil,
			[]string{`error="invalid_client"`, `error_description="sent [redacted]"`}, []string{"bShort"}},
		// A word under an unforeseen name is masked; a sentence repeating the description is not.
		{"other members", 400,
			`{"error":"invalid_request","ref":"sessShort1","message":"redirect uri mismatch","error_description":"redirect uri mismatch for sessShort1"}`, nil,
			[]string{`error_description="redirect uri mismatch for [redacted]"`}, []string{"sessShort1"}},
		{"a huge answer is only measured", 500,
			`{"error":"server_error","error_description":"` + strings.Repeat("aaaaaa", 20000) + `"}`, nil,
			[]string{"status=500", "body too large to read ("}, []string{"aaaaaa"}},
		// Anything but exactly one object yields nothing from it.
		{"an object cut short", 500, `{"error":"server_error","error_description":"visible-desc"`, nil,
			[]string{"body not a JSON object ("}, []string{"visible-desc", "server_error"}},
		{"an object followed by more data", 500, `{"error":"server_error","error_description":"visible-desc"} {}`, nil,
			[]string{"body not a JSON object ("}, []string{"visible-desc", "server_error"}},
		// The code survives an answer that repeats it, or a later member of another type.
		{"an error code repeated in another member", 400, `{"error":"invalid_grant","error_code":"invalid_grant"}`, nil,
			[]string{`error="invalid_grant"`}, nil},
		// An error-named member holding a real credential stays masked in both fields.
		{"an error_token member holding a credential", 400,
			`{"error":"rtShort-9xk","error_token":"rtShort-9xk"}`, nil,
			[]string{`error="[redacted]"`}, []string{"rtShort"}},
		{"an error_token member holding a Bearer value", 400,
			`{"error":"invalid_grant","error_token":"Bearer bShort-42","error_description":"sent bShort-42"}`, nil,
			[]string{`error="invalid_grant"`, `error_description="sent [redacted]"`}, []string{"bShort"}},
		// A diagnostic member named like a credential must not mask the code it repeats.
		{"an error_key member repeating the code", 400, `{"error":"invalid_grant","error_key":"invalid_grant","error_token":"invalid_grant"}`, nil,
			[]string{`error="invalid_grant"`}, nil},
		{"a later error member of another type", 500, `{"error":"server_error","Error":null}`, nil,
			[]string{`error="server_error"`}, nil},
		{"tokens in a 200 without access_token stay out", 200,
			`{"refresh_token":"` + leakRefresh + `","token_type":"bearer"}`, nil,
			[]string{"status=200", `error=""`, `error_description=""`}, []string{leakRefresh}},
		{"a field of another type keeps the error", 500,
			`{"error":"server_error","error_description":{"message":"unavailable"}}`, nil,
			[]string{`error="server_error"`, `error_description=""`}, nil},
		{"a body that is not JSON is only measured", 502, "<html>" + leakDesc + "</html>", nil,
			[]string{"status=502", "body not a JSON object (" + strconv.Itoa(len("<html>"+leakDesc+"</html>")) + " bytes)"},
			[]string{leakDesc}},
		{"a transport error is scrubbed too", 0, "", errors.New("dial: code " + code + " " + leakDesc),
			[]string{`transport error: "dial: code [redacted] [redacted]"`}, []string{leakDesc}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf := exchangeLog(t)
			logTokenExchangeFailure("bitbucket", "t1", c.status, []byte(c.body), c.err, code, secret, basic)
			got := buf.String()
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %s", got, w)
				}
			}
			for _, leak := range c.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("%q leaks %q", got, leak)
				}
			}
		})
	}
}

// The description is the provider's free text: control characters are escaped, so it cannot
// forge a second line, and a long one is cut.
func TestScrubProviderTextBoundsAndQuotes(t *testing.T) {
	buf := exchangeLog(t)
	logTokenExchangeFailure("jira", "t1", 500, []byte(`{"error":"server_error","error_description":"a\nforged line\u0007"}`), nil)
	got := buf.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, `error_description="a\nforged line\a"`) {
		t.Errorf("the description was not escaped onto one line: %q", got)
	}

	buf.Reset()
	logTokenExchangeFailure("jira", "t1", 500, []byte(`{"error":"server_error","error_description":"`+strings.Repeat("word ", 200)+`"}`), nil)
	if got := buf.String(); !strings.Contains(got, "…") || len(got) > 600 {
		t.Errorf("a long description was not cut: %d bytes", len(got))
	}
	if s := scrubProviderText("abc", 64, []string{"abc"}); s != "abc" {
		t.Errorf("a known value shorter than %d bytes was masked: %q", minKnownSecret, s)
	}
}

// Masking a description in which many values overlap densely costs memory in proportion to
// the text, not to the number of matches.
func TestScrubProviderTextDenseMatchesStayBounded(t *testing.T) {
	var body strings.Builder
	body.WriteString(`{"error":"server_error","error_description":"` + strings.Repeat("a", 6800) + `"`)
	for n := 6; n <= 40; n++ {
		body.WriteString(`,"k` + strconv.Itoa(n) + `":"` + strings.Repeat("a", n) + `"`)
	}
	body.WriteString("}")
	if body.Len() > exchangeLogMaxBody {
		t.Fatalf("the fixture (%d bytes) is past the cap and would test nothing", body.Len())
	}
	buf := exchangeLog(t)
	// TotalAlloc counts every goroutine; the least of a few runs is this call's own.
	least := ^uint64(0)
	for range 3 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		logTokenExchangeFailure("bitbucket", "t1", 500, []byte(body.String()), nil)
		runtime.ReadMemStats(&after)
		least = min(least, after.TotalAlloc-before.TotalAlloc)
	}
	if !strings.Contains(buf.String(), `error_description="[redacted]"`) {
		t.Errorf("the description was not masked whole: %q", buf.String())
	}
	if least > 2<<20 {
		t.Errorf("masking allocated %d bytes for an %d-byte answer", least, body.Len())
	}
}
