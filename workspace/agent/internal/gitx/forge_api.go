package gitx

import (
	"cmp"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// The forge API as the packages outside gitx use it (branchpr for the session rows, later the
// watch sources and the work-item links): which forge a working copy's origin is on, and an
// authorised request to that forge's REST API. Every call is built from the connection's stored
// base URL, never from a URL the forge or the origin supplied.

// ForgeRepoOf returns the kind, the connection's store key and the repository path of origin when origin is a
// repository under a connected forge's base URL ("" for any other origin). The path is relative
// to the base URL, so a forge served under a sub-path still yields "group/sub/proj"; an origin on
// the forge's host but outside its sub-path is not the forge's.
func ForgeRepoOf(origin string) (kind, host, repo string) {
	kind, host, repo, _ = ForgeOriginOf(origin)
	return kind, host, repo
}

// ForgeOriginOf is ForgeRepoOf with the fingerprint (ForgeFingerprint) of the connection the
// origin was matched against, read in the same lookup, so a caller can tell answers read under
// another connection from this one's.
func ForgeOriginOf(origin string) (kind, host, repo, fp string) {
	site, _, repo, _ := forgeOriginMatch(origin)
	if repo == "" {
		return "", "", "", ""
	}
	return site.kind, site.key, repo, forgeIdentity(site.key, site.fp)
}

// ForgeOriginSite is ForgeRepoOf with the base URL the origin was matched under, from the same
// lookup, so the repository path and the server it is relative to cannot come from two
// connections. err is a store that cannot be read just now, which is not "on no forge".
func ForgeOriginSite(origin string) (kind, host, repo, base string, err error) {
	site, _, repo, err := forgeOriginMatch(origin)
	if err != nil || repo == "" {
		return "", "", "", "", err
	}
	return site.kind, site.key, repo, site.base, nil
}

func forgeOriginMatch(origin string) (site forgeSite, hostport, path string, err error) {
	return forgeOriginMatchIn(origin, forgeSiteOrErr)
}

// forgeOriginMatchIn is forgeOriginMatch against the connections lookup answers, for a caller
// that holds its own snapshot of the store. hostport is the host as the origin spells it, which a
// program that compares it with the remote as text needs; site.key is the connection's.
func forgeOriginMatchIn(origin string, lookup func(hostport string) (forgeSite, error)) (site forgeSite, hostport, path string, err error) {
	u, perr := url.Parse(SSHToHTTPS(strings.TrimSpace(origin)))
	if perr != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return forgeSite{}, "", "", nil
	}
	hostport = strings.TrimSuffix(strings.ToLower(u.Host), ":443") // userinfo is not part of Host
	site, err = lookup(hostport)
	if err != nil || site.kind == "" {
		return forgeSite{}, "", "", err
	}
	b, perr := url.Parse(site.base)
	if perr != nil || !ValidForgeBasePath(b.EscapedPath()) {
		return forgeSite{}, "", "", nil
	}
	path, ok := ForgeRepoPath(b.EscapedPath(), u.EscapedPath())
	if !ok || !ValidForgeRepo(site.kind, path) {
		return forgeSite{}, "", "", nil
	}
	return site, hostport, path, nil
}

// ForgeRepoPath is the repository path an origin's URL path names under a forge's base path, both
// escaped so an encoded slash or dot never turns into a path segment. ok is false when the origin
// is not under the base. Every reader of an origin goes through it: one that cuts the path its own
// way places "/gitlab//g/p.git" differently from the connection's match. The result is not checked
// to be a repository (ValidForgeRepo).
func ForgeRepoPath(basePath, originPath string) (repo string, ok bool) {
	repo = strings.TrimPrefix(originPath, "/")
	if basePath = strings.Trim(basePath, "/"); basePath != "" {
		if repo, ok = strings.CutPrefix(repo, basePath+"/"); !ok {
			return "", false
		}
	}
	return strings.TrimSuffix(strings.Trim(repo, "/"), ".git"), true
}

// ForgeConn is one connected forge as an API caller needs it. Authorize puts the token on a
// request; the token itself is not exposed.
type ForgeConn struct {
	// Fingerprint is ForgeFingerprint of the connection as this ForgeConn read it.
	Fingerprint string
	Kind        string
	BaseURL     string // web base, sub-path included, no trailing slash
	APIBase     string // BaseURL + /api/v4 (GitLab) or /api/v1 (Gitea / Forgejo)
	Client      *http.Client
	Login       string // the account the token was verified as when it was connected
	entry       secrets.GitEntry
}

// Authorize sets the connection's credential and the JSON Accept header on req. Call it only on
// a request to c.APIBase: the token must never reach another origin.
func (c ForgeConn) Authorize(req *http.Request) { forgeAuth(req, c.entry) }

// ForgeConnFor loads the forge connected under host, with an HTTP client that trusts its pinned
// CA. ErrForgeNotConnected when none is; any other error is a store or CA that cannot be read,
// which says nothing about the connection.
func ForgeConnFor(host string) (ForgeConn, error) {
	s, err := secrets.Load()
	if err != nil {
		return ForgeConn{}, err
	}
	return ForgeConnFrom(s, host)
}

// ForgeConnFrom is ForgeConnFor on a store the caller has already read: it waits for nothing.
func ForgeConnFrom(s *secrets.Data, host string) (ForgeConn, error) {
	e, ok := forgeEntry(s, host)
	if !ok || e.Token == "" {
		return ForgeConn{}, ErrForgeNotConnected
	}
	client, err := forgeClientCached(e.CAPEM)
	if err != nil {
		return ForgeConn{}, err
	}
	return ForgeConn{Fingerprint: forgeIdentity(host, forgeFingerprint(e)), Kind: e.Kind, BaseURL: e.BaseURL, APIBase: forgeAPIBase(e), Client: client, Login: cmp.Or(e.Login, e.User), entry: e}, nil
}

// forgeAPITimeout bounds one call of a background reader (session rows, watches).
const forgeAPITimeout = 20 * time.Second

var forgeClients sync.Map // CA PEM -> *http.Client

// forgeClientCached keeps one client per pinned CA, so the background readers reuse their
// connections instead of opening a TLS session per call.
func forgeClientCached(caPEM string) (*http.Client, error) {
	if c, ok := forgeClients.Load(caPEM); ok {
		return c.(*http.Client), nil
	}
	c, err := forgeClient(caPEM, forgeAPITimeout)
	if err != nil {
		return nil, err
	}
	got, _ := forgeClients.LoadOrStore(caPEM, c)
	return got.(*http.Client), nil
}
