package sessionx

import (
	"context"
	"errors"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/listenports"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The two things a session row links out to (#1062): the pull request of the branch it works
// on, and the ports its processes serve. Both ride the session list, which every open Console
// polls every few seconds, so neither may cost anything per poll: the PR comes out of a cache
// refreshed in the background (branchpr), the ports out of one /proc walk held for
// portsTTL (listenports).

// portsTTL bounds how late a server that just started shows on its row.
const portsTTL = 10 * time.Second

// originTTL is how long a working copy's origin is trusted. It almost never changes, and
// reading it is a git call per working copy. Each entry lives originTTL plus a per-directory
// share of originJitter, so a list whose entries were all read in one burst does not expire as
// one: on an EFS home the burst is the cost (every git opens ~/.gitconfig over NFS).
const (
	originTTL    = 5 * time.Minute
	originJitter = originTTL / 2
)

// originRetry is how soon an origin that could not be read is asked for again.
const originRetry = time.Minute

// originExpiry is when an origin read at now stops being trusted. The jitter is a hash of dir,
// not a random draw: a directory keeps its offset across refreshes, so the spread set by the
// first burst persists instead of drifting back together.
func originExpiry(dir string, now time.Time) time.Time {
	h := fnv.New32a()
	h.Write([]byte(dir))
	frac := float64(h.Sum32()) / (1 << 32) // [0, 1)
	return now.Add(originTTL + time.Duration(frac*float64(originJitter)))
}

var (
	sessionPRs   = newSessionPRs()
	sessionBBPRs = newSessionBitbucketPRs()
	sessionPorts = &listenports.Cache{Root: "/proc", TTL: portsTTL}

	// Replaced in tests: the PR lookups start a goroutine that reads the credential store and
	// calls the provider, and the port scan reads the real /proc.
	lookupPRs          = sessionPRs.Lookup
	lookupBitbucketPRs = sessionBBPRs.Lookup
	lookupPorts        = sessionPorts.Get
	originOf           = cachedOriginRepo
)

func newSessionPRs() *branchpr.Cache {
	c := branchpr.New(githubToken)
	c.Renew = func(rejected string) (string, error) {
		return gitx.RenewRejectedGitHubToken(context.Background(), rejected)
	}
	return c
}

// githubToken is the Connections token for github.com, "" when GitHub is not connected. A store
// that cannot be read is an error, not a disconnection: the cache then keeps what it showed.
func githubToken() (string, error) {
	s, err := secrets.Load()
	if err != nil {
		return "", err
	}
	tok, err := gitx.GitHubToken(s)
	if errors.Is(err, gitx.ErrGitHubReconnect) {
		return "", nil // a connection that cannot be renewed looks up nothing
	}
	return tok, err
}

func newSessionBitbucketPRs() *branchpr.Cache {
	c := branchpr.NewBitbucket(bitbucketAuth)
	c.Renew = renewBitbucketAuth
	return c
}

// bitbucketAuth is the Authorization value of the bitbucket.org connection, "" when there is
// none. Like githubToken, a store that cannot be read is an error, not a disconnection.
func bitbucketAuth() (string, error) {
	s, err := secrets.Load()
	if err != nil {
		return "", err
	}
	auth, err := gitx.BitbucketAuthHeader(s)
	if err != nil {
		return "", nil // not connected
	}
	return auth, nil
}

// renewBitbucketAuth refreshes an OAuth connection whose token Bitbucket rejected. A pasted API
// token cannot be renewed: the rejected value comes back and the cache asks no second time.
func renewBitbucketAuth(rejected string) (string, error) {
	s, err := secrets.Load()
	if err != nil {
		return "", err
	}
	renewed := rejected
	_ = gitx.RefreshBitbucketAndRetry(s, gitx.ErrBitbucketUnauthorized, func(auth string) error {
		renewed = auth
		return nil
	})
	return renewed, nil
}

// originRepo is a working copy's repository on a host whose PRs a row can show.
type originRepo struct {
	provider string // "github", "bitbucket", or a forge's kind ("gitlab", "gitea")
	repo     string // "owner/name"; on a forge the path under its base URL
	host     string // a forge's credential host, "" for github.com and bitbucket.org
	fp       string // the forge connection's gitx.ForgeFingerprint when the origin was matched
}

// bucket names the cache that answers o's PRs: one per provider, and one per forge host and
// connection state, so rows matched under a connection since replaced are never given the new
// one's answers.
func (o originRepo) bucket() string {
	if o.host != "" {
		return "forge:" + o.host + "|" + o.fp
	}
	return o.provider
}

type originEntry struct {
	repo    originRepo
	expires time.Time
	gen     uint64    // gitx.ForgeGeneration when read: a forge connection change reclassifies it
	started time.Time // of the read: the newer of two that overlap is kept, whichever finished last
	unread  bool      // repo is zero because the origin could not be read, not because it is on no provider
}

var (
	originMu    sync.Mutex
	originCache = map[string]originEntry{}
)

// cachedOriginRepo returns dir's repository on github.com, bitbucket.org or a connected forge,
// zero for any other origin or none.
func cachedOriginRepo(dir string, now time.Time) originRepo {
	if repo, ok := freshOrigin(dir, now); ok {
		return repo
	}
	warmOrigins([]string{dir}, now)
	repo, _ := freshOrigin(dir, now)
	return repo
}

// originUnread reports that dir's cached origin is missing or was not readable.
func originUnread(dir string) bool {
	originMu.Lock()
	defer originMu.Unlock()
	e, ok := originCache[dir]
	return !ok || e.unread
}

func freshOrigin(dir string, now time.Time) (originRepo, bool) {
	originMu.Lock()
	defer originMu.Unlock()
	e, ok := originCache[dir]
	if ok && now.Before(e.expires) && e.gen == gitx.ForgeGeneration() {
		return e.repo, true
	}
	return originRepo{}, false
}

// warmOrigins reads the origin of every dir whose cache entry is missing or expired, in one
// batch that opens the global git config once (gitx.GitOriginURLs). annotateLinks calls it
// before its per-row lookups, which then all hit the cache.
func warmOrigins(dirs []string, now time.Time) {
	var stale []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		if _, ok := freshOrigin(d, now); !ok {
			stale = append(stale, d)
		}
	}
	if len(stale) == 0 {
		return
	}
	// Read before the origins: a connection changed while they are read leaves these entries
	// stale rather than classified under the old one.
	gen := gitx.ForgeGeneration()
	started := time.Now()
	origins := originsOf(stale)
	// Classified before the lock: a git that hangs here must not hold up the rows whose origin is known.
	read := make(map[string]originEntry, len(stale))
	for _, d := range stale {
		var repo originRepo
		if origin, ok := origins[d]; ok {
			if r := gitx.GitHubRepoOf(origin); r != "" {
				repo = originRepo{provider: "github", repo: r}
			} else if r := gitx.BitbucketRepoOf(origin); r != "" {
				repo = originRepo{provider: "bitbucket", repo: r}
			} else if kind, host, r, fp := gitx.ForgeOriginOf(origin); r != "" {
				repo = originRepo{provider: kind, repo: r, host: host, fp: fp}
			}
		}
		e := originEntry{repo: repo, expires: originExpiry(d, now), gen: gen, started: started}
		if repo.repo == "" {
			// The batch does not tell a failed read from no origin.
			var known bool
			if e.repo, known = prSnapshotOrigin(d); !known {
				e.repo, e.unread, e.expires = originRepo{}, true, now.Add(originRetry)
			}
		}
		read[d] = e
	}
	originMu.Lock()
	defer originMu.Unlock()
	for d, e := range originCache {
		if !now.Before(e.expires) {
			delete(originCache, d)
		}
	}
	for _, d := range stale {
		// A batch that stalled on another directory's git can finish after a newer request
		// refreshed this one. Not decided by the expiry: that of a failed read is the shorter one.
		if cur, ok := originCache[d]; ok && cur.gen == gen && cur.started.After(started) {
			continue
		}
		originCache[d] = read[d]
	}
}

