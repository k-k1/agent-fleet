package bootinstall

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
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
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
}

func TestEgressHost(t *testing.T) {
	if h := EgressHost(egressRefusedError{host: "a.example"}); h != "a.example" {
		t.Fatalf("host %q", h)
	}
	if h := EgressHost(ErrNetwork); h != "" {
		t.Fatalf("host %q for a non-egress error", h)
	}
}
