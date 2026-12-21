package bootinstall

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const agyEgressBase = "https://storage.googleapis.com/antigravity-public/antigravity-cli"

// proxyAnswering is a proxy that answers every CONNECT with the given status and body, and
// counts the CONNECTs.
func proxyAnswering(t *testing.T, status int, body string) (*url.URL, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			n.Add(1)
		}
		http.Error(w, body, status)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, &n
}

// productionClient is DefaultEnv's own client with only the proxy choice replaced, so the test
// fails when the production transport loses the hook.
func productionClient(t *testing.T, proxy *url.URL) *http.Client {
	t.Helper()
	c := DefaultEnv(false).Client
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("DefaultEnv client transport is %T, want *http.Transport", c.Transport)
	}
	tr.Proxy = http.ProxyURL(proxy)
	return c
}

func agyWithProxy(t *testing.T, status int, body string) (*agyFixture, *atomic.Int32) {
	t.Helper()
	f := newAGY(t, goodAGY, "")
	proxy, connects := proxyAnswering(t, status, body)
	f.env.Client = productionClient(t, proxy)
	f.env.AgyBaseURL = agyEgressBase
	return f, connects
}

func TestAGYEgressRefusalRecordsEgressAndNamesHost(t *testing.T) {
	f, connects := agyWithProxy(t, http.StatusForbidden, "egress blocked by policy")
	if rc := AGY(t.Context(), f.env); rc != ExitFailed {
		t.Fatalf("exit %d, want %d", rc, ExitFailed)
	}
	if got := f.statusText(); got != "agy\tfailed\tegress\n" {
		t.Fatalf("status %q, want the egress reason", got)
	}
	if out := f.out.String(); !strings.Contains(out, "add storage.googleapis.com to the egress allowlist") {
		t.Fatalf("the log does not tell which host to add:\n%s", out)
	}
	if n := connects.Load(); n != 1 {
		t.Fatalf("%d CONNECTs, want 1: a policy refusal must not be retried", n)
	}
}

// The host comes from the CONNECT the transport built, through Client.Do and Env.get.
func TestEgressRefusalErrorCarriesTheHost(t *testing.T) {
	f, _ := agyWithProxy(t, http.StatusForbidden, "egress blocked by policy\n")
	_, err := f.env.Client.Get(agyEgressBase + "/x")
	if h := EgressHost(err); h != "storage.googleapis.com" {
		t.Fatalf("host %q from %v", h, err)
	}
	err = f.env.get(t.Context(), agyEgressBase+"/x", t.TempDir()+"/out")
	if h := EgressHost(err); h != "storage.googleapis.com" || !errors.Is(err, ErrEgressRefused) || classify(err) != ReasonEgress {
		t.Fatalf("host %q, class %q from %v", h, classify(err), err)
	}
}

// Only the Fleet proxy's allowlist refusal is "add the host": a 403 for an internal address, a
// foreign proxy's own 403 and a proxy failure stay "network", as before.
func TestAGYProxyRefusalsOtherThanTheAllowlistStayNetwork(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"internal address": {http.StatusForbidden, "egress to an internal address is not allowed"},
		"foreign proxy":    {http.StatusForbidden, "<html>Access denied by corporate policy</html>"},
		"bad gateway":      {http.StatusBadGateway, "upstream dial failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := agyWithProxy(t, c.status, c.body)
			if rc := AGY(t.Context(), f.env); rc != ExitFailed {
				t.Fatalf("exit %d, want %d", rc, ExitFailed)
			}
			if got := f.statusText(); got != "agy\tfailed\tnetwork\n" {
				t.Fatalf("status %q, want network", got)
			}
		})
	}
}

