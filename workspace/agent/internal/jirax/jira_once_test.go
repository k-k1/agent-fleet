package jirax

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// GetOnce sends one request whatever comes back: the watch source charges each request to its own
// budget and retries on its own schedule, so a hidden re-send would overrun Jira's limit.
func TestGetOnceNeverResends(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter)
		status int
		wait   time.Duration
		err    bool
	}{
		{"429", func(w http.ResponseWriter) { w.Header().Set("Retry-After", "90"); w.WriteHeader(429) }, 429, 90 * time.Second, false},
		{"503", func(w http.ResponseWriter) { w.WriteHeader(503) }, 503, 0, false},
		{"reset", resetConn, 0, 0, true},
		{"429 cut mid-body", func(w http.ResponseWriter) {
			conn, buf, _ := w.(http.Hijacker).Hijack()
			buf.WriteString("HTTP/1.1 429 Too Many Requests\r\nRetry-After: 60\r\nContent-Length: 100\r\n\r\n{")
			buf.Flush()
			conn.Close()
		}, 429, time.Minute, false},
		{"200 cut mid-body", cutMidBody, 0, 0, true},
		{"redirect", func(w http.ResponseWriter) { w.Header().Set("Location", "/elsewhere"); w.WriteHeader(http.StatusFound) }, 302, 0, false},
		{"ok", func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"key":"PROJ-7"}`)) }, 200, 0, false},
	} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); tc.answer(w) }))
		c := &secrets.JiraCreds{Site: srv.URL, Email: "me@example.com", Token: "fake-api-tok"}
		a, err := GetOnce(ctx, c, srv.URL+"/rest/api/3/issue/PROJ-7")
		srv.Close()
		if hits.Load() != 1 || a.Sent != 1 || a.Status != tc.status || a.RetryAfter != tc.wait || (err != nil) != tc.err {
			t.Errorf("%s: hits %d %+v %v", tc.name, hits.Load(), a, err)
		}
		if err != nil && strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%s: the error quotes the transport: %v", tc.name, err)
		}
	}
}

func TestGetOnceStopsAtTheDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c := &secrets.JiraCreds{Site: srv.URL, Email: "me@example.com", Token: "fake-api-tok"}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := GetOnce(ctx, c, srv.URL+"/x")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// Every GetOnce opens its own connection: a GET on a reused one that drops before the answer is
// re-sent by net/http without the caller knowing, past the budget.
func TestGetOnceReusesNoConnection(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := &secrets.JiraCreds{Site: srv.URL, Email: "me@example.com", Token: "fake-api-tok"}
	for range 3 {
		if _, err := GetOnce(context.Background(), c, srv.URL+"/x"); err != nil {
			t.Fatal(err)
		}
	}
	if conns.Load() != 3 {
		t.Fatalf("%d connections for 3 reads", conns.Load())
	}
}

// GetOnce never speaks HTTP/2, even to a server that offers it: that transport re-sends a GET on
// another connection after REFUSED_STREAM, past the budget.
func TestGetOnceSpeaksHTTP1Only(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Proto))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := jiraOnceTransport().(*http.Transport)
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	old := jiraOnceClient.Transport
	jiraOnceClient.Transport = tr
	t.Cleanup(func() { jiraOnceClient.Transport = old })
	c := &secrets.JiraCreds{Site: srv.URL, Email: "me@example.com", Token: "fake-api-tok"}
	a, err := GetOnce(context.Background(), c, srv.URL+"/x")
	if err != nil || string(a.Body) != "HTTP/1.1" {
		t.Fatalf("%q %v", a.Body, err)
	}
}
