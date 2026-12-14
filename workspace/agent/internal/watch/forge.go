package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

// Forge watches the merge requests of a connected GitLab, or the pull requests of a connected
// Gitea / Forgejo, through the per-host PR cache the session rows read (ADR 0133 rule 6.2): a
// watch and a row share one answer and one budget, and a connection saved again or removed
// drops both. One Forge serves one kind; every host connected as that kind is its.
type Forge struct {
	// ForgeKind is the connection kind this source serves: gitlab, or gitea (Forgejo too).
	ForgeKind string
	// Read answers one MR / PR of repo on the forge connected at host: from the cache when
	// fresh, otherwise by asking and waiting. A nil PR with no error means it does not exist or
	// the connection cannot see it. A host that is not connected as ForgeKind answers
	// ErrForgeNotConnected.
	Read func(ctx context.Context, host, repo string, number int) (*branchpr.PR, error)
	// Origin maps a repository's web URL to the kind, credential host and repository path of the
	// forge connected there ("" when none is), the same match the session rows make.
	Origin func(rawURL string) (kind, host, repo string)
}

// ErrForgeNotConnected is what Forge.Read answers for a host with no connection of the source's
// kind.
var ErrForgeNotConnected = fmt.Errorf("no forge of this kind is connected at that host")

// NewForge is the source for kind (gitlab or gitea).
func NewForge(kind string, read func(ctx context.Context, host, repo string, number int) (*branchpr.PR, error),
	origin func(string) (string, string, string)) *Forge {
	return &Forge{ForgeKind: kind, Read: read, Origin: origin}
}

// forgeTypes are bitbucketTypes: the shared cache gives the same answer shape. Neither forge's
// cached read counts unresolved threads, so pr.review.threads_unresolved is refused.
var forgeTypes = bitbucketTypes

// forgeMaxSubscriptions bounds a kind's live watches across the workspace's hosts. A watched open
// MR / PR the rows do not show costs the cache's 3–4 calls every 2 minutes; gitlab.com allows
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
	// The PR page under a repository's web URL. Greedy, so the last such suffix is the PR's: a
	// repository may itself be named "pulls" or sit in a group named "-".
	glMRURLRE = regexp.MustCompile(`^(https://.+)/-/merge_requests/([1-9][0-9]{0,9})(?:[/?#].*)?$`)
	gtPRURLRE = regexp.MustCompile(`^(https://.+)/pulls/([1-9][0-9]{0,9})(?:[/?#].*)?$`)
	// host/path!N (GitLab) or host/path#N (Gitea): the subject's own form. The host may carry a
	// port; the path is checked by validForgeRepo.
	forgeShortRE = regexp.MustCompile(`^([a-z0-9.-]+(?::[0-9]{1,5})?)/([A-Za-z0-9._/-]+)([!#])([1-9][0-9]{0,9})$`)
	forgeBareRE  = regexp.MustCompile(`^([!#])?([1-9][0-9]{0,9})$`)
	forgeSegRE   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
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

// subject is "<kind>:<host>/<path>#N", lower-cased so one MR / PR is one subject (both forges match
// repository paths without case). A GitLab subject writes #N too: a subject goes into the notice
// header, whose character set (TokenOK, ADR 0133 §5) has no "!".
func (f *Forge) subject(host, repo string, n int) SubjectID {
	return SubjectID(fmt.Sprintf("%s:%s/%s#%d", f.ForgeKind, strings.ToLower(host), strings.ToLower(repo), n))
}

func (f *Forge) parseSubject(id SubjectID) (host, repo string, n int, ok bool) {
	rest, ok := strings.CutPrefix(string(id), f.ForgeKind+":")
	if !ok {
		return "", "", 0, false
	}
	m := forgeShortRE.FindStringSubmatch(rest)
	if m == nil || m[3] != "#" || !validForgeRepo(f.ForgeKind, m[2]) {
		return "", "", 0, false
	}
	n, _ = strconv.Atoi(m[4])
	return m[1], m[2], n, n > 0
}