// A 403 the origin answers inside an established tunnel is not a policy refusal.
func TestAGYOriginForbiddenInsideTunnelStaysNetwork(t *testing.T) {
	var reached atomic.Int32
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		http.Error(w, "Forbidden", http.StatusForbidden)
	}))
	t.Cleanup(origin.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dst, err := net.Dial("tcp", origin.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		src, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			dst.Close()
			return
		}
		io.WriteString(src, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(dst, src); dst.Close() }()
		io.Copy(src, dst)
		src.Close()
	}))
	t.Cleanup(proxy.Close)
	pu, _ := url.Parse(proxy.URL)

	f := newAGY(t, goodAGY, "")
	c := productionClient(t, pu)
	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
	f.env.Client = c
	f.env.AgyBaseURL = "https://example.com/antigravity-public/antigravity-cli"
	if rc := AGY(t.Context(), f.env); rc != ExitFailed {
		t.Fatalf("exit %d, want %d", rc, ExitFailed)
	}
	if got := f.statusText(); got != "agy\tfailed\tnetwork\n" {
		t.Fatalf("status %q, want network", got)
	}
	if n := reached.Load(); n != 1 {
		t.Fatalf("the origin was reached %d times, want 1 (a 4xx is not retried): the test did not go through the tunnel", n)
	}
}

// A proxy that sends the 403's headers and stalls on the body must not hold the download: the
// call fails promptly and the connection to the proxy is closed.
func TestStalledRefusalBodyDoesNotHoldTheDownload(t *testing.T) {
	old := egressBodyWait
	egressBodyWait = 100 * time.Millisecond
	t.Cleanup(func() { egressBodyWait = old })

	closed := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 25\r\n\r\negress") // the rest never comes
		io.Copy(io.Discard, conn)                                                          // returns when the client closes
		close(closed)
	}))
	t.Cleanup(proxy.Close)
	pu, _ := url.Parse(proxy.URL)
	c := productionClient(t, pu)
	c.Timeout = 30 * time.Second

	start := time.Now()
	_, err := c.Get(agyEgressBase + "/x")
	if err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v, want a prompt failure", d)
	}
	if classify(fmt.Errorf("%w: %w", ErrNetwork, err)) != ReasonNetwork {
		t.Fatalf("a refusal that cannot be confirmed must stay network: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection to the proxy was left open")
	}
}

func TestEgressHost(t *testing.T) {
	if h := EgressHost(egressRefusedError{host: "a.example"}); h != "a.example" {
		t.Fatalf("host %q", h)
	}
	if h := EgressHost(ErrNetwork); h != "" {
		t.Fatalf("host %q for a non-egress error", h)
	}
}

// RefusedHost names the host the proxy refuses, including one reached by a redirect: that is how
// cdn.playwright.dev (allowed) sends an x64 Chromium download to storage.googleapis.com (not).
func TestRefusedHostFollowsRedirectsAndOnlyBlamesTheAllowlist(t *testing.T) {
	for name, c := range map[string]struct {
		connectStatus int
		connectBody   string
		want          string
	}{
		"allowlist refusal": {http.StatusForbidden, "egress blocked by policy", "storage.googleapis.com"},
		"internal address":  {http.StatusForbidden, "egress to an internal address is not allowed", ""},
		"foreign proxy 403": {http.StatusForbidden, "<html>denied</html>", ""},
		"proxy failure":     {http.StatusBadGateway, "dial failed", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var heads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodConnect {
					http.Error(w, c.connectBody, c.connectStatus)
					return
				}
				heads.Add(1)
				// The allowed first hop, sent on to the refused host.
				http.Redirect(w, r, "https://storage.googleapis.com/chrome-for-testing-public/x.zip", http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			pu, _ := url.Parse(srv.URL)
			tr := egressTransport()
			tr.Proxy = http.ProxyURL(pu)
			got := refusedHost(t.Context(), tr, "http://cdn.playwright.dev/builds/cft/1/linux64/chrome-linux64.zip")
			if got != c.want {
				t.Fatalf("host %q, want %q", got, c.want)
			}
			if heads.Load() != 1 {
				t.Fatalf("the first hop was asked %d times, want 1: the probe did not follow the redirect", heads.Load())
			}
		})
	}
}

// Nothing refused: the probe answers "" and the download's own error stands.
func TestRefusedHostEmptyWhenReachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(srv.Close)
	pu, _ := url.Parse(srv.URL)
	tr := egressTransport()
	tr.Proxy = http.ProxyURL(pu)
	if got := refusedHost(t.Context(), tr, "http://cdn.playwright.dev/x"); got != "" {
		t.Fatalf("host %q for a reachable URL", got)
	}
}
