package tokengrant

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant/tokengranttest"
)

// The token exchange takes a JSON body, unlike Bitbucket's form + Basic. Sending it the
// Bitbucket way returns a 400 that reads like a misconfigured app.
func TestJiraExchangeCodeUsesJSONBody(t *testing.T) {
	var gotCT, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()

	tok, err := JiraExchangeCode(context.Background(), "cid", "csecret", "the-code", "https://af.example/cb")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if tok.AccessToken != "at" || tok.RefreshToken != "rt" || tok.ExpiresIn != 3600 {
		t.Errorf("token = %+v", tok)
	}
	if gotCT != "application/json" {
		t.Errorf("content-type = %q", gotCT)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil {
		t.Fatalf("body was not JSON: %s", gotBody)
	}
	// client_secret travels in the body, not in Basic auth.
	if sent["client_secret"] != "csecret" || sent["grant_type"] != "authorization_code" {
		t.Errorf("body = %v", sent)
	}
	if sent["redirect_uri"] != "https://af.example/cb" {
		t.Errorf("redirect_uri = %q", sent["redirect_uri"])
	}
}

func TestJiraExchangeCodeReportsRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()

	if _, err := JiraExchangeCode(context.Background(), "cid", "s", "bad", "https://af.example/cb"); err == nil {
		t.Fatal("a refused exchange was reported as success")
	} else if !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("error = %q, want the provider's own words", err)
	}
}

// Refresh is JSON too. A 4xx returns immediately as invalid_grant, meaning the user has to
// reconnect; only 5xx and 429 are retried, so a revoked authorization is not hammered.
func TestJiraRefreshGrant(t *testing.T) {
	fastJiraRetry(t)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":3600}`))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()

	tok, aerr := JiraRefresh(context.Background(), "cid", "s", "rt1")
	if aerr != nil {
		t.Fatalf("refresh: %v", aerr)
	}
	// Atlassian rotates the refresh token. Unless the new one is carried back, the Agent
	// keeps storing the old one and wedges at the next expiry.
	if tok.AccessToken != "at2" || tok.RefreshToken != "rt2" {
		t.Errorf("token = %+v", tok)
	}
	if hits != 2 {
		t.Errorf("hits = %d, want the 5xx to be retried once", hits)
	}

	hits = 0
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	defer srv2.Close()
	JiraTokenURL = srv2.URL
	_, aerr = JiraRefresh(context.Background(), "cid", "s", "revoked")
	if aerr == nil || aerr.Code != "invalid_grant" {
		t.Fatalf("aerr = %+v, want invalid_grant", aerr)
	}
	if hits != 1 {
		t.Errorf("hits = %d — a revoked refresh token must not be retried", hits)
	}
}

// fastJiraRetry swaps both policies' sleep for a recorder so no test waits real seconds,
// and returns the delays asked for.
func fastJiraRetry(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	sl := func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	idj := func(d time.Duration) time.Duration { return d }
	oldR, oldE := JiraRefreshRetry, JiraExchangeRetry
	JiraRefreshRetry.Sleep, JiraRefreshRetry.Jitter = sl, idj
	JiraExchangeRetry.Sleep, JiraExchangeRetry.Jitter = sl, idj
	t.Cleanup(func() { JiraRefreshRetry, JiraExchangeRetry = oldR, oldE })
	return &slept
}

// resetThenServe points the Jira token endpoint at tokengranttest.ResetThenServe.
func resetThenServe(t *testing.T, n int, ok func(w http.ResponseWriter)) (*atomic.Int32, func()) {
	t.Helper()
	srv, hits := tokengranttest.ResetThenServe(t, n, ok)
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	return hits, func() { JiraTokenURL = old }
}

func TestJiraExchangeCodeSucceedsAfterResets(t *testing.T) {
	slept := fastJiraRetry(t)
	hits, done := resetThenServe(t, 2, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	})
	defer done()
	tok, err := JiraExchangeCode(context.Background(), "cid", "s", "c", "https://af.example/cb")
	if err != nil {
		t.Fatalf("exchange after 2 resets: %v", err)
	}
	if tok.AccessToken != "at" || hits.Load() != 3 {
		t.Errorf("tok=%+v hits=%d, want success on the third attempt", tok, hits.Load())
	}
	if len(*slept) != 2 || (*slept)[1] <= (*slept)[0] {
		t.Errorf("backoff = %v, want two growing delays", *slept)
	}
}

func TestJiraExchangeCodeGivesUpOnPersistentResets(t *testing.T) {
	fastJiraRetry(t)
	hits, done := resetThenServe(t, 1000, nil)
	defer done()
	if _, err := JiraExchangeCode(context.Background(), "cid", "s", "c", "https://af.example/cb"); err == nil {
		t.Fatal("persistent resets reported as success")
	}
	if int(hits.Load()) != JiraExchangeRetry.Attempts {
		t.Errorf("hits = %d, want %d", hits.Load(), JiraExchangeRetry.Attempts)
	}
}

