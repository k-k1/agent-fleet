package sessionx

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func resetOriginCache(t *testing.T) {
	t.Helper()
	originMu.Lock()
	saved := originCache
	originCache = map[string]originEntry{}
	originMu.Unlock()
	oldOrigins := originsOf
	t.Cleanup(func() {
		originMu.Lock()
		originCache = saved
		originMu.Unlock()
		originsOf = oldOrigins
	})
}

// The entries of one burst do not expire together: each gets its own offset inside
// [originTTL, originTTL+originJitter), the same one every time for the same directory.
func TestOriginExpirySpreadsAcrossDirs(t *testing.T) {
	now := time.Now()
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		dir := fmt.Sprintf("/home/dev/repos/wt-%d", i)
		d := originExpiry(dir, now).Sub(now)
		if d < originTTL || d >= originTTL+originJitter {
			t.Fatalf("%s: lifetime %v outside [%v, %v)", dir, d, originTTL, originTTL+originJitter)
		}
		if !originExpiry(dir, now).Equal(originExpiry(dir, now)) {
			t.Fatalf("%s: expiry is not stable", dir)
		}
		seen[d/time.Second] = true
	}
	if len(seen) < 50 {
		t.Errorf("200 dirs landed on %d distinct seconds: the expiry is not spread", len(seen))
	}
}

// A list of working copies is read in one batch, once; nothing is read again until an entry's
// own expiry, and then only that entry.
func TestWarmOriginsBatchesAndOnlyRereadsExpired(t *testing.T) {
	resetOriginCache(t)
	var calls [][]string
	originsOf = func(dirs []string) map[string]string {
		calls = append(calls, append([]string(nil), dirs...))
		m := map[string]string{}
		for _, d := range dirs {
			m[d] = "https://github.com/o" + d + ".git"
		}
		return m
	}
	now := time.Now()
	dirs := []string{"/a", "/b", "/a", "", "/c"}
	warmOrigins(dirs, now)
	if len(calls) != 1 || len(calls[0]) != 3 {
		t.Fatalf("first warm: calls = %v, want one batch of /a /b /c", calls)
	}
	if got := cachedOriginRepo("/b", now); got != (originRepo{provider: "github", repo: "o/b"}) {
		t.Errorf("/b = %+v", got)
	}
	warmOrigins(dirs, now.Add(originTTL-time.Second))
	if len(calls) != 1 {
		t.Fatalf("inside the TTL the origins were read again: %v", calls)
	}
	// Past every entry's expiry: all three are read again, in one batch.
	late := now.Add(originTTL + originJitter)
	warmOrigins(dirs, late)
	if len(calls) != 2 || len(calls[1]) != 3 {
		t.Fatalf("after expiry: calls = %v, want a second batch of 3", calls)
	}
	// An entry that is the only one past its expiry is the only one read.
	originMu.Lock()
	e := originCache["/a"]
	e.expires = late
	originCache["/a"] = e
	originMu.Unlock()
	warmOrigins(dirs, late.Add(time.Second))
	if len(calls) != 3 || len(calls[2]) != 1 || calls[2][0] != "/a" {
		t.Fatalf("calls = %v, want /a alone read a third time", calls)
	}
}

// A single lookup that misses (the other callers of originOf) goes through the same batch path,
// and a copy with no origin is cached as such rather than asked again.
func TestCachedOriginRepoMissUsesBatchAndCachesNone(t *testing.T) {
	resetOriginCache(t)
	n := 0
	originsOf = func(dirs []string) map[string]string { n++; return map[string]string{} }
	now := time.Now()
	if got := cachedOriginRepo("/x", now); got != (originRepo{}) {
		t.Errorf("got %+v, want zero", got)
	}
	cachedOriginRepo("/x", now.Add(time.Second))
	if n != 1 {
		t.Errorf("originsOf ran %d times, want 1", n)
	}
}

