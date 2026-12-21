package cloudbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type testProfile struct {
	Name string `json:"name"`
}

var errOff = errors.New("off")

func testBridge() *Bridge[testProfile] {
	return &Bridge[testProfile]{Path: "/internal/test-profiles", TokenEnv: "AF_TEST_PROFILES_TOKEN", What: "test profiles",
		CacheFile: "test-settings.json", OwnerLabel: "af-test-profiles-cache/v1", Target: "the test config", ErrOff: errOff}
}

func noLock() (func(), error) { return func() {}, nil }

// The cache is written before the list is applied and is what a CP outage applies; a
// cache bound to another token (another membership in a shared home) is never applied.
func TestPullCachesThenFallsBackToTheCacheOfThisToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_CP_INTERNAL_URL", "")
	up := true
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up || r.URL.Path != "/internal/test-profiles" || r.Header.Get("Authorization") != "Bearer tok-a" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"profiles":[{"name":"prod"}],"conflicts":[{"name":"dup","labels":["Dup","dup"]}]}`))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-a")
	b := testBridge()

	var applied []List[testProfile]
	apply := func(l List[testProfile]) error {
		if _, ok := b.Cached(); !ok {
			t.Error("applied before the cache was saved")
		}
		applied = append(applied, l)
		return nil
	}
	p, err := b.Pull(noLock, apply)
	if err != nil || !p.Fetched || p.FromCache || len(applied) != 1 || applied[0].Profiles[0].Name != "prod" || p.Conflicts[0].Name != "dup" {
		t.Fatalf("online pull = %+v, %v (applied %v)", p, err, applied)
	}
	// The cache file keeps the format and the owner digest it had in awsx.
	var doc struct {
		Owner    string        `json:"owner"`
		Profiles []testProfile `json:"profiles"`
	}
	data, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".local", "state", "agent-fleet", "test-settings.json"))
	sum := sha256.Sum256([]byte("af-test-profiles-cache/v1\x00tok-a"))
	if json.Unmarshal(data, &doc) != nil || doc.Owner != hex.EncodeToString(sum[:]) || len(doc.Profiles) != 1 {
		t.Fatalf("cache = %s", data)
	}

	up = false
	p, err = b.Pull(noLock, apply)
	if err == nil || !p.FromCache || p.Fetched || len(applied) != 2 {
		t.Fatalf("offline pull = %+v, %v", p, err)
	}

	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-b")
	p, err = b.Pull(noLock, apply)
	if err == nil || p.Have || len(applied) != 2 {
		t.Fatalf("another token's cache was applied: %+v, %v", p, err)
	}

	t.Setenv("AF_TEST_PROFILES_TOKEN", "")
	if _, err := b.Pull(noLock, apply); !errors.Is(err, errOff) {
		t.Fatalf("no token = %v, want the bridge off", err)
	}
}

// A bridge with a Version sends it, marks an answer that carries it, and once such an answer
// is cached never applies an unversioned one (an older CP after a rollback): the cached list
// is applied instead and the pull reports ErrOlderCP. A bridge that has never seen a
// versioned answer applies unversioned ones as before.
func TestPullNeverAppliesAnUnversionedAnswerAfterAVersionedOne(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_CP_INTERNAL_URL", "")
	versioned, sawHeader := false, ""
	body := `{"profiles":[{"name":"gated"}]}`
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("X-Test-Version")
		if versioned {
			w.Header().Set("X-Test-Version", "2")
		}
		w.Write([]byte(body))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-a")
	b := testBridge()
	b.VersionHeader, b.Version = "X-Test-Version", "2"
	var applied []string
	apply := func(l List[testProfile]) error {
		applied = append(applied, l.Profiles[0].Name)
		return nil
	}

	// Never versioned yet: an older CP's answer is applied as before.
	body = `{"profiles":[{"name":"old"}]}`
	if p, err := b.Pull(noLock, apply); err != nil || !p.Fetched || p.Versioned {
		t.Fatalf("unversioned first pull = %+v, %v", p, err)
	}
	if sawHeader != "2" {
		t.Fatalf("the pull sent version %q", sawHeader)
	}

	versioned, body = true, `{"profiles":[{"name":"gated"}]}`
	if p, err := b.Pull(noLock, apply); err != nil || !p.Versioned {
		t.Fatalf("versioned pull = %+v, %v", p, err)
	}

	// Rollback: the older CP answers, with a list that would drop the gate.
	versioned, body = false, `{"profiles":[{"name":"ungated"}]}`
	p, err := b.Pull(noLock, apply)
	if !errors.Is(err, ErrOlderCP) || !p.FromCache || p.Fetched {
		t.Fatalf("pull after rollback = %+v, %v", p, err)
	}
	if want := []string{"old", "gated", "gated"}; len(applied) != 3 || applied[2] != want[2] || applied[1] != want[1] {
		t.Fatalf("applied %v, want %v", applied, want)
	}
	if c, ok := b.Cached(); !ok || !c.Versioned || c.Profiles[0].Name != "gated" {
		t.Fatalf("the cache was replaced: %+v", c)
	}
}

// The backend's own extra member data (the "hosts" key) rides the list as the CP wrote it, is
// cached with it, and is nil, not empty, when the CP sent none (an older Control Plane).
func TestHostsRideTheListAndItsCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_CP_INTERNAL_URL", "")
	body := `{"profiles":[{"name":"prod"}],"hosts":[{"alias":"web"}]}`
	up := true
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Write([]byte(body))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-a")
	b := testBridge()
	apply := func(List[testProfile]) error { return nil }

	p, err := b.Pull(noLock, apply)
	if err != nil || string(p.Hosts) != `[{"alias":"web"}]` {
		t.Fatalf("online: hosts = %s, err %v", p.Hosts, err)
	}
	up = false
	p, err = b.Pull(noLock, apply)
	if err == nil || !p.FromCache || string(p.Hosts) != `[{"alias":"web"}]` {
		t.Fatalf("offline: hosts = %s, from cache %v, err %v", p.Hosts, p.FromCache, err)
	}

	up, body = true, `{"profiles":[{"name":"prod"}]}`
	p, err = b.Pull(noLock, apply)
	if err != nil || p.Hosts != nil {
		t.Fatalf("a CP that sends none: hosts = %q, err %v", p.Hosts, err)
	}
	up = false
	if p, _ = b.Pull(noLock, apply); p.Hosts != nil {
		t.Fatalf("the cache of an answer without hosts has hosts: %s", p.Hosts)
	}
}

// A rollback to a Control Plane that predates the bridge version keeps the last versioned
// profiles (ErrOlderCP) but not the extra data a newer one wrote: it is dropped from the answer and
// from the cache, so neither this pull nor a later offline one lists what that CP may have deleted.
func TestAnOlderCPDoesNotRevivePastHosts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_CP_INTERNAL_URL", "")
	var sawHeader string
	body, versioned := `{"profiles":[{"name":"prod"}],"hosts":[{"alias":"web"}]}`, true
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("X-Test-Hosts")
		if versioned {
			w.Header().Set("X-Test-Version", "2")
		}
		w.Write([]byte(body))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-a")
	b := testBridge()
	b.VersionHeader, b.Version = "X-Test-Version", "2"
	b.Headers = map[string]string{"X-Test-Hosts": "1"}
	apply := func(List[testProfile]) error { return nil }

	if p, err := b.Pull(noLock, apply); err != nil || string(p.Hosts) == "" || sawHeader != "1" {
		t.Fatalf("v2 with hosts: %+v, %v, capability header %q", p, err, sawHeader)
	}
	versioned, body = false, `{"profiles":[{"name":"prod"}]}`
	p, err := b.Pull(noLock, apply)
	if !errors.Is(err, ErrOlderCP) || !p.FromCache || len(p.Profiles) != 1 || p.Hosts != nil {
		t.Fatalf("rolled back: %+v, %v", p, err)
	}
	if cached, ok := b.Cached(); !ok || cached.Hosts != nil || len(cached.Profiles) != 1 {
		t.Fatalf("the cache still has hosts: %+v", cached)
	}
}

// "The CP could not read the hosts" is remembered with the list, so a cut connection right after
// it is not mistaken for an older CP that never sends them.
func TestHostsUnavailableIsCachedAndIsNotNoHosts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_CP_INTERNAL_URL", "")
	up := true
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"profiles":[{"name":"prod"}],"hostsUnavailable":true}`))
	}))
	defer cp.Close()
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_TEST_PROFILES_TOKEN", "tok-a")
	b := testBridge()
	apply := func(List[testProfile]) error { return nil }
	if p, err := b.Pull(noLock, apply); err != nil || !p.HostsUnavailable || p.Hosts != nil {
		t.Fatalf("online: %+v, %v", p, err)
	}
	up = false
	if p, err := b.Pull(noLock, apply); err == nil || !p.FromCache || !p.HostsUnavailable || p.Hosts != nil {
		t.Fatalf("offline: %+v, %v", p, err)
	}
}
