package gitx

import (
	"net/url"
	"strings"
)

// RepoForge says which repository of which connected GitLab or Gitea / Forgejo a working copy is
// of. Base and Repo are what a work item's page is made of too (<Base>/<Repo>/…/N), so the Console
// can tell the working copy of an item's own repository from one of the same name on another
// server, or under the base path of a connection the host had before.
type RepoForge struct {
	Kind string `json:"kind"` // ForgeGitLab or ForgeGitea
	Base string `json:"base"` // the connection's web base URL, sub-path included, no trailing slash
	Repo string `json:"repo"` // the repository path under Base
}

// originPage is an origin as an https URL with no userinfo, query or fragment, "" when it is not
// one even after SSHToHTTPS. It is kept with a working copy's cached identity, which must hold no
// credential.
func originPage(origin string) string {
	u, err := url.Parse(SSHToHTTPS(strings.TrimSpace(origin)))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return ""
	}
	return "https://" + u.Host + u.EscapedPath()
}

// repoForgeOf matches an originPage against the connections, nil when it is on none. A store that
// cannot be read just now is also nil: an item then finds no working copy, never a wrong one.
func repoForgeOf(page string) *RepoForge {
	if page == "" {
		return nil
	}
	kind, _, repo, base, err := ForgeOriginSite(page)
	if err != nil || kind == "" {
		return nil
	}
	return &RepoForge{Kind: kind, Base: strings.TrimRight(base, "/"), Repo: repo}
}

// OriginForge is the RepoForge of dir's origin as it is now, nil when it is on no connected forge.
func OriginForge(dir string) *RepoForge {
	origin, ok := GitOriginURL(dir)
	if !ok {
		return nil
	}
	return repoForgeOf(originPage(origin))
}

// OriginForgeAsWritten is OriginForge read the way tea reads a remote: from the URLs in the config,
// url.<base>.insteadOf not applied. tea takes the first URL a login matches, so nil also when they
// are not all of one repository.
func OriginForgeAsWritten(dir string) *RepoForge {
	var at *RepoForge
	for _, u := range teaRemoteURLs(dir)["origin"] {
		f := repoForgeOf(originPage(u))
		if f == nil || at != nil && *f != *at {
			return nil
		}
		at = f
	}
	return at
}