func TestJiraExchangeCodeDoesNotRetryPermanent4xx(t *testing.T) {
	slept := fastJiraRetry(t)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()
	_, err := JiraExchangeCode(context.Background(), "cid", "s", "used", "https://af.example/cb")
	if err == nil || !JiraCodeConsumed(err) {
		t.Fatalf("err = %v, want a consumed-code error", err)
	}
	if hits != 1 || len(*slept) != 0 {
		t.Errorf("hits=%d sleeps=%v — a permanent 4xx must return at once", hits, *slept)
	}
}

func TestJiraExchangeCodeRetries429And5xx(t *testing.T) {
	fastJiraRetry(t)
	for _, code := range []int{429, 502} {
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			if hits == 1 {
				w.WriteHeader(code)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"at","expires_in":60}`))
		}))
		old := JiraTokenURL
		JiraTokenURL = srv.URL
		_, err := JiraExchangeCode(context.Background(), "cid", "s", "c", "https://af.example/cb")
		JiraTokenURL = old
		srv.Close()
		if err != nil || hits != 2 {
			t.Errorf("status %d: err=%v hits=%d, want one retry then success", code, err, hits)
		}
	}
}

func TestJiraRefreshGrantSucceedsAfterResets(t *testing.T) {
	slept := fastJiraRetry(t)
	hits, done := resetThenServe(t, 3, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":3600}`))
	})
	defer done()
	tok, aerr := JiraRefresh(context.Background(), "cid", "s", "rt1")
	if aerr != nil {
		t.Fatalf("refresh after 3 resets: %v", aerr)
	}
	if tok.RefreshToken != "rt2" || hits.Load() != 4 || len(*slept) != 3 {
		t.Errorf("tok=%+v hits=%d sleeps=%v", tok, hits.Load(), *slept)
	}
}

// Whatever the policy, the delays plus attempts must stay inside what the Agent waits for
// (20 s on its CP call), and the backoff must reach seconds, since resets come in bursts.
func TestJiraRefreshRetryFitsTheAgentBudget(t *testing.T) {
	p := JiraRefreshRetry
	// Headroom for the handler's own work before the grant starts.
	if p.budget > 15*time.Second {
		t.Errorf("budget %v is not under the Agent's 20 s bridge timeout", p.budget)
	}
	if p.max < 2*time.Second {
		t.Errorf("max backoff %v is too short for bursty resets", p.max)
	}
}

// The budget is enforced for real: a hung endpoint with a tiny budget returns promptly
// instead of running attempts x attemptTimeout.
func TestJiraBackoffRespectsBudget(t *testing.T) {
	fastJiraRetry(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()
	b := JiraRefreshRetry
	b.budget, b.attemptTimeout = 200*time.Millisecond, 5*time.Second
	start := time.Now()
	if _, _, err := b.post(context.Background(), []byte(`{}`)); err == nil {
		t.Fatal("hung endpoint reported success")
	}
	if el := time.Since(start); el > 2*time.Second || el < 150*time.Millisecond {
		t.Errorf("took %v, want about the 200ms budget", el)
	}
}

func TestEqualJitterBounds(t *testing.T) {
	for i := 0; i < 200; i++ {
		d := equalJitter(time.Second)
		if d < 500*time.Millisecond || d > time.Second {
			t.Fatalf("jitter %v outside [d/2, d]", d)
		}
	}
}

// A response whose headers arrive and whose body is cut by a reset is a transport failure:
// the partial answer is discarded and the grant retried. For a refresh that means presenting
// the same, possibly already rotated, token again, which is safe only inside Atlassian's
// reuse interval (10 minutes); this test is the anchor for that dependency.
func TestJiraRefreshGrantRetriesAfterMidBodyReset(t *testing.T) {
	fastJiraRetry(t)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Content-Length", "200")
			_, _ = w.Write([]byte(`{"access_token":"at-partial","refresh_tok`))
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.SetLinger(0)
			}
			conn.Close()
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":3600}`))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()
	tok, aerr := JiraRefresh(context.Background(), "cid", "s", "rt1")
	if aerr != nil || tok.AccessToken != "at2" || tok.RefreshToken != "rt2" || hits != 2 {
		t.Fatalf("tok=%+v aerr=%v hits=%d, want the partial body discarded and a retry", tok, aerr, hits)
	}
}

