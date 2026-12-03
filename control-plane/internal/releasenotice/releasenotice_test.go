package releasenotice

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseAndIsNewer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		latest, current string
		want            bool
	}{
		{"0.55.0", "0.54.0", true},
		{"0.54.1", "0.54.0", true},
		{"1.0.0", "0.99.99", true},
		{"0.10.0", "0.9.0", true}, // numeric, not lexical
		{"0.54.0", "0.54.0", false},
		{"0.53.0", "0.54.0", false},
		{"0.54.0", "0.54.0-rc1", true}, // a prerelease is behind its release
		{"0.54.0-rc1", "0.54.0", false},
		{"v0.55.0", "0.54.0", true},
		{"0.55.0", "dev", false}, // a dev build never compares
		{"", "0.54.0", false},
		{"0.55", "0.54.0", false},
		{"latest", "0.54.0", false},
	} {
		if got := IsNewer(c.latest, c.current); got != c.want {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", c.latest, c.current, got, c.want)
		}
	}
}

func TestVersionFromLocation(t *testing.T) {
	t.Parallel()
	ok := map[string]string{
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0": "0.55.0",
		"/k-k1/agent-fleet-dist/releases/tag/v1.2.3":                    "1.2.3",
	}
	for loc, want := range ok {
		if got, err := VersionFromLocation(loc); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", loc, got, err, want)
		}
	}
	for _, loc := range []string{
		"", "https://github.com/k-k1/agent-fleet-dist/releases",
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/nightly",
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55",
	} {
		if got, err := VersionFromLocation(loc); err == nil {
			t.Errorf("%q = %q, want an error", loc, got)
		}
	}
}

func TestTargetKeepsNativeAndUnknownOut(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"local": "compose", "ecs": "ecs", "ecs-ec2": "ecs", "kubernetes": "kubernetes",
		"native": "", "wsl": "", "": "", "something-new": "",
	}
	for rt, w := range want {
		if got := Target(rt); got != w {
			t.Errorf("Target(%q) = %q, want %q", rt, got, w)
		}
	}
}

// fakeDist answers the one request the lookup makes and counts every hit, so a test can
// prove the cache did NOT go out again, and that the redirect was not followed.
type fakeDist struct {
	srv      *httptest.Server
	hits     atomic.Int64
	tagPage  atomic.Int64 // hits on the page the redirect points at
	location string       // "" with status 302 = a redirect without Location
	status   int
}

func newFakeDist(t *testing.T, location string) *fakeDist {
	t.Helper()
	f := &fakeDist{location: location, status: http.StatusFound}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/releases/tag/") {
			f.tagPage.Add(1)
			return
		}
		f.hits.Add(1)
		if r.Method != http.MethodHead || r.URL.Path != "/k-k1/agent-fleet-dist/releases/latest" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if f.status == http.StatusFound {
			w.Header().Set("Location", f.location)
		}
		w.WriteHeader(f.status)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDist) cache() *Cache {
	c := New(f.srv.URL, DefaultRepo)
	c.Spawn = func(fn func()) { fn() }
	return c
}

func TestCacheReadsTheRedirectOnceAndDoesNotFollowIt(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	c := f.cache()
	if got := c.Snapshot(); got != "0.55.0" {
		t.Fatalf("snapshot = %q, want 0.55.0", got)
	}
	for i := 0; i < 5; i++ {
		_ = c.Snapshot()
	}
	if f.hits.Load() != 1 {
		t.Errorf("lookups = %d within the TTL, want 1", f.hits.Load())
	}
	if f.tagPage.Load() != 0 {
		t.Errorf("the redirect was followed %d times; the Location header is the answer", f.tagPage.Load())
	}
	// After the TTL it looks again, so a release published later is noticed.
	c.Expire()
	_ = c.Snapshot()
	if f.hits.Load() != 2 {
		t.Errorf("lookups after the TTL = %d, want 2", f.hits.Load())
	}
}

// No route out must cost one attempt per TTL — not one per read — and show nothing; a
// lookup that fails later keeps the answer it had.
func TestFailureIsQuietAndNotRetriedInALoop(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "")
	f.status = http.StatusServiceUnavailable
	c := f.cache()
	for i := 0; i < 20; i++ {
		if got := c.Snapshot(); got != "" {
			t.Fatalf("snapshot = %q after a failed lookup, want nothing", got)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("attempts = %d over 20 reads, want 1", f.hits.Load())
	}

	// A previous answer survives a failed refresh.
	g := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	c2 := g.cache()
	_ = c2.Snapshot()
	g.status = http.StatusBadGateway
	c2.Expire()
	if got := c2.Snapshot(); got != "0.55.0" {
		t.Errorf("after a failed refresh the answer is %q, want the previous 0.55.0", got)
	}
}

func TestRefusedConnectionIsQuiet(t *testing.T) {
	t.Parallel()
	c := New("http://127.0.0.1:1", DefaultRepo)
	c.Spawn = func(fn func()) { fn() }
	if got := c.Snapshot(); got != "" {
		t.Fatalf("snapshot = %q with no route out", got)
	}
	if c.Busy() {
		t.Fatal("the cache stayed busy after a failed lookup; it would never look again")
	}
}

func TestRepoFollowsAFDistRepoOnlyWhenWellFormed(t *testing.T) {
	t.Setenv("AF_DIST_REPO", "")
	if got := Repo(); got != DefaultRepo {
		t.Errorf("default = %q", got)
	}
	t.Setenv("AF_DIST_REPO", "acme/agent-fleet-mirror")
	if got := Repo(); got != "acme/agent-fleet-mirror" {
		t.Errorf("override = %q", got)
	}
	t.Setenv("AF_DIST_REPO", "acme/x/../../y?z")
	if got := Repo(); got != DefaultRepo {
		t.Errorf("a malformed value must fall back to the default, got %q", got)
	}
}
