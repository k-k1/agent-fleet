package gitx

import (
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

// ForgeRepoOf returns the kind, credential host and repository path of origin when origin is a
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
	u, err := url.Parse(SSHToHTTPS(strings.TrimSpace(origin)))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return "", "", "", ""
	}
	hostport := strings.TrimSuffix(strings.ToLower(u.Host), ":443") // userinfo is not part of Host
	site := forgeSiteOf(hostport)
	if site.kind == "" {
		return "", "", "", ""
	}
	b, err := url.Parse(site.base)
	if err != nil || !ValidForgeBasePath(b.EscapedPath()) {
		return "", "", "", ""
	}
	// The escaped path, so an encoded slash or dot never turns into a path segment.
	path := strings.TrimPrefix(u.EscapedPath(), "/")
	if basePath := strings.Trim(b.EscapedPath(), "/"); basePath != "" {
		var ok bool
		if path, ok = strings.CutPrefix(path, basePath+"/"); !ok {
			return "", "", "", ""
		}
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if !ValidForgeRepo(site.kind, path) {
		return "", "", "", ""
	}
	return site.kind, hostport, path, forgeIdentity(hostport, site.fp)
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
	e, ok := forgeEntry(s, strings.ToLower(host))
	if !ok || e.Token == "" {
		return ForgeConn{}, ErrForgeNotConnected
	}
	client, err := forgeClientCached(e.CAPEM)
	if err != nil {
		return ForgeConn{}, err
	}
	return ForgeConn{Fingerprint: forgeIdentity(host, forgeFingerprint(e)), Kind: e.Kind, BaseURL: e.BaseURL, APIBase: forgeAPIBase(e), Client: client, entry: e}, nil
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
