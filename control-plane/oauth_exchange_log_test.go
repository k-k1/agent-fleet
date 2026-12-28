package main

import (
	"bytes"
	"context"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant/tokengranttest"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	oldJ, oldB := tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL
	tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL = srv.URL, srv.URL
	t.Cleanup(func() { tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL = oldJ, oldB })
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
					wantHits = tokengrant.JiraExchangeRetry.Attempts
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
			srv, _ := tokengranttest.ResetThenServe(t, 1000, nil)
			tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL = srv.URL, srv.URL // exchangeFixture puts them back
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

// fastJiraRetry swaps both policies' sleep for a recorder so no test waits real seconds,
// and returns the delays asked for.
func fastJiraRetry(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	sl := func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	idj := func(d time.Duration) time.Duration { return d }
	oldR, oldE := tokengrant.JiraRefreshRetry, tokengrant.JiraExchangeRetry
	tokengrant.JiraRefreshRetry.Sleep, tokengrant.JiraRefreshRetry.Jitter = sl, idj
	tokengrant.JiraExchangeRetry.Sleep, tokengrant.JiraExchangeRetry.Jitter = sl, idj
	t.Cleanup(func() { tokengrant.JiraRefreshRetry, tokengrant.JiraExchangeRetry = oldR, oldE })
	return &slept
}
