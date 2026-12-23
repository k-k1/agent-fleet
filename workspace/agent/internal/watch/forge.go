package watch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
)

// Forge watches the merge requests of a connected GitLab, or the pull requests of a connected
// Gitea / Forgejo, through the per-host PR cache the session rows read (ADR 0133 rule 6.2): a
// watch and a row share one answer and one budget, and a connection saved again or removed
// drops both. One Forge serves one kind; every host connected as that kind is its.
type Forge struct {
	// ForgeKind is the connection kind this source serves: gitlab, or gitea (Forgejo too).
	ForgeKind string
	// Site is the forge connected at host now: its kind and web base URL (sub-path included),
	// "" when none is. err is a store that cannot be read just now, which is no answer.
	Site func(host string) (kind, base string, err error)
	// Read answers one MR / PR of repo on the forge connected at host, as long as that
	// connection's base URL is still the one baseID names: from the cache when fresh, otherwise
	// by asking and waiting. A nil PR with no error means it does not exist or the connection
	// cannot see it. ErrForgeNotConnected when host is not connected as ForgeKind, ErrForgeMoved
	// when it is, under another base URL.
	Read func(ctx context.Context, host, baseID, repo string, number int) (*branchpr.PR, error)
}

var (
	// ErrForgeNotConnected is Forge.Read's answer for a host with no connection of its kind.
	ErrForgeNotConnected = errors.New("no forge of this kind is connected at that host")
	// ErrForgeMoved is Forge.Read's answer for a host connected under another base URL than the
	// watch was made for: the same path there may be another server's repository.
	ErrForgeMoved = errors.New("the forge at that host is connected under another base URL")
)

// NewForge is the source for kind (gitlab or gitea).
func NewForge(kind string, site func(string) (string, string, error),
	read func(ctx context.Context, host, baseID, repo string, number int) (*branchpr.PR, error)) *Forge {
	return &Forge{ForgeKind: kind, Site: site, Read: read}
}

// ForgeBaseID names a connection's base URL in a subject: a watch made under one base URL is
// never read under another, while a new token or CA for the same base keeps it. The host matches in
// any spelling (forgehost.Canon); the path keeps its case, as the server and the connection's URL
// match do (/Team and /team can be two servers).
func ForgeBaseID(base string) string {
	scheme, host, path := splitForgeBase(base)
	return forgeBaseHash(scheme + forgehost.Canon(host) + path)
}

// SameForgeBase reports whether id, of a subject that names host, is base's. A watch made before
// hosts were spelled one way has the ID of the base as it was typed, with the host its subject still
// spells that way.
func SameForgeBase(host, base, id string) bool {
	scheme, baseHost, path := splitForgeBase(base)
	return id == ForgeBaseID(base) || forgehost.Same(host, baseHost) && id == forgeBaseHash(scheme+strings.ToLower(host)+path)
}

// splitForgeBase cuts a base URL into "https://", its host and its path.
func splitForgeBase(base string) (scheme, host, path string) {
	base = strings.TrimRight(base, "/")
	if i := strings.Index(base, "://"); i >= 0 {
		scheme, base = strings.ToLower(base[:i+3]), base[i+3:]
	}
	if j := strings.IndexByte(base, '/'); j >= 0 {
		return scheme, base[:j], base[j:]
	}
	return scheme, base, ""
}

func forgeBaseHash(base string) string {
	sum := sha256.Sum256([]byte(base))
	return hex.EncodeToString(sum[:4])
}

// forgeTypes are bitbucketTypes: the shared cache gives the same answer shape. Neither forge's
// cached read counts unresolved threads, so pr.review.threads_unresolved is refused.
var forgeTypes = bitbucketTypes

// forgeMaxSubscriptions bounds a kind's live watches across the workspace's hosts. A watched open
// MR / PR the rows do not show costs the cache's 3–4 calls every 3 minutes; gitlab.com allows
// 2,000 authenticated calls a minute, and a self-hosted server's limit is its administrator's.
const forgeMaxSubscriptions = 20

func (f *Forge) Kind() string          { return f.ForgeKind }
func (f *Forge) Types() []string       { return append([]string(nil), forgeTypes...) }
func (f *Forge) MaxSubscriptions() int { return forgeMaxSubscriptions }

// mark is how the forge writes a MR / PR number: GitLab's !N (#N is an issue there), Gitea's #N.
func (f *Forge) mark() string {
	if f.ForgeKind == "gitlab" {
		return "!"
	}
	return "#"
}

// noun is what the forge calls the item.
func (f *Forge) noun() string {
	if f.ForgeKind == "gitlab" {
		return "merge request"
	}
	return "pull request"
}

func (f *Forge) label() string {
	if f.ForgeKind == "gitlab" {
		return "GitLab"
	}
	return "Gitea / Forgejo"
}