// Two directories whose own expiries differ: after the earlier one's expiry only that one is
// read again. A fixed TTL would re-read both (or neither).
func TestWarmOriginsRereadsEachDirAtItsOwnExpiry(t *testing.T) {
	resetOriginCache(t)
	now := time.Now()
	early, late := "/wt/0", ""
	for i := 1; i < 500 && late == ""; i++ {
		d := fmt.Sprintf("/wt/%d", i)
		if originExpiry(d, now).Sub(originExpiry(early, now)) > 30*time.Second {
			late = d
		}
	}
	if late == "" {
		t.Fatal("no pair of directories with distinct expiries")
	}
	var calls [][]string
	originsOf = func(dirs []string) map[string]string {
		calls = append(calls, append([]string(nil), dirs...))
		return map[string]string{}
	}
	warmOrigins([]string{early, late}, now)
	between := originExpiry(early, now).Add(time.Second)
	warmOrigins([]string{early, late}, between)
	if len(calls) != 2 || len(calls[1]) != 1 || calls[1][0] != early {
		t.Fatalf("calls = %v, want only %s read again", calls, early)
	}
}

// A batch that finishes late must not replace an entry a newer request refreshed meanwhile.
func TestWarmOriginsKeepsTheLongerLivedEntry(t *testing.T) {
	resetOriginCache(t)
	now := time.Now()
	fresh := originRepo{provider: "github", repo: "o/new"}
	originsOf = func(dirs []string) map[string]string {
		// While this batch runs, a newer request stores /a.
		originMu.Lock()
		originCache["/a"] = originEntry{repo: fresh, expires: originExpiry("/a", now.Add(time.Hour)), gen: gitx.ForgeGeneration(), started: time.Now()}
		originMu.Unlock()
		return map[string]string{"/a": "https://github.com/o/old.git"}
	}
	warmOrigins([]string{"/a"}, now)
	if e := originCache["/a"]; e.repo != fresh {
		t.Errorf("/a = %+v, want the newer request's entry kept", e.repo)
	}
}

// annotateLinks reads the origins of the list in one batch: only the rows that ask a PR question
// (a working copy, an attached branch) are in it, each directory once, and the later per-row
// lookups (including displayLinks) run no git.
func TestAnnotateLinksReadsOriginsInOneBatch(t *testing.T) {
	resetOriginCache(t)
	oldPR, oldBB, oldPorts, oldDisplay := lookupPRs, lookupBitbucketPRs, lookupPorts, displayPR
	t.Cleanup(func() { lookupPRs, lookupBitbucketPRs, lookupPorts, displayPR = oldPR, oldBB, oldPorts, oldDisplay })
	pr := &branchpr.PR{Number: 1, State: "open"}
	lookupPRs = func(keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
		m := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			m[k] = pr
		}
		return m
	}
	lookupBitbucketPRs = lookupPRs
	lookupPorts = func(time.Time) map[string][]int { return nil }
	var displayed []string
	displayPR = func(provider, repo string, p *branchpr.PR) *branchpr.PR {
		displayed = append(displayed, provider+":"+repo)
		return p
	}
	var calls [][]string
	originsOf = func(dirs []string) map[string]string {
		calls = append(calls, append([]string(nil), dirs...))
		m := map[string]string{}
		for _, d := range dirs {
			m[d] = "https://github.com/o" + d + ".git" // /wt-a -> o/wt-a
		}
		return m
	}
	sessions := []session.Session{
		{Name: "a", Dir: "/wt-a", Branch: "x"},
		{Name: "a2", Dir: "/wt-a", Branch: "y"}, // same copy, one read
		{Name: "b", Dir: "/wt-b"},               // branch unknown, none attached: no question
		{Name: "c", Dir: "/wt-c", Branch: "x"},  // detached below: no question
		{Name: "d", Branch: "x"},                // no working copy
		{Name: "e", Dir: "/wt-e", Branch: "z"},  // branch known from the working copy
	}
	dirBranch := map[string]string{"/wt-c": "(detached)", "/wt-e": "feat"}
	now := time.Now()
	annotateLinks(sessions, dirBranch, now)
	displayLinks(sessions, now)

	if len(calls) != 1 {
		t.Fatalf("originsOf ran %d times, want 1: %v", len(calls), calls)
	}
	got := map[string]int{}
	for _, d := range calls[0] {
		got[d]++
	}
	if len(got) != 2 || got["/wt-a"] != 1 || got["/wt-e"] != 1 {
		t.Errorf("batch = %v, want /wt-a and /wt-e once each", calls[0])
	}
	// displayLinks reached every row that has a PR, through the cached origin: a, a2 and e.
	sort.Strings(displayed)
	if want := []string{"github:o/wt-a", "github:o/wt-a", "github:o/wt-e"}; !reflect.DeepEqual(displayed, want) {
		t.Errorf("displayPR calls = %v, want %v", displayed, want)
	}
}