// 408 and 425 are retried; the refresh must not call them a refused grant.
func TestJiraRefreshGrantTreatsProxyTimeoutsAsTransient(t *testing.T) {
	fastJiraRetry(t)
	for _, code := range []int{408, 425} {
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.WriteHeader(code)
		}))
		old := JiraTokenURL
		JiraTokenURL = srv.URL
		_, aerr := JiraRefresh(context.Background(), "cid", "s", "rt1")
		JiraTokenURL = old
		srv.Close()
		if aerr == nil || aerr.Code == "invalid_grant" || hits != JiraRefreshRetry.Attempts {
			t.Errorf("status %d: aerr=%+v hits=%d, want retries then jira_error", code, aerr, hits)
		}
	}
}

// A provider's error body is echoed to the page and the API error; it is clipped.
func TestJiraRefusalBodyIsClipped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(strings.Repeat("x", 100000)))
	}))
	defer srv.Close()
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()
	_, aerr := JiraRefresh(context.Background(), "cid", "s", "rt1")
	if aerr == nil || len(aerr.Message) > echoLimit+200 {
		t.Errorf("refresh message not clipped: %d", len(aerr.Message))
	}
	_, err := JiraExchangeCode(context.Background(), "cid", "s", "c", "https://af.example/cb")
	if err == nil || len(err.Error()) > echoLimit {
		t.Errorf("exchange message not clipped")
	}
}

// Closing the tab cancels the exchange instead of letting it run out its budget.
func TestJiraExchangeCodeHonoursContext(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)
	old := JiraTokenURL
	JiraTokenURL = srv.URL
	defer func() { JiraTokenURL = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := JiraExchangeCode(ctx, "cid", "s", "c", "https://af.example/cb"); err == nil {
		t.Fatal("cancelled exchange reported success")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("took %v after cancel", el)
	}
}

func TestBitbucketRefreshGrantRefusesRedirectAndDoesNotRetry(t *testing.T) {
	for _, code := range tokengranttest.RedirectCodes {
		other := tokengranttest.NewSecondOrigin(t)
		var first atomic.Int32
		bb := tokengranttest.Redirecting(t, code, other.URL+"/stolen", &first)
		old := BitbucketTokenURL
		BitbucketTokenURL = bb.URL
		_, aerr := BitbucketRefresh("key", "client-secret", "refresh-secret")
		BitbucketTokenURL = old
		if aerr == nil {
			t.Fatalf("%d: a redirected POST succeeded", code)
		}
		if aerr.Status == http.StatusBadGateway {
			t.Errorf("%d: a refusal must not look transient to the Agent (502): %+v", code, aerr)
		}
		if strings.Contains(aerr.Message, "client-secret") || strings.Contains(aerr.Message, "refresh-secret") {
			t.Errorf("%d: message quotes a secret: %q", code, aerr.Message)
		}
		other.AssertUntouched(t, "bitbucket refresh")
		if n := first.Load(); n != 1 {
			t.Errorf("%d: token endpoint saw %d requests, want 1 (not retried)", code, n)
		}
	}
}

func TestJiraRefreshGrantRefusesRedirectAndDoesNotRetry(t *testing.T) {
	fastJiraRetry(t)
	for _, code := range tokengranttest.RedirectCodes {
		other := tokengranttest.NewSecondOrigin(t)
		var first atomic.Int32
		at := tokengranttest.Redirecting(t, code, other.URL+"/stolen", &first)
		old := JiraTokenURL
		JiraTokenURL = at.URL
		_, aerr := JiraRefresh(context.Background(), "cid", "client-secret", "refresh-secret")
		JiraTokenURL = old
		if aerr == nil {
			t.Fatalf("%d: a redirected POST succeeded", code)
		}
		if aerr.Status == http.StatusBadGateway {
			t.Errorf("%d: a refusal must not look transient to the Agent (502): %+v", code, aerr)
		}
		other.AssertUntouched(t, "jira refresh")
		if n := first.Load(); n != 1 {
			t.Errorf("%d: token endpoint saw %d requests, want 1 (not retried)", code, n)
		}
	}
}

func TestJiraExchangeCodeRefusesRedirectAndDoesNotRetry(t *testing.T) {
	fastJiraRetry(t)
	for _, code := range tokengranttest.RedirectCodes {
		other := tokengranttest.NewSecondOrigin(t)
		var first atomic.Int32
		at := tokengranttest.Redirecting(t, code, other.URL+"/stolen", &first)
		old := JiraTokenURL
		JiraTokenURL = at.URL
		_, err := JiraExchangeCode(context.Background(), "cid", "client-secret", "code", "https://af.example/cb")
		JiraTokenURL = old
		if err == nil {
			t.Fatalf("%d: a redirected POST succeeded", code)
		}
		other.AssertUntouched(t, "jira exchange")
		if n := first.Load(); n != 1 {
			t.Errorf("%d: token endpoint saw %d requests, want 1 (not retried)", code, n)
		}
	}
}