// originsOf is replaced in tests: it runs git in every directory it is given.
var originsOf = gitx.GitOriginURLs

// warmOriginsFn is replaced in tests that stub originOf, so they read no real config.
var warmOriginsFn = warmOrigins

// linkBranch is the branch whose PR s's row asks about, "" when it asks about none: no working
// copy, a detached HEAD, or nothing known.
func linkBranch(s *session.Session, dirBranch map[string]string) string {
	if s.Dir == "" {
		return ""
	}
	branch := dirBranch[s.Dir]
	if branch == "(detached)" {
		return ""
	}
	if branch == "" {
		branch = s.Branch
	}
	return branch
}

// annotateLinks fills PR and Ports. dirBranch is each working copy's current branch, as
// annotateSessions already read it.
//
// The branch asked about is the one the working copy is on now: after a drift that is where
// the session's commits go. A detached HEAD has no PR to find — not even the start branch's,
// which the copy is no longer on. Only an unread working copy falls back to the start branch.
func annotateLinks(sessions []session.Session, dirBranch map[string]string, now time.Time) {
	keys := make([]branchpr.Key, len(sessions))
	provider := make([]string, len(sessions)) // the cache bucket (originRepo.bucket)
	kind := make([]string, len(sessions))     // originRepo.provider
	ask := map[string][]branchpr.Key{}
	dirs := make([]string, 0, len(sessions))
	for i := range sessions {
		if linkBranch(&sessions[i], dirBranch) != "" {
			dirs = append(dirs, sessions[i].Dir)
		}
	}
	warmOriginsFn(dirs, now)
	for i := range sessions {
		s := &sessions[i]
		branch := linkBranch(s, dirBranch)
		if branch == "" {
			continue
		}
		o := originOf(s.Dir, now)
		if o.repo == "" {
			s.PRUnread = originUnread(s.Dir)
			continue
		}
		keys[i], provider[i], kind[i] = branchpr.Key{Repo: o.repo, Branch: branch}, o.bucket(), o.provider
		ask[provider[i]] = append(ask[provider[i]], keys[i])
	}
	for i := range sessions {
		rememberBranchAsk(sessions[i].Name, kind[i], provider[i], keys[i])
		// Asked before the lookup: that starts a refresh, and an answer which lands behind an empty
		// lookup would make "not read yet" look like "has none".
		if keys[i].Repo != "" {
			sessions[i].PRUnread = branchPRUnread(provider[i], keys[i], now)
		}
	}
	prs := map[string]map[branchpr.Key]*branchpr.PR{}
	if k := ask["github"]; len(k) > 0 {
		prs["github"] = lookupPRs(k, now)
	}
	if k := ask["bitbucket"]; len(k) > 0 {
		prs["bitbucket"] = lookupBitbucketPRs(k, now)
	}
	for b, k := range ask {
		if site, ok := strings.CutPrefix(b, "forge:"); ok {
			host, fp, _ := strings.Cut(site, "|")
			prs[b] = lookupForgePRs(host, fp, k, now)
		}
	}
	var ports map[string][]int
	for i := range sessions {
		s := &sessions[i]
		if keys[i].Repo != "" {
			s.PR = prs[provider[i]][keys[i]]
			// Asked again where a PR came back: it may be the answer that was missing, or the old one of
			// a branch whose reads fail.
			s.PRUnread = s.PRUnread && (s.PR == nil || branchPRUnread(provider[i], keys[i], now))
		}
		if !s.Alive {
			continue
		}
		if ports == nil {
			ports = lookupPorts(now)
		}
		s.Ports = ports[s.Name]
	}
}

