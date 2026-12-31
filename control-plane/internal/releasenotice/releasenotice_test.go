package releasenotice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0%20",  // Parse trims; the returned version must not carry it
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/0.55.0",      // no v: the link would be rebuilt with one
		"https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0-rc1", // latest never names a prerelease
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

// newTestCache is New with a transport of its own. On http.DefaultTransport every
// httptest.Server.Close closes the idle connections, so one test's cleanup could fail
// another parallel test's lookup with "CloseIdleConnections called".
func newTestCache(t *testing.T, base string) *Cache {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	c := New(base, DefaultRepo)
	c.http.Transport = tr
	return c
}

func (f *fakeDist) cache(t *testing.T) *Cache {
	t.Helper()
	c := newTestCache(t, f.srv.URL)
	c.Spawn = func(fn func()) { fn() }
	return c
}

func TestCacheReadsTheRedirectOnceAndDoesNotFollowIt(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	c := f.cache(t)
	if got := c.Snapshot(nil); got != "0.55.0" {
		t.Fatalf("snapshot = %q, want 0.55.0", got)
	}
	for i := 0; i < 5; i++ {
		_ = c.Snapshot(nil)
	}
	if f.hits.Load() != 1 {
		t.Errorf("lookups = %d within the TTL, want 1", f.hits.Load())
	}
	if f.tagPage.Load() != 0 {
		t.Errorf("the redirect was followed %d times; the Location header is the answer", f.tagPage.Load())
	}
	// After the TTL it looks again, so a release published later is noticed.
	c.Expire()
	_ = c.Snapshot(nil)
	if f.hits.Load() != 2 {
		t.Errorf("lookups after the TTL = %d, want 2", f.hits.Load())
	}
}

// The caller's switch check runs inside the refresh, right before the dial. A veto makes no
// request, frees the slot and leaves the timestamp alone, so the next read may look.
func TestStillOnVetoStopsTheDialAndKeepsTheCacheStale(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	c := f.cache(t)
	if got := c.Snapshot(func(context.Context) bool { return false }); got != "" {
		t.Fatalf("vetoed snapshot = %q, want empty", got)
	}
	if f.hits.Load() != 0 {
		t.Fatalf("a vetoed refresh dialled %d times", f.hits.Load())
	}
	if c.Busy() {
		t.Error("a vetoed refresh left the cache busy")
	}
	if got := c.Snapshot(func(context.Context) bool { return true }); got != "0.55.0" || f.hits.Load() != 1 {
		t.Errorf("after the veto lifted: %q, %d lookups; want 0.55.0 and 1", got, f.hits.Load())
	}
}

// No route out must cost one attempt per TTL — not one per read — and show nothing; a
// lookup that fails later keeps the answer it had.
func TestFailureIsQuietAndNotRetriedInALoop(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "")
	f.status = http.StatusServiceUnavailable
	c := f.cache(t)
	for i := 0; i < 20; i++ {
		if got := c.Snapshot(nil); got != "" {
			t.Fatalf("snapshot = %q after a failed lookup, want nothing", got)
		}
	}
	if f.hits.Load() != 1 {
		t.Errorf("attempts = %d over 20 reads, want 1", f.hits.Load())
	}

	// A previous answer survives a failed refresh.
	g := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	c2 := g.cache(t)
	_ = c2.Snapshot(nil)
	g.status = http.StatusBadGateway
	c2.Expire()
	if got := c2.Snapshot(nil); got != "0.55.0" {
		t.Errorf("after a failed refresh the answer is %q, want the previous 0.55.0", got)
	}
}

func TestRefusedConnectionIsQuiet(t *testing.T) {
	t.Parallel()
	c := newTestCache(t, "http://127.0.0.1:1")
	c.Spawn = func(fn func()) { fn() }
	if got := c.Snapshot(nil); got != "" {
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
	for _, bad := range []string{"../evil", "acme/..", "./x"} {
		t.Setenv("AF_DIST_REPO", bad)
		if got := Repo(); got != DefaultRepo {
			t.Errorf("dot segment %q accepted: %q", bad, got)
		}
	}
	t.Setenv("AF_DIST_REPO", "acme/x/../../y?z")
	if got := Repo(); got != DefaultRepo {
		t.Errorf("a malformed value must fall back to the default, got %q", got)
	}
}

// A relative Location is valid HTTP and must still be read.
func TestRelativeLocationIsResolved(t *testing.T) {
	t.Parallel()
	f := newFakeDist(t, "tag/v0.55.0")
	// Relative to /k-k1/agent-fleet-dist/releases/latest this is .../releases/tag/v0.55.0.
	if got := f.cache(t).Snapshot(nil); got != "0.55.0" {
		t.Fatalf("snapshot = %q, want 0.55.0", got)
	}
}

// The first read must answer at once while GitHub is still thinking, and concurrent reads
// must share one lookup: with the production goroutine Spawn, not the inline one. The fake
// is released on every exit path, so a regression fails the test instead of hanging it.
func TestSnapshotNeverWaitsOnGitHubAndSharesOneLookup(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		w.Header().Set("Location", "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	defer unblock() // runs before srv.Close, which waits for handlers

	c := newTestCache(t, srv.URL) // Spawn is the real goroutine
	const readers = 8
	results := make(chan string, readers)
	start := make(chan struct{})
	for i := 0; i < readers; i++ {
		go func() {
			<-start
			results <- c.Snapshot(nil)
		}()
	}
	close(start)
	for i := 0; i < readers; i++ {
		select {
		case got := <-results:
			if got != "" {
				t.Fatalf("snapshot = %q before GitHub answered", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a concurrent Snapshot waited on GitHub")
		}
	}
	unblock()
	deadline := time.Now().Add(5 * time.Second)
	for c.Snapshot(nil) == "" {
		if time.Now().After(deadline) {
			t.Fatal("the background lookup never landed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if hits.Load() != 1 {
		t.Errorf("lookups = %d, want 1 shared by every concurrent read", hits.Load())
	}
}
