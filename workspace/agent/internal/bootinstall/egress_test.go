package bootinstall

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// refusingProxy answers every CONNECT with the status the egress gateway uses for a host that
// is not allowed, and counts them.
func refusingProxy(t *testing.T, status int) (*url.URL, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			n.Add(1)
		}
		http.Error(w, "egress blocked by policy", status)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, &n
}

func egressClient(proxy *url.URL) *http.Client {
	tr := egressTransport().(*http.Transport)
	tr.Proxy = http.ProxyURL(proxy)
	return &http.Client{Transport: tr}
}

func TestAGYEgressRefusalRecordsEgressAndNamesHost(t *testing.T) {
	f := newAGY(t, goodAGY, "")
	proxy, connects := refusingProxy(t, http.StatusForbidden)
	f.env.Client = egressClient(proxy)
	f.env.AgyBaseURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli"
	if rc := AGY(t.Context(), f.env); rc != ExitFailed {
		t.Fatalf("exit %d, want %d", rc, ExitFailed)
	}
	if got := f.statusText(); got != "agy\tfailed\tegress\n" {
		t.Fatalf("status %q, want the egress reason", got)
	}
	if out := f.out.String(); !strings.Contains(out, "storage.googleapis.com") {
		t.Fatalf("the log does not name the host to add:\n%s", out)
	}
	if n := connects.Load(); n != 1 {
		t.Fatalf("%d CONNECTs, want 1: a policy refusal must not be retried", n)
	}
}

func TestAGYProxyErrorOtherThan403StaysNetwork(t *testing.T) {
	f := newAGY(t, goodAGY, "")
	proxy, _ := refusingProxy(t, http.StatusBadGateway)
	f.env.Client = egressClient(proxy)
	f.env.AgyBaseURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli"
	ctx := t.Context()
	if rc := AGY(ctx, f.env); rc != ExitFailed {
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
