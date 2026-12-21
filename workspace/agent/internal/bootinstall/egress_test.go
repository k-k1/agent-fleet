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

// probeRig is a proxy in front of a TLS origin. A CONNECT to the allowed host is tunnelled to
// the origin, which answers every HEAD with `redirect` (or 200 when empty); a CONNECT to the
// refused host gets the given status and body, and any other CONNECT hangs when stall is set.
type probeRig struct {
	tr       *http.Transport
	origin   string       // https://host:port of the TLS origin, reachable without the proxy
	heads    atomic.Int32 // HEADs the origin saw
	plain    atomic.Int32 // non-CONNECT requests the proxy saw (a plaintext hop)
	connects atomic.Int32
}

func newProbeRig(t *testing.T, redirect string, status int, body string, stall bool) *probeRig {
	t.Helper()
	r := &probeRig{}
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodHead {
			// A probe moves no body: anything but HEAD would be the download itself.
			t.Errorf("origin got %s %s, want HEAD", req.Method, req.URL)
		}
		r.heads.Add(1)
		if redirect != "" {
			http.Redirect(w, req, redirect, http.StatusFound)
		}
	}))
	t.Cleanup(origin.Close)
	r.origin = origin.URL
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect {
			r.plain.Add(1)
			http.Error(w, "plain", http.StatusTeapot)
			return
		}
		r.connects.Add(1)
		switch {
		case strings.HasPrefix(req.Host, "example.com:"):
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
		case stall:
			<-req.Context().Done()
		default:
			http.Error(w, body, status)
		}
	}))
	t.Cleanup(proxy.Close)
	pu, _ := url.Parse(proxy.URL)
	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	r.tr = egressTransport()
	r.tr.Proxy = http.ProxyURL(pu)
	r.tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	return r
}

const (
	probeFirst   = "https://example.com/builds/cft/1/linux64/chrome-linux64.zip" // the allowed hop
	probeRefused = "https://storage.googleapis.com/chrome-for-testing-public/x.zip"
)

// RefusedHost names the host the proxy refuses, including one reached by a redirect: that is how
// cdn.playwright.dev (allowed) sends an x64 Chromium download to storage.googleapis.com (not).
// Only the Fleet allowlist refusal counts.
func TestRefusedHostFollowsRedirectsAndOnlyBlamesTheAllowlist(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"allowlist refusal": {http.StatusForbidden, "egress blocked by policy\n", "storage.googleapis.com"},
		"internal address":  {http.StatusForbidden, "egress to an internal address is not allowed", ""},
		"foreign proxy 403": {http.StatusForbidden, "<html>denied</html>", ""},
		"foreign prefix":    {http.StatusForbidden, "egress blocked by policy: contact the help desk", ""},
		"proxy failure":     {http.StatusBadGateway, "dial failed", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProbeRig(t, probeRefused, c.status, c.body, false)
			if got := refusedHost(t.Context(), r.tr, []string{probeFirst}); got != c.want {
				t.Fatalf("host %q, want %q", got, c.want)
			}
			if r.heads.Load() != 1 {
				t.Fatalf("the allowed hop was asked %d times, want 1: the probe did not go through the tunnel with a HEAD", r.heads.Load())
			}
		})
	}
}

// With several candidate URLs the first that is reachable does not end the probe: a later one
// is the refused one (the playwright CDN answers, the direct bucket URL is refused).
func TestRefusedHostProbesEveryUrlInOrder(t *testing.T) {
	r := newProbeRig(t, "", http.StatusForbidden, "egress blocked by policy", false)
	if got := refusedHost(t.Context(), r.tr, []string{probeFirst, probeRefused}); got != "storage.googleapis.com" {
		t.Fatalf("host %q", got)
	}
	if r.heads.Load() != 1 || r.connects.Load() != 2 {
		t.Fatalf("%d HEADs, %d CONNECTs, want 1 and 2", r.heads.Load(), r.connects.Load())
	}
	if got := refusedHost(t.Context(), r.tr, []string{probeFirst}); got != "" {
		t.Fatalf("host %q for a reachable URL", got)
	}
}

// A redirect onto plain HTTP is never followed, as the installers' curl (--proto-redir =https)
// would not, and a plain-HTTP URL is not probed at all.
func TestRefusedHostNeverSpeaksPlainHTTP(t *testing.T) {
	r := newProbeRig(t, "http://storage.googleapis.com/x.zip", http.StatusForbidden, "egress blocked by policy", false)
	if got := refusedHost(t.Context(), r.tr, []string{probeFirst, "http://example.com/x"}); got != "" {
		t.Fatalf("host %q", got)
	}
	if r.plain.Load() != 0 || r.connects.Load() != 1 {
		t.Fatalf("%d plain requests, %d CONNECTs, want 0 and 1", r.plain.Load(), r.connects.Load())
	}
}

// One stalled proxy costs one deadline, not one per URL, and with no proxy in play nothing is
// dialled at all.
func TestRefusedHostIsBoundedAndSkipsDirectConnections(t *testing.T) {
	old := egressProbeTimeout
	egressProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { egressProbeTimeout = old })

	r := newProbeRig(t, "", 0, "", true)
	var urls []string
	for i := 0; i < 8; i++ {
		urls = append(urls, fmt.Sprintf("%s?%d", probeRefused, i))
	}
	start := time.Now()
	if got := refusedHost(t.Context(), r.tr, urls); got != "" {
		t.Fatalf("host %q", got)
	}
	if d := time.Since(start); d > 1500*time.Millisecond { // eight deadlines would be 2.4s
		t.Fatalf("took %v for %d urls against a stalled proxy, want about one deadline", d, len(urls))
	}

	// No proxy function, or one that answers "direct": the origin must not be touched.
	for name, proxy := range map[string]func(*http.Request) (*url.URL, error){
		"nil":    nil,
		"direct": func(*http.Request) (*url.URL, error) { return nil, nil },
	} {
		direct := newProbeRig(t, "", 0, "", false)
		direct.tr.Proxy = proxy
		if got := refusedHost(t.Context(), direct.tr, []string{direct.origin}); got != "" || direct.connects.Load() != 0 || direct.heads.Load() != 0 {
			t.Fatalf("%s: host %q, %d CONNECTs, %d HEADs: a direct connection must not be probed", name, got, direct.connects.Load(), direct.heads.Load())
		}
	}
}

// A redirect hop that the proxy would not carry (NO_PROXY) is not followed: the probe never
// talks to anything but the proxy.
func TestRefusedHostDoesNotFollowAHopTheProxyWouldSkip(t *testing.T) {
	var direct atomic.Int32
	hop := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { direct.Add(1) }))
	t.Cleanup(hop.Close)
	r := newProbeRig(t, hop.URL+"/x.zip", http.StatusForbidden, "egress blocked by policy", false)
	viaProxyURL, _ := r.tr.Proxy(nil)
	r.tr.Proxy = func(req *http.Request) (*url.URL, error) {
		if req.URL.Host == strings.TrimPrefix(hop.URL, "https://") {
			return nil, nil // as ProxyFromEnvironment does for a NO_PROXY or loopback host
		}
		return viaProxyURL, nil
	}
	if got := refusedHost(t.Context(), r.tr, []string{probeFirst}); got != "" {
		t.Fatalf("host %q", got)
	}
	if direct.Load() != 0 {
		t.Fatalf("the hop was reached directly %d times", direct.Load())
	}
}