var (
	// host/path!N (GitLab) or host/path#N (Gitea), a ref's short form. The host may carry a
	// port or be a bracketed IPv6 address; the path is checked by validForgeRepo.
	forgeShortRE = regexp.MustCompile(`^(` + forgehost.Pattern + `)/([A-Za-z0-9._/-]+)([!#])([1-9][0-9]{0,9})$`)
	forgeBareRE  = regexp.MustCompile(`^([!#])?([1-9][0-9]{0,9})$`)
	forgeNumRE   = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	forgeSegRE   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// The subject: <kind>:<host>/<path>#N:<base id>. #N for GitLab too: a subject goes into the
	// notice header, whose character set (TokenOK, ADR 0133 §5) has no "!" and no brackets: an IPv6
	// address stands between underscores there (forgeSubjectHost).
	forgeSubjectRE = regexp.MustCompile(`^([a-z]+):((?:[a-z0-9.-]+|_[0-9a-f:.]+_)(?::[0-9]{1,5})?)/([a-z0-9._/-]+)#([1-9][0-9]{0,9}):([0-9a-f]{8})$`)
)

// validForgeRepo mirrors gitx.ValidForgeRepo: owner/name on Gitea, group[/subgroup…]/name (up to
// 20 groups) on GitLab, plain segments only. The path goes into an API URL.
func validForgeRepo(kind, repo string) bool {
	segs := strings.Split(repo, "/")
	most := 2
	if kind == "gitlab" {
		most = 21
	}
	if len(segs) < 2 || len(segs) > most {
		return false
	}
	for _, s := range segs {
		if !forgeSegRE.MatchString(s) || s == "." || s == ".." {
			return false
		}
	}
	return true
}

// forgeRef is one MR / PR as a watch names it.
type forgeRef struct {
	host, repo, baseID string
	n                  int
}

// forgeSubjectHost is host as a subject spells it, and forgeHostOfSubject the way back. No host
// forgeShortRE or a page passes has an underscore.
func forgeSubjectHost(host string) string {
	return strings.NewReplacer("[", "_", "]", "_").Replace(host)
}

func forgeHostOfSubject(s string) string {
	if addr, port, ok := strings.Cut(strings.TrimPrefix(s, "_"), "_"); ok && strings.HasPrefix(s, "_") {
		return "[" + addr + "]" + port
	}
	return s
}

// subject is lower-cased so one MR / PR is one subject: both forges match repository paths
// without case.
func (f *Forge) subject(r forgeRef) SubjectID {
	return SubjectID(fmt.Sprintf("%s:%s/%s#%d:%s", f.ForgeKind, forgeSubjectHost(strings.ToLower(r.host)), strings.ToLower(r.repo), r.n, r.baseID))
}

// nameable is r's subject, and whether a watch can carry it: one Poll cannot read back (an unusual
// host), or one past the notice header's 200 characters, cannot.
func (f *Forge) nameable(r forgeRef) (SubjectID, bool) {
	sub := f.subject(r)
	back, ok := f.parseSubject(sub)
	return sub, ok && back == r && TokenOK(string(sub))
}

// ForgePRSubject is the subject a watch of number n of repo gets, on the kind forge connected at
// base (its web base URL, sub-path included). ok is false for one no watch can name.
func ForgePRSubject(kind, base, repo string, n int) (id SubjectID, ok bool) {
	_, host, _ := splitForgeBase(base)
	f := &Forge{ForgeKind: kind}
	return f.nameable(forgeRef{host: forgehost.Canon(host), repo: strings.ToLower(repo), n: n, baseID: ForgeBaseID(base)})
}

func (f *Forge) parseSubject(id SubjectID) (forgeRef, bool) {
	m := forgeSubjectRE.FindStringSubmatch(string(id))
	if m == nil || m[1] != f.ForgeKind || !validForgeRepo(f.ForgeKind, m[3]) {
		return forgeRef{}, false
	}
	host := forgeHostOfSubject(m[2])
	if !forgehost.Valid(host) {
		return forgeRef{}, false
	}
	n, _ := strconv.Atoi(m[4])
	return forgeRef{host: host, repo: m[3], n: n, baseID: m[5]}, true
}

// site is the base URL host is connected at as this source's kind.
func (f *Forge) site(host string) (string, error) {
	kind, base, err := f.Site(host)
	if err != nil {
		return "", err
	}
	if kind != f.ForgeKind {
		return "", &ErrRefused{fmt.Sprintf("no %s is connected at %s (Settings > Connections)", f.label(), host)}
	}
	return base, nil
}

