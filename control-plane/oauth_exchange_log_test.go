package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

// A provider outage reaches the member as "server_error" only; the log line has to carry the
// provider, the status and the error, and none of the token-shaped values the answer held.
func TestTokenExchangeFailureIsLogged(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			fastJiraRetry(t)
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"server_error","error_description":"degraded, ref ` + leakDesc +
					`","refresh_token":"` + leakRefresh + `"}`))
			}))
			t.Cleanup(srv.Close)
			oldJ, oldB := jiraTokenURL, bbTokenURL
			jiraTokenURL, bbTokenURL = srv.URL, srv.URL
			t.Cleanup(func() { jiraTokenURL, bbTokenURL = oldJ, oldB })
			buf := exchangeLog(t)

			state := f.connStart(t, p, f.alice, "")
			w := f.connCallback(p, f.alice.session, "", state)
			if !strings.Contains(w.Body.String(), "server_error") {
				t.Errorf("the member's page lost the provider's error: %s", w.Body.String())
			}
			lines := exchangeLines(buf)
			if len(lines) != 1 {
				t.Fatalf("want one line for one failed exchange (%d attempts), got %q", hits, lines)
			}
			for _, want := range []string{"provider=" + p.name, "status=500", `error="server_error"`, `error_description="degraded, ref [redacted]"`} {
				if !strings.Contains(lines[0], want) {
					t.Errorf("line %q lacks %s", lines[0], want)
				}
			}
			if strings.Contains(buf.String(), leakDesc) || strings.Contains(buf.String(), leakRefresh) {
				t.Errorf("a token-shaped value reached the log: %s", buf.String())
			}
		})
	}
}

// A transport failure has no status or body; the line says so and keeps the error.
func TestTokenExchangeTransportFailureIsLogged(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			fastJiraRetry(t)
			_, done := resetThenServe(t, 1000, nil)
			t.Cleanup(done)
			oldB := bbTokenURL
			bbTokenURL = jiraTokenURL
			t.Cleanup(func() { bbTokenURL = oldB })
			buf := exchangeLog(t)

			state := f.connStart(t, p, f.alice, "")
			f.connCallback(p, f.alice.session, "", state)
			lines := exchangeLines(buf)
			if len(lines) != 1 {
				t.Fatalf("want one line, got %q", lines)
			}
			if !strings.Contains(lines[0], "provider="+p.name) || !strings.Contains(lines[0], "transport error: ") {
				t.Errorf("line %q does not name the provider and the transport error", lines[0])
			}
		})
	}
}

func TestLogTokenExchangeFailureScrubs(t *testing.T) {
	code, secret := "auth-code-123", "client-secret-456"
	cases := []struct {
		name   string
		status int
		body   string
		err    error
		want   []string
	}{
		{"known values in the description", 401,
			`{"error":"invalid_client","error_description":"bad secret ` + secret + ` for code ` + code + `"}`, nil,
			[]string{"status=401", `error="invalid_client"`, `"bad secret [redacted] for code [redacted]"`}},
		{"tokens in a 200 without access_token stay out", 200,
			`{"refresh_token":"` + leakRefresh + `","token_type":"bearer"}`, nil,
			[]string{"status=200", `error=""`, `error_description=""`}},
		{"a body that is not JSON is only measured", 502, "<html>" + leakDesc + "</html>", nil,
			[]string{"status=502", "body not JSON (" + strconv.Itoa(len("<html>"+leakDesc+"</html>")) + " bytes)"}},
		{"a transport error is scrubbed too", 0, "", errors.New(`Post "https://auth.example/oauth/token": code=` + code + " " + leakDesc),
			[]string{`transport error: "Post \"https://auth.example/oauth/token\": code=[redacted] [redacted]"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf := exchangeLog(t)
			logTokenExchangeFailure("bitbucket", "t1", c.status, []byte(c.body), c.err, code, secret)
			got := buf.String()
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %s", got, w)
				}
			}
			for _, leak := range []string{code, secret, leakDesc, leakRefresh} {
				if strings.Contains(got, leak) {
					t.Errorf("%q leaks %q", got, leak)
				}
			}
		})
	}
}

// The description is the provider's free text: long or multi-line, it must not flood the log
// or forge a second line.
func TestScrubProviderTextBoundsAndQuotes(t *testing.T) {
	buf := exchangeLog(t)
	desc := strings.Repeat("word ", 200) + "\nforged line"
	logTokenExchangeFailure("jira", "t1", 500, []byte(`{"error":"server_error","error_description":"`+strings.ReplaceAll(desc, "\n", `\n`)+`"}`), nil)
	got := buf.String()
	if strings.Count(got, "\n") != 1 || strings.Contains(got, "forged line") {
		t.Errorf("the description was not bounded to one line: %q", got)
	}
	if !strings.Contains(got, "…") {
		t.Errorf("a long description was not marked as cut: %q", got)
	}
	if s := scrubProviderText("abc", 64, []string{"abc"}); s != "abc" {
		t.Errorf("a known value shorter than %d bytes was masked: %q", minKnownSecret, s)
	}
}
