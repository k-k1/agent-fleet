package mcpcatalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
)

func TestParseBaseRefuses(t *testing.T) {
	for _, s := range []string{
		"http://registry.example.com",
		"ftp://registry.example.com",
		"https://user:pw@registry.example.com",
		"https://registry.example.com?x=1",
		"https://registry.example.com#frag",
		"https:///path-only",
		"registry.example.com",
	} {
		if _, err := parseBase(s); err == nil {
			t.Errorf("parseBase(%q) accepted", s)
		}
	}
	if u, err := parseBase("https://registry.example.com/sub/"); err != nil || u.String() != "https://registry.example.com/sub" {
		t.Errorf("parseBase with a path = %v, %v", u, err)
	}
}

// The production constructors dial public addresses only: the loopback test server is
// refused before any request is sent.
func TestProductionClientsArePublicOnly(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/lookup?name=com.notion%2Fmcp", readTestdata(t, "mcporigin/lookup_com.notion_mcp.json"))
	oc, err := NewOriginClient(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = oc.Lookup(context.Background(), "com.notion/mcp")
	if !errors.Is(err, egressallow.ErrRefusedAddr) {
		t.Fatalf("Lookup on loopback = %v, want ErrRefusedAddr", err)
	}
	rc, err := NewRegistryClient(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rc.Latest(context.Background(), "com.notion/mcp")
	if !errors.Is(err, egressallow.ErrRefusedAddr) {
		t.Fatalf("Latest on loopback = %v, want ErrRefusedAddr", err)
	}
	if n := len(fs.requests()); n != 0 {
		t.Fatalf("server saw %d requests", n)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle("/v0/shortlist.json", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere.json", http.StatusFound)
	})
	fs.json("/elsewhere.json", readTestdata(t, "mcporigin/shortlist.json"))
	_, err := testOrigin(t, fs).Shortlist(context.Background())
	if !errors.Is(err, ErrRedirect) {
		t.Fatalf("err = %v, want ErrRedirect", err)
	}
	for _, u := range fs.requests() {
		if u == "/elsewhere.json" {
			t.Fatal("the redirect target was fetched")
		}
	}
}

func TestResponseSizeCap(t *testing.T) {
	body := readTestdata(t, "mcporigin/lookup_com.notion_mcp.json")
	fs := newFakeServer(t)
	fs.json("/v0/lookup?name=com.notion%2Fmcp", body)
	oc := testOrigin(t, fs)

	oc.f.maxBytes = int64(len(body))
	if _, _, err := oc.Lookup(context.Background(), "com.notion/mcp"); err != nil {
		t.Fatalf("a body exactly at the cap: %v", err)
	}
	oc.f.maxBytes = int64(len(body)) - 1
	if _, _, err := oc.Lookup(context.Background(), "com.notion/mcp"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a body one byte over the cap: %v, want ErrTooLarge", err)
	}
}

func TestPerRequestDeadline(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle("/v0/shortlist.json", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	oc := testOrigin(t, fs)
	oc.f.timeout = 50 * time.Millisecond
	start := time.Now()
	_, err := oc.Shortlist(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestStatusErrors(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle("/v0/servers/a%2Fb/versions/latest", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := testRegistry(t, fs).Latest(context.Background(), "a/b")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusBadGateway {
		t.Fatalf("err = %v, want StatusError 502", err)
	}
	_, err = testRegistry(t, fs).Latest(context.Background(), "c/d")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("404: %v", err)
	}
}

// Names, versions and search strings are escaped into one path segment or query value;
// nothing in them reaches the host, the path structure or another parameter.
func TestEndpointEscaping(t *testing.T) {
	fs := newFakeServer(t)
	f := testFetcher(t, fs)
	cases := []struct {
		segments []string
		want     string
	}{
		{[]string{"v0", "servers", "com.notion/mcp", "versions", "1.2.0"}, "/v0/servers/com.notion%2Fmcp/versions/1.2.0"},
		{[]string{"v0", "servers", "a?b#c", "versions", "1 0"}, "/v0/servers/a%3Fb%23c/versions/1%200"},
		{[]string{"v0", "servers", "@evil.example", "versions", "x"}, "/v0/servers/@evil.example/versions/x"},
	}
	for _, c := range cases {
		u, err := f.endpoint(nil, c.segments...)
		if err != nil {
			t.Fatalf("endpoint(%q): %v", c.segments, err)
		}
		if got := u.RequestURI(); got != c.want {
			t.Errorf("endpoint(%q) = %q, want %q", c.segments, got, c.want)
		}
		if u.Host != f.base.Host {
			t.Errorf("endpoint(%q) host %q", c.segments, u.Host)
		}
	}
}

// PathEscape leaves "." and ".." alone; a server or proxy that resolves dot segments would
// move such a request off the endpoint, so they are refused before anything is sent.
func TestDotSegmentsRefused(t *testing.T) {
	fs := newFakeServer(t)
	rc := testRegistry(t, fs)
	ctx := context.Background()
	for _, c := range []struct{ name, version string }{
		{"..", "1.0.0"}, {".", "1.0.0"}, {"com.notion/mcp", ".."}, {"com.notion/mcp", "."},
		// Embedded: a proxy that decodes %2F before resolving dot segments.
		{"../../admin", "1.0.0"}, {"com.notion/../../admin", "1.0.0"}, {"com.notion/.", "1.0.0"},
		{"a\\..\\admin", "1.0.0"}, {"com.notion/mcp", "../../admin"}, {"com.notion/mcp", "1.0/.."},
		{"com.notion/mcp", "..\\x"},
	} {
		if _, err := rc.Version(ctx, c.name, c.version); err == nil {
			t.Errorf("Version(%q, %q) accepted", c.name, c.version)
		}
	}
	for _, n := range []string{"..", ".", "../../admin", "x/./y", "x\\..\\y"} {
		if _, err := rc.Latest(ctx, n); err == nil {
			t.Errorf("Latest(%q) accepted", n)
		}
	}
	if got := fs.requests(); len(got) != 0 {
		t.Fatalf("requests sent: %q", got)
	}
}

func TestSearchQueryIsEncoded(t *testing.T) {
	fs := newFakeServer(t)
	var got string
	fs.handle("/v0/servers?limit=100&search=a%26cursor%3Dx+%23y&version=latest", func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("search")
		_, _ = w.Write([]byte(`{"servers":[],"metadata":{"count":0}}`))
	})
	if _, err := testRegistry(t, fs).Search(context.Background(), "a&cursor=x #y"); err != nil {
		t.Fatal(err)
	}
	if got != "a&cursor=x #y" {
		t.Fatalf("search = %q (requests %q)", got, strings.Join(fs.requests(), " "))
	}
}