// prPage splits a MR / PR page URL of this kind into the credential host, the repository and the
// number. Only the URL's escaped path is read, after the connection's base path: a query or a
// fragment never names the request, and an encoded slash never becomes a segment. A path with a
// dot or empty segment anywhere is refused, since a browser resolves it to another page.
func (f *Forge) prPage(raw string) (r forgeRef, ok bool, err error) {
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" {
		return forgeRef{}, false, nil
	}
	// A backslash is a separator to a browser, so the page it opens is not the path read here.
	if strings.Contains(u.Path, `\`) {
		return forgeRef{}, false, nil
	}
	// One leading and one trailing slash; any other empty segment is refused with the dot ones.
	all := strings.Split(strings.TrimSuffix(strings.TrimPrefix(u.EscapedPath(), "/"), "/"), "/")
	marker := false
	for i, seg := range all {
		if dec, derr := url.PathUnescape(seg); derr != nil || dec == "" || dec == "." || dec == ".." {
			return forgeRef{}, false, nil
		}
		// The marker after a repository and before a number: GitLab's "-/merge_requests/N", Gitea's
		// "owner/name/pulls/N". A repository called "pulls" on GitHub or Bitbucket is not one.
		num := func(j int) bool { return j < len(all) && forgeNumRE.MatchString(all[j]) }
		if f.ForgeKind == "gitlab" {
			marker = marker || i >= 2 && seg == "-" && i+1 < len(all) && all[i+1] == "merge_requests" && num(i+2)
		} else {
			marker = marker || i >= 2 && seg == "pulls" && num(i+1)
		}
	}
	// Any other page, a GitHub or Bitbucket PR among them, is not this kind's: it never waits on
	// the connection store.
	if !marker {
		return forgeRef{}, false, nil
	}
	host := forgehost.Canon(u.Host)
	kind, base, err := f.Site(host)
	if err != nil || kind != f.ForgeKind {
		return forgeRef{}, false, err
	}
	b, perr := url.Parse(base)
	if perr != nil {
		return forgeRef{}, false, nil
	}
	p := strings.Trim(u.EscapedPath(), "/")
	if bp := strings.Trim(b.EscapedPath(), "/"); bp != "" {
		if p, ok = strings.CutPrefix(p, bp+"/"); !ok {
			return forgeRef{}, false, nil
		}
	}
	segs := strings.Split(p, "/")
	var repo, num string
	if f.ForgeKind == "gitlab" {
		// GitLab reserves "-" as a path segment: the project path ends at the first one.
		i := 0
		for i < len(segs) && segs[i] != "-" {
			i++
		}
		if i+2 >= len(segs) || segs[i+1] != "merge_requests" {
			return forgeRef{}, false, nil
		}
		repo, num = strings.Join(segs[:i], "/"), segs[i+2]
	} else {
		// A Gitea repository is exactly owner/name.
		if len(segs) < 4 || segs[2] != "pulls" {
			return forgeRef{}, false, nil
		}
		repo, num = segs[0]+"/"+segs[1], segs[3]
	}
	if !forgeNumRE.MatchString(num) || !validForgeRepo(f.ForgeKind, repo) {
		return forgeRef{}, false, nil
	}
	n, _ := strconv.Atoi(num)
	return forgeRef{host: host, repo: repo, n: n, baseID: ForgeBaseID(base)}, true, nil
}

// ForgePRURLKind is the kind of the connected forge whose MR / PR page ref is ("" for anything
// else), so a page URL given with another source reaches its own. err is a store that cannot be
// read for a URL that looks like a forge's page: which source it belongs to is not known.
func ForgePRURLKind(ref string, site func(string) (string, string, error)) (string, error) {
	for _, kind := range []string{"gitlab", "gitea"} {
		_, ok, err := (&Forge{ForgeKind: kind, Site: site}).prPage(strings.TrimSpace(ref))
		if err != nil {
			return "", err
		}
		if ok {
			return kind, nil
		}
	}
	return "", nil
}

// parseRef turns a ref into what it names. defaultRepo is "<host>/<path>@<base id>" of the
// session's origin on a forge of this kind (ForgeDefaultRepo), "" when it has none.
func (f *Forge) parseRef(ref, defaultRepo string) (forgeRef, error) {
	ref = strings.TrimSpace(ref)
	if strings.Contains(ref, "://") {
		r, ok, err := f.prPage(ref)
		if err != nil {
			return forgeRef{}, err
		}
		if !ok {
			return forgeRef{}, &ErrRefused{fmt.Sprintf("%s is not a %s %s page under the base URL of a %s connection (Settings > Connections)", ref, f.label(), f.noun(), f.label())}
		}
		return r, nil
	}
	var r forgeRef
	if m := forgeBareRE.FindStringSubmatch(ref); m != nil {
		if m[1] != "" && m[1] != f.mark() {
			return forgeRef{}, &ErrRefused{fmt.Sprintf("a %s %s is written %sN", f.label(), f.noun(), f.mark())}
		}
		where, id := defaultRepo, ""
		if at := strings.LastIndexByte(defaultRepo, '@'); at >= 0 {
			where, id = defaultRepo[:at], defaultRepo[at+1:]
		}
		h, repo, ok := strings.Cut(where, "/")
		if !ok {
			return forgeRef{}, &ErrRefused{fmt.Sprintf("a bare %sN needs a working copy whose origin is on a connected %s; give the %s's URL", f.mark(), f.label(), f.noun())}
		}
		r.host, r.repo, r.baseID = h, repo, id
		r.n, _ = strconv.Atoi(m[2])
	} else {
		short := strings.ToLower(ref)
		if host, rest, ok := strings.Cut(short, "/"); ok {
			short = forgehost.Canon(host) + "/" + rest
		}
		m := forgeShortRE.FindStringSubmatch(short)
		if m == nil || m[3] != f.mark() {
			return forgeRef{}, &ErrRefused{fmt.Sprintf("give a %s %s as its URL, %sN in this session's repository, or <host>/<path>%sN", f.label(), f.noun(), f.mark(), f.mark())}
		}
		r.host, r.repo = m[1], m[2]
		r.n, _ = strconv.Atoi(m[4])
	}
	if !validForgeRepo(f.ForgeKind, r.repo) {
		return forgeRef{}, &ErrRefused{fmt.Sprintf("%q is not a %s repository path", r.repo, f.label())}
	}
	base, err := f.site(r.host)
	if err != nil {
		return forgeRef{}, err
	}
	// The origin's path is relative to the base it was matched under: under another, the same
	// path may be another repository.
	if r.baseID != "" && !SameForgeBase(r.host, base, r.baseID) {
		return forgeRef{}, &ErrRefused{fmt.Sprintf("the %s connection at %s changed while the watch was made; try again", f.label(), r.host)}
	}
	r.baseID = ForgeBaseID(base)
	return r, nil
}

// ForgeDefaultRepo is a forge origin's defaultRepo for Resolve: "<host>/<path>@<base id>", the
// path and the base it is relative to read in one lookup.
func ForgeDefaultRepo(host, repo, base string) string {
	return host + "/" + repo + "@" + ForgeBaseID(base)
}

func (f *Forge) read(ctx context.Context, r forgeRef) (*branchpr.PR, error) {
	pr, err := f.Read(ctx, r.host, r.baseID, r.repo, r.n)
	switch {
	case errors.Is(err, ErrForgeNotConnected) || branchpr.ErrNotConnected(err):
		return nil, &ErrRefused{fmt.Sprintf("no %s is connected at %s (Settings > Connections)", f.label(), r.host)}
	case errors.Is(err, ErrForgeMoved):
		return nil, &ErrRefused{fmt.Sprintf("the %s at %s is connected under another server URL than this watch was made for; it is read again once that URL is back", f.label(), r.host)}
	}
	return pr, err
}

func (f *Forge) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	r, err := f.parseRef(ref, defaultRepo)
	if err != nil {
		return Resolved{}, err
	}
	r.host, r.repo = forgehost.Canon(r.host), strings.ToLower(r.repo)
	sub, ok := f.nameable(r)
	if !ok {
		// Refused before any read, never a watch that cannot be polled.
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s/%s cannot be named in a watch notice (an unusual host, or longer than the 200 characters a notice header holds)", r.host, r.repo)}
	}
	pr, err := f.read(ctx, r)
	if err != nil {
		return Resolved{}, err
	}
	if pr == nil {
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s/%s%s%d is not a %s your %s connection can read", r.host, r.repo, f.mark(), r.n, f.noun(), f.label())}
	}
	return Resolved{Subject: sub, URL: SafeURL(pr.URL)}, nil
}

func (f *Forge) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, _ []string) ([]Event, json.RawMessage, Hint, error) {
	r, ok := f.parseSubject(subject)
	if !ok {
		return nil, raw, Hint{}, fmt.Errorf("not a %s subject: %s", f.ForgeKind, subject)
	}
	pr, err := f.read(ctx, r)
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if pr == nil {
		// A definite "no such MR / PR": the cache answers nil only for a 404 or an empty answer,
		// never for a held or failed read, and the engine ends the watch after goneConfirm reads.
		return nil, raw, Hint{}, &ErrGone{fmt.Sprintf("the %s was deleted, its repository is gone, or there is no such %s", f.noun(), f.noun())}
	}
	what := "PR"
	if f.ForgeKind == "gitlab" {
		what = "MR"
	}
	events, out, hint := cachedPRPoll(f.ForgeKind, subject, fmt.Sprintf("%s %s%s%d", what, r.repo, f.mark(), r.n), "was closed without being merged", raw, pr)
	return events, out, hint, nil
}
