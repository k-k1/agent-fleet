package sessionx

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// The PR caches of the connected forges (GitLab, Gitea / Forgejo), one per credential host, made
// on the first row that asks. A host's cache belongs to one state of its connection
// (gitx.ForgeFingerprint): once that connection is saved again or removed, its answers were read
// under another base URL or token and its hold (a rejected token, a rate limit) belongs to the
// credential replaced, so the host starts on a new cache. Another host's change leaves it alone.
var forgePRs struct {
	sync.Mutex
	m map[string]forgePRCacheEntry
}

type forgePRCacheEntry struct {
	fp    string
	cache *branchpr.Cache
}

// forgePRCache is host's cache for the connection state fp, nil when fp is no longer the host's.
// The check is made again under the lock that installs a cache: a poll that matched its rows
// before a change and runs late must not replace the cache a newer poll made for the new one.
func forgePRCache(host, fp string) *branchpr.Cache {
	host = gitx.ForgeStoreKey(host) // a watch can name the host in another spelling than the rows
	forgePRs.Lock()
	defer forgePRs.Unlock()
	if fp == "" || fp != gitx.ForgeFingerprint(host) {
		return nil
	}
	if e, ok := forgePRs.m[host]; ok && e.fp == fp {
		return e.cache
	}
	if forgePRs.m == nil {
		forgePRs.m = map[string]forgePRCacheEntry{}
	}
	c := branchpr.NewForge(host, func() (branchpr.ForgeSite, error) { return forgeSite(host, fp) })
	forgePRs.m[host] = forgePRCacheEntry{fp: fp, cache: c}
	return c
}

var errForgeChanged = errors.New("the forge connection changed")

// forgeSite is host's connection as the cache made for fp asks it; a zero site when nothing is
// connected there. A store that cannot be read is an error, not a disconnection, and so is a
// connection saved again since: the cache made for fp is replaced on the next row lookup and
// must not read the new connection's answers in the meantime.
func forgeSite(host, fp string) (branchpr.ForgeSite, error) {
	c, err := gitx.ForgeConnFor(host)
	if errors.Is(err, gitx.ErrForgeNotConnected) {
		return branchpr.ForgeSite{}, nil
	}
	if err != nil {
		return branchpr.ForgeSite{}, err
	}
	if c.Fingerprint != fp {
		return branchpr.ForgeSite{}, errForgeChanged
	}
	return branchpr.ForgeSite{Kind: c.Kind, BaseURL: c.BaseURL, APIBase: c.APIBase, Client: c.Client,
		Authorize: func(r *http.Request) { c.Authorize(r) }}, nil
}

// forgeAnswered is branchpr.Cache.Answered on the cache of one forge connection.
func forgeAnswered(host, fp string, k branchpr.Key, now time.Time) bool {
	c := forgePRCache(host, fp)
	return c != nil && c.Answered(k, now)
}

// lookupForgePRs is replaced in tests, like lookupPRs.
// Rows matched under a connection state that is no longer the host's get no answer this time;
// their origins are matched again on the next poll (gitx.ForgeGeneration). A cache made for an
// earlier state that is still installed is never handed out once that state is gone.
var lookupForgePRs = func(host, fp string, keys []branchpr.Key, now time.Time) map[branchpr.Key]*branchpr.PR {
	c := forgePRCache(host, fp)
	if c == nil {
		return nil
	}
	return c.Lookup(keys, now)
}