// branchPRUnread reports that no call has answered lately whether k's branch has a PR: the refresh is
// still to come, fails, or the provider is not connected. Replaced in tests.
var branchPRUnread = func(bucket string, k branchpr.Key, now time.Time) bool {
	c := prBucketCache(bucket)
	return c == nil || !c.Answered(k, now)
}

// prBucketCache is the PR cache a bucket names, nil for a connection that is no longer there.
func prBucketCache(bucket string) *branchpr.Cache {
	switch bucket {
	case "github":
		return sessionPRs
	case "bitbucket":
		return sessionBBPRs
	}
	return forgeBucketCache(bucket)
}

// PRLinkRead is how the reads that renew a pull request link stand, the more telling the greater.
type PRLinkRead int

const (
	PRLinkUnmeasured PRLinkRead = iota // no read of its own says either way now
	PRLinkFailing                      // what the link holds is old, because newer reads fail
	PRLinkCurrent
)

// PRLinkReads says how the reads of the pull request that l, a link of s, names stand: those of the
// branch while the pull request is the branch's, else those by number.
func PRLinkReads(s session.Session, l session.WorkItemLink, now time.Time) PRLinkRead {
	if s.PR != nil {
		if provider, key, ok := prLinkKey(s.PR); ok && session.SameLinkItem(l, provider, key) && !linkOfAnotherServer(l, provider, s.PR) {
			if s.PRUnread {
				return PRLinkFailing
			}
			return PRLinkCurrent
		}
	}
	bucket, key, ok := prReadOf(l)
	if !ok {
		return PRLinkFailing // its server cannot be asked now
	}
	c := prBucketCache(bucket)
	switch {
	case c == nil || c.Failing(key, now):
		return PRLinkFailing
	case c.Fresh(key, now):
		return PRLinkCurrent
	}
	return PRLinkUnmeasured
}

// linkSessions annotates the rows with their PRs and records what the poll saw. The order is the
// contract: everything recorded (links, PR notices) reads the cache's full snapshot, and only then
// does the response's chip take the work-item panel's newer read (displayLinks).
func linkSessions(sessions []session.Session, dirBranch map[string]string, now time.Time) {
	annotateLinks(sessions, dirBranch, now)
	recordBranchPRs(sessions, now)
	recordInferredLinks(sessions, dirBranch, now)
	displayLinks(sessions, now)
}

// displayLinks puts the work-item panel's newer read of a PR over the response's s.PR: the chip
// updates at once. It must run after recordBranchPRs and recordInferredLinks, which build notices
// and persisted links from s.PR and must see the full snapshot only (a panel read has no ClosedAt,
// check digest or review decision, so a notice or link made from it would be wrong). s.PR is
// replaced by a copy, never edited: the cache hands the same pointer to every caller.
func displayLinks(sessions []session.Session, now time.Time) {
	for i := range sessions {
		s := &sessions[i]
		if s.PR == nil || s.Dir == "" {
			continue
		}
		o := originOf(s.Dir, now)
		s.PR = displayPR(o.provider, o.repo, s.PR)
	}
}

// displayPR is replaced in tests; it shows pr over the cache of provider's newer panel read.
var displayPR = func(provider, repo string, pr *branchpr.PR) *branchpr.PR {
	var c *branchpr.Cache
	switch provider {
	case "github":
		c = sessionPRs
	case "bitbucket":
		c = sessionBBPRs
	default:
		return pr
	}
	k := branchpr.Key{Repo: repo}
	return c.Display(map[branchpr.Key]*branchpr.PR{k: pr})[k]
}