// parseRef turns a ref into the host, repository and number. defaultRepo is "<host>/<path>" of the
// session's origin on a forge of this kind, "" when it has none.
func (f *Forge) parseRef(ref, defaultRepo string) (host, repo string, n int, err error) {
	ref = strings.TrimSpace(ref)
	urlRE := gtPRURLRE
	if f.ForgeKind == "gitlab" {
		urlRE = glMRURLRE
	}
	switch {
	case strings.HasPrefix(ref, "https://"):
		m := urlRE.FindStringSubmatch(ref)
		if m == nil {
			return "", "", 0, &ErrRefused{fmt.Sprintf("%s is not a %s %s page", ref, f.label(), f.noun())}
		}
		kind, h, r := f.Origin(m[1])
		if kind != f.ForgeKind {
			return "", "", 0, &ErrRefused{fmt.Sprintf("%s is not under the base URL of a %s connection (Settings > Connections)", m[1], f.label())}
		}
		host, repo = h, r
		n, _ = strconv.Atoi(m[2])
	case forgeBareRE.MatchString(ref):
		m := forgeBareRE.FindStringSubmatch(ref)
		if m[1] != "" && m[1] != f.mark() {
			return "", "", 0, &ErrRefused{fmt.Sprintf("a %s %s is written %sN", f.label(), f.noun(), f.mark())}
		}
		h, r, ok := strings.Cut(defaultRepo, "/")
		if !ok {
			return "", "", 0, &ErrRefused{fmt.Sprintf("a bare %sN needs a working copy whose origin is on a connected %s; give the %s's URL", f.mark(), f.label(), f.noun())}
		}
		host, repo = h, r
		n, _ = strconv.Atoi(m[2])
	default:
		m := forgeShortRE.FindStringSubmatch(strings.ToLower(ref))
		if m == nil || m[3] != f.mark() {
			return "", "", 0, &ErrRefused{fmt.Sprintf("give a %s %s as its URL, %sN in this session's repository, or <host>/<path>%sN", f.label(), f.noun(), f.mark(), f.mark())}
		}
		// Whether a forge of this kind is connected at the host is Read's answer.
		host, repo = m[1], m[2]
		n, _ = strconv.Atoi(m[4])
	}
	if !validForgeRepo(f.ForgeKind, repo) || n <= 0 {
		return "", "", 0, &ErrRefused{fmt.Sprintf("%q is not a %s repository path", repo, f.label())}
	}
	return strings.ToLower(host), strings.ToLower(repo), n, nil
}

// ForgePRURLKind is the kind of the connected forge whose MR / PR page ref is ("" for anything
// else), so a page URL given with the default source reaches its own.
func ForgePRURLKind(ref string, origin func(string) (kind, host, repo string)) string {
	ref = strings.TrimSpace(ref)
	if m := glMRURLRE.FindStringSubmatch(ref); m != nil {
		if kind, _, _ := origin(m[1]); kind == "gitlab" {
			return kind
		}
	}
	if m := gtPRURLRE.FindStringSubmatch(ref); m != nil {
		if kind, _, _ := origin(m[1]); kind == "gitea" {
			return kind
		}
	}
	return ""
}

func (f *Forge) read(ctx context.Context, host, repo string, n int) (*branchpr.PR, error) {
	pr, err := f.Read(ctx, host, repo, n)
	if err == ErrForgeNotConnected || branchpr.ErrNotConnected(err) {
		return nil, &ErrRefused{fmt.Sprintf("no %s is connected at %s (Settings > Connections)", f.label(), host)}
	}
	return pr, err
}

func (f *Forge) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	host, repo, n, err := f.parseRef(ref, defaultRepo)
	if err != nil {
		return Resolved{}, err
	}
	pr, err := f.read(ctx, host, repo, n)
	if err != nil {
		return Resolved{}, err
	}
	if pr == nil {
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s/%s%s%d is not a %s your %s connection can read", host, repo, f.mark(), n, f.noun(), f.label())}
	}
	return Resolved{Subject: f.subject(host, repo, n), URL: SafeURL(pr.URL)}, nil
}

func (f *Forge) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, _ []string) ([]Event, json.RawMessage, Hint, error) {
	host, repo, n, ok := f.parseSubject(subject)
	if !ok {
		return nil, raw, Hint{}, fmt.Errorf("not a %s subject: %s", f.ForgeKind, subject)
	}
	pr, err := f.read(ctx, host, repo, n)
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
	events, out, hint := cachedPRPoll(f.ForgeKind, subject, fmt.Sprintf("%s %s%s%d", what, repo, f.mark(), n), "was closed without being merged", raw, pr)
	return events, out, hint, nil
}
