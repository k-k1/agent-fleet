package sessionx

import (
	"fmt"
	"testing"
	"time"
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
	if got := cachedOriginRepo("/b", now); got != (originRepo{"github", "o/b"}) {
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
