package sessionx

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// The PR caches of the connected forges (GitLab, Gitea / Forgejo), one per credential host, made
// on the first row that asks. A forge connection saved or removed anywhere starts every host on a
// new cache (gitx.ForgeGeneration): the old one's answers were read under another base URL or
// token, and its hold (a rejected token, a refused scope) belongs to the credential just
// replaced. A refresh still running on the old cache lands there and is dropped with it.
var forgePRs struct {
	sync.Mutex
	gen uint64
	m   map[string]*branchpr.Cache
}

func forgePRCache(host string) *branchpr.Cache {
	host = strings.ToLower(host)
	gen := gitx.ForgeGeneration()
	forgePRs.Lock()
	defer forgePRs.Unlock()
	if forgePRs.gen != gen {
		forgePRs.gen, forgePRs.m = gen, nil
	}
	if c := forgePRs.m[host]; c != nil {
		return c
	}
	if forgePRs.m == nil {
		forgePRs.m = map[string]*branchpr.Cache{}
	}
	c := branchpr.NewForge(host, func() (branchpr.ForgeSite, error) { return forgeSite(host) })
	forgePRs.m[host] = c
	return c
}

// forgeSite is host's connection as the cache asks it; a zero site when nothing is connected
// there. A store that cannot be read is an error, not a disconnection.
func forgeSite(host string) (branchpr.ForgeSite, error) {
	c, err := gitx.ForgeConnFor(host)
	if errors.Is(err, gitx.ErrForgeNotConnected) {
		return branchpr.ForgeSite{}, nil
	}
	if err != nil {
		return branchpr.ForgeSite{}, err
	}
	return branchpr.ForgeSite{Kind: c.Kind, BaseURL: c.BaseURL, APIBase: c.APIBase, Client: c.Client,
		Authorize: func(r *http.Request) { c.Authorize(r) }}, nil
}

// lookupForgePRs is replaced in tests, like lookupPRs.
var lookupForgePRs = func(host string, keys []branchpr.Key, now time.Time) map[branchpr.Key]*branchpr.PR {
	return forgePRCache(host).Lookup(keys, now)
}
