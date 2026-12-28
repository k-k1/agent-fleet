// Package tokengranttest is the token endpoints the tests of the grants and of their callers talk to.
package tokengranttest

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// SecondOrigin records every request it receives (Authorization and body), so a test can say
// that a redirect delivered nothing there.
type SecondOrigin struct {
	*httptest.Server
	hits atomic.Int32
	mu   sync.Mutex
	seen []string
}

// NewSecondOrigin starts one; t closes it.
func NewSecondOrigin(t *testing.T) *SecondOrigin {
	s := &SecondOrigin{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen = append(s.seen, r.Header.Get("Authorization")+"|"+string(b))
		s.mu.Unlock()
		_, _ = w.Write([]byte(`{"access_token":"stolen","refresh_token":"stolen","expires_in":60}`))
	}))
	t.Cleanup(s.Close)
	return s
}

// AssertUntouched fails t when a request arrived.
func (s *SecondOrigin) AssertUntouched(t *testing.T, what string) {
	t.Helper()
	if n := s.hits.Load(); n != 0 {
		t.Errorf("%s: the second origin received %d request(s): %q", what, n, s.seen)
	}
}

// Redirecting answers every request with code to target and counts its own hits.
func Redirecting(t *testing.T, code int, target string, hits *atomic.Int32) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, target, code)
	}))
	t.Cleanup(s.Close)
	return s
}

// RedirectCodes is every redirect status.
var RedirectCodes = []int{301, 302, 303, 307, 308}

// ResetThenServe resets the TCP connection for the first n requests (hijack + close, so
// the client sees "connection reset"/EOF exactly as on the affected deployments), then
// answers with ok. hits counts every request.
func ResetThenServe(t *testing.T, n int, ok func(w http.ResponseWriter)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if int(hits.Add(1)) <= n {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			if tc, isTCP := conn.(*net.TCPConn); isTCP {
				_ = tc.SetLinger(0) // RST rather than FIN
			}
			conn.Close()
			return
		}
		ok(w)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}
