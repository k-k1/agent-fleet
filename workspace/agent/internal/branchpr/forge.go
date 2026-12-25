package branchpr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitLab (merge requests) and Gitea / Forgejo (pull requests) on a host the member connected with
// a base URL. One Cache per connected host: a self-hosted forge fails, rate-limits or is
// disconnected on its own, and a hold on one must not hide another's rows. Key.Repo is the
// repository path under the base URL ("group/sub/proj" on GitLab, "owner/name" on Gitea).
//
// Neither API answers several branches in one call the way GraphQL aliases or Bitbucket's `q` do:
// GitLab filters by one source branch per call, and Gitea's list has no head filter at all. GitLab
// is asked once per branch, plus the open MR itself (its head pipeline and a fresh merge status),
// that pipeline's jobs and, when it has reviewers, their review states. Gitea is asked once per
// repository for its newest PRs, which every branch of that repository is matched against, plus the
// statuses and reviews of each open PR.
// gitlab.com allows 2,000 API calls a minute per user and a self-hosted forge rarely limits at
// all, so forgeOpenTTL stays near GitHub's.

const (
	forgeOpenTTL = 3 * time.Minute
	// forgeListPages bounds the pages of MRs or PRs a branch is looked for in: Gitea's newest PRs
	// of the repository, GitLab's MRs of one source branch (forks' among them).
	forgeListPages = 3
	// forgePageLen is the page asked for. A server may answer fewer (Gitea's MAX_RESPONSE_ITEMS),
	// so the end of a list is read from its headers (forgeMore), never from a short page.
	forgePageLen = 50
	// forgeStatusPages bounds the pages of jobs, statuses or reviews one read follows.
	forgeStatusPages = 4
	// forgeMainTTL is how long a GitLab project's default branch is trusted.
	forgeMainTTL = time.Hour
)

// forgeRecordTTL is how long what is kept of a PR (unmergeable, statusesFirst, mergeRefs, checks)
// outlives the last read of it as open. It is well past every gap between two reads of a PR still
// asked about (openTTL, a rate limit's wait), so dropping never restarts unreadChecksWait under one.
// Replaced in tests.
var forgeRecordTTL = 6 * time.Hour

// ForgeSite is a connected forge as the cache asks it. Kind is "" when nothing is connected at the
// cache's host. Authorize puts the credential on a request to APIBase and nowhere else.
type ForgeSite struct {
	Kind      string // "gitlab" or "gitea"
	BaseURL   string // web base URL, sub-path included, no trailing slash
	APIBase   string
	Client    *http.Client
	Authorize func(*http.Request)
}

// NewForge returns the cache of the forge connected at host. site is read on every refresh; an
// error means the store could not be read, which keeps the answers held. A connection that is
// changed or removed gets a new cache from its caller (sessionx), so this one never serves
// answers read under another base URL.
func NewForge(host string, site func() (ForgeSite, error)) *Cache {
	c := &Cache{
		Async:     func(f func()) { go f() },
		entries:   map[Key]*entry{},
		batch:     batchSize,
		openTTL:   forgeOpenTTL,
		Label:     host,
		keepFront: coinFlip,
	}
	// The cache's token is only a "connected" marker here: the credential stays inside
	// ForgeSite.Authorize.
	c.Token = func() (string, error) {
		s, err := site()
		if err != nil || s.Kind == "" {
			return "", err
		}
		return s.Kind, nil
	}
	f := &forge{site: site, unmergeable: map[string]unmergeableSeen{}, statusesFirst: map[string]bool{}, mains: map[string]mainEntry{},
		mergeRefs: map[string]mergeRef{}, checks: map[string]checksRead{}, openReadAt: map[string]time.Time{},
		requesters: map[string]map[int64]bool{},
		keepFront:  func() bool { return c.keepFront() }}
	c.fetch = f.fetch
	return c
}

type forge struct {
	site  func() (ForgeSite, error)
	sites waited[ForgeSite]

	mu sync.Mutex
	// unmergeable is the first read of each Gitea PR, "repo#N", that said it cannot merge: the
	// head and merge base it said it for, and when. See giteaConflict.
	unmergeable map[string]unmergeableSeen
	// statusesFirst names the Gitea PRs, "repo#N", whose statuses are read before their reviews.
	// See giteaFollowUps.
	statusesFirst map[string]bool
	keepFront     func() bool // Cache.keepFront
	// mains is each GitLab project's default branch, for forgeMainTTL. See gitlabMain.
	mains map[string]mainEntry
	// mergeRefs is the last merged-results commit seen of each GitLab MR, "repo#N", with its
	// parents. See gitlabPipelineOfHead.
	mergeRefs map[string]mergeRef
	// checks is what is remembered of each PR's checks, "repo#N". See checksUnread.
	checks map[string]checksRead
	// requesters is who was seen asking for changes on each GitLab MR, "repo#N", since GitLab last
	// said none blocks it. See requestsGone.
	requesters map[string]map[int64]bool
	// openReadAt is when each PR, "repo#N", was last read as open. See readOpen.
	openReadAt map[string]time.Time
}

// readOpen notes a read of pr, "repo#N", as open and drops what is kept of the PRs that have not been
// read so for forgeRecordTTL: closed ones, and those no session or watch asks about any more. pr is
// stamped before the sweep, so a PR read again after a long pause keeps its own records.
func (f *forge) readOpen(pr string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openReadAt[pr] = now
	for id, at := range f.openReadAt {
		if now.Sub(at) >= forgeRecordTTL {
			delete(f.openReadAt, id)
			delete(f.unmergeable, id)
			delete(f.statusesFirst, id)
			delete(f.mergeRefs, id)
			delete(f.checks, id)
			delete(f.requesters, id)
		}
	}
}

type mergeRef struct {
	sha     string
	parents []string
}

type unmergeableSeen struct {
	at  time.Time
	sig string
}

func (f *forge) fetch(ctx context.Context, _ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
	// The connection is read from the credential store, so this wait ends with ctx too.
	s, err := f.sites.await(ctx, f.site)
	if err != nil {
		return nil, nil, failBackoff, err
	}
	if s.Kind == "" {
		return nil, nil, failBackoff, errNotConnected
	}
	r := &forgeRun{ctx: ctx, f: f, s: s, out: map[Key]*PR{}, done: map[Key]bool{}, failed: map[Key]bool{}, cut: map[Key]bool{}}
	byRepo := map[string][]Key{}
	var repos []string
	for _, k := range keys {
		if _, ok := byRepo[k.Repo]; !ok {
			repos = append(repos, k.Repo)
		}
		byRepo[k.Repo] = append(byRepo[k.Repo], k)
	}
	for _, repo := range repos {
		if s.Kind == "gitlab" {
			r.gitlabFetch(repo, byRepo[repo])
		} else {
			r.giteaFetch(repo, byRepo[repo])
		}
		if r.held != nil {
			// The host held off a call (rate limit, rejected token): the keys answered before it
			// are kept, the rest are asked again once the hold is over.
			return r.out, nil, r.wait, &partialHold{err: r.held, done: r.done, failed: r.failed, cut: r.cut, stuck: r.stuck, keep: r.keepOrder}
		}
	}
	if ctx.Value(byRefresh{}) != nil {
		r.keepOrder(nil) // nothing held: the PRs read here were read whole, so their order starts over
	}
	return r.out, r.failed, 0, nil
}

// forgeRun is one refresh of one host. The first answer that holds the host off stops every call
// after it, the follow-up reads (jobs, statuses, reviews) included.
type forgeRun struct {
	// ctx is the fetch call's: a run lives no longer than that call.
	ctx context.Context
	f   *forge
	// pageLen is Gitea's page length for forgePageLen asked, read in this run (0: not read yet,
	// -1: unknown).
	pageLen int
	s       ForgeSite
	held    error
	wait    time.Duration
	out     map[Key]*PR
	done    map[Key]bool
	failed  map[Key]bool
	lost    int // the calls a hold refused, the one that set it included
	// cut names the answered keys whose follow-up reads lost a call to the hold.
	cut map[Key]bool
	// order is this run's changes to forge.statusesFirst, applied by keepOrder for a refresh only:
	// a watch's read runs beside it, and must not undo what the refresh learned.
	order map[string]bool
	// holders names the keys answered with each PR of order ("repo#N"): keepOrder needs one of them
	// to be among keepOrder's kept keys.
	holders map[string][]Key
	// reads counts the bodies this run read (gtPull.seq).
	reads int
	// stuck names the branch keys whose list read was sent and cut by the hold, whether its first
	// page or a later one, or on GitLab the project's read after it: the reads do not fit the
	// window, and without a place of its own the key would head every refresh and starve the keys
	// behind it. A list the hold refused unsent is not.
	stuck map[Key]bool
	// projectCut: the hold fell on a GitLab project's own read (gitlabProjectOf).
	projectCut bool
	// mrsOff is each GitLab project's answer to gitlabMRsOff in this run, so the branches of one
	// project cost one read.
	mrsOff map[string]bool
}

func (r *forgeRun) answer(k Key, pr *PR) {
	if pr != nil {
		r.out[k] = pr
	}
	r.done[k] = true
}

var (
	errForgeHeld      = errors.New("held off after an earlier answer")
	errForgeForbidden = errors.New("not allowed")
)

// get performs one GET of path under the API base. errNotVisible is a 404, which answers "no PR";
// any other error is about this one call, or the host's hold (r.held).
func (r *forgeRun) get(path string) ([]byte, http.Header, error) {
	if r.held != nil {
		r.lost++
		return nil, nil, errForgeHeld
	}
	body, h, wait, err := forgeGet(r.ctx, r.s, path)
	if err != nil && wait > 0 {
		r.lost++
		r.held, r.wait = err, wait
	}
	return body, h, err
}

// forgeGet performs one GET of path under the API base. A non-zero wait comes with an error that
// holds this host off (a rejected token, the rate limit).
func forgeGet(ctx context.Context, s ForgeSite, path string) ([]byte, http.Header, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", s.APIBase+path, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	s.Authorize(req)
	req.Header.Set("User-Agent", "agent-fleet")
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, nil, 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return body, resp.Header, 0, nil
	case http.StatusNotFound:
		return nil, nil, 0, errNotVisible
	case http.StatusUnauthorized:
		return nil, nil, failBackoff, fmt.Errorf("%s %d: %w", s.Kind, resp.StatusCode, errUnauthorized)
	case http.StatusTooManyRequests:
		return nil, nil, rateWait(resp.Header, time.Now()), fmt.Errorf("%s rate limit", s.Kind)
	}
	// A 403 is this call's: a token without the API scope is refused everywhere and every key then
	// fails on its own, but one project's disabled merge requests or CI must not hold the others.
	if resp.StatusCode == http.StatusForbidden {
		return nil, nil, 0, fmt.Errorf("%s %d: %w", s.Kind, resp.StatusCode, errForgeForbidden)
	}
	return nil, nil, 0, fmt.Errorf("%s %d", s.Kind, resp.StatusCode)
}

// forgeMore reports whether a list answer has a page after the seen items: a Link header that
// names one (GitLab, newer Gitea), or an X-Total-Count above them (Gitea 1.24 sends no Link on
// the combined status, and the reviews list never does).
func forgeMore(h http.Header, seen int) bool {
	for _, v := range h.Values("Link") {
		for _, part := range strings.Split(v, ",") {
			if strings.Contains(part, `rel="next"`) {
				return true
			}
		}
	}
	if h.Get("X-Next-Page") != "" {
		return true
	}
	total, err := strconv.Atoi(h.Get("X-Total-Count"))
	return err == nil && seen < total
}

// forgePRURL is the PR's page, built from the connection's base URL rather than taken from the
// answer: a forge behind a proxy reports its URLs with whatever host it believes it has, and the
// row's link must stay on the host the member connected.
func forgePRURL(s ForgeSite, repo string, n int) string {
	if s.Kind == "gitlab" {
		return s.BaseURL + "/" + repo + "/-/merge_requests/" + strconv.Itoa(n)
	}
	return s.BaseURL + "/" + repo + "/pulls/" + strconv.Itoa(n)
}

// forgeTime is a forge's time in one spelling (RFC3339, UTC), "" for one that does not read. The
// server writes it in its own time zone, and a close is told once per close time: a zone changed
// on the server would tell every close again (measured on Gitea 28.4: +09:00 became Z).
func forgeTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// --- GitLab ----------------------------------------------------------------------------------

type glMR struct {
	ID              int64  `json:"id"`
	IID             int    `json:"iid"`
	ProjectID       int64  `json:"project_id"`
	SourceProjectID int64  `json:"source_project_id"`
	Title           string `json:"title"`
	State           string `json:"state"`
	Draft           bool   `json:"draft"`
	WorkInProgress  bool   `json:"work_in_progress"`
	SourceBranch    string `json:"source_branch"`
	SHA             string `json:"sha"`
	HasConflicts    bool   `json:"has_conflicts"`
	// DetailedMergeStatus is GitLab's single answer to "can this merge now" (15.6+): mergeable,
	// conflict, checking, not_approved, requested_changes, ci_must_pass, draft_status, …
	DetailedMergeStatus string `json:"detailed_merge_status"`
	MergedAt            string `json:"merged_at"`
	ClosedAt            string `json:"closed_at"`
	// HeadPipeline is the MR's latest pipeline (only on a single MR's answer), which may be an
	// older head's: see gitlabPipelineOfHead. nil: none ran, or the account may not see them.
	HeadPipeline *glPipeline `json:"head_pipeline"`
	// Reviewers is who is asked to review, without their review states. Empty: there are none to
	// read; nil: the answer does not say.
	Reviewers []struct{} `json:"reviewers"`
	// detailCut: the MR is the list's, its own read cut short by a hold, so its head pipeline is
	// not known.
	detailCut bool
}

type glPipeline struct {
	ID int64 `json:"id"`
	// ProjectID is where it ran: an MR from a fork has the fork's pipeline unless a member of the
	// target project ran one there.
	ProjectID int64  `json:"project_id"`
	Status    string `json:"status"`
	SHA       string `json:"sha"`
	Ref       string `json:"ref"`
	// FinishedAt moves when a finished pipeline is retried and finishes again under its ID.
	FinishedAt string `json:"finished_at"`
}

func gitlabProject(repo string) string { return "/projects/" + url.PathEscape(repo) }

// gitlabListLen is the page of a branch's MRs searched for one from the repository itself.
const gitlabListLen = 100

func (r *forgeRun) gitlabFetch(repo string, keys []Key) {
	for _, k := range keys {
		var mr *glMR
		var err error
		if k.Number > 0 {
			mr, err = r.gitlabMR(repo, k.Number)
		} else if mr, err = r.gitlabBranchMR(repo, k.Branch); err == nil && mr != nil && mr.open() {
			// The list carries no head pipeline; the MR itself does, with its merge status
			// computed afresh after the list's recheck. A hold on that read keeps the list's MR,
			// shown with its pipeline unread, rather than losing the row.
			d, derr := r.gitlabMR(repo, mr.IID)
			switch {
			case derr == nil && d != nil:
				mr = d
			case derr != nil && r.held != nil:
				mr.detailCut = true
			default:
				mr, err = d, derr
			}
		}
		var pr *PR
		if err == nil && mr != nil {
			pr = r.gitlabPR(repo, mr)
		}
		switch {
		case r.held != nil:
			// The MR itself was read: it is answered, with the follow-up reads the hold cut short
			// as unread (as a failed read leaves them), so a host whose limit falls inside one MR's
			// reads still shows it. Without the MR itself, the key is asked again after the hold.
			if err == nil && mr != nil {
				r.answer(k, pr)
				// The MR itself was read, so the hold fell on its follow-ups; only an open one has
				// any.
				r.cut[k] = pr.State == "open"
			} else if r.projectCut {
				// The list was answered and the project behind it was not: without a place of its own
				// the key would head every refresh, spend the window the same way and starve the rest.
				r.stuck = map[Key]bool{k: true}
			}
			return
		case err != nil:
			r.failed[k] = true
		default:
			r.answer(k, pr)
		}
	}
}

// gitlabBranchMR is the newest MR whose source is branch of repo itself: an MR from a fork whose
// branch shares the name is someone else's work, as on GitHub. The pages are followed while only
// forks' MRs turn up. nil when there is none, and for the default branch, the base of everyone's
// MRs: a release MR from it is not the work of a session on it.
func (r *forgeRun) gitlabBranchMR(repo, branch string) (*glMR, error) {
	for page := 1; page <= forgeListPages; page++ {
		q := url.Values{"source_branch": {branch}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"},
			"per_page": {strconv.Itoa(gitlabListLen)}, "page": {strconv.Itoa(page)}, "with_merge_status_recheck": {"true"}}
		body, h, err := r.get(gitlabProject(repo) + "/merge_requests?" + q.Encode())
		if errors.Is(err, errNotVisible) {
			return nil, nil
		}
		if errors.Is(err, errForgeForbidden) && r.gitlabMRsOff(repo) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var mrs []glMR
		if err := json.Unmarshal(body, &mrs); err != nil {
			return nil, fmt.Errorf("gitlab answer: %w", err)
		}
		for i := range mrs {
			m := &mrs[i]
			if m.SourceBranch == branch && m.SourceProjectID == m.ProjectID && m.IID > 0 {
				if _, ok := gitlabState(m.State); ok {
					// Asked only once there is an MR to leave out: most default branches have none.
					main, err := r.gitlabMain(repo)
					if err != nil || main == branch {
						return nil, err
					}
					return m, nil
				}
			}
		}
		if h.Get("X-Next-Page") == "" {
			return nil, nil
		}
	}
	return nil, nil
}

type glProject struct {
	DefaultBranch string `json:"default_branch"`
	MRLevel       string `json:"merge_requests_access_level"`
}

func (r *forgeRun) gitlabProjectOf(repo string) (glProject, error) {
	var p glProject
	body, _, err := r.get(gitlabProject(repo))
	if err != nil {
		r.projectCut = r.held != nil
		return p, err
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return p, fmt.Errorf("gitlab answer: %w", err)
	}
	return p, nil
}

// gitlabMRsOff reports whether repo has its merge requests turned off. GitLab answers their list
// with a 403 then, which it also gives a token that may not read them; only the first means the
// branch has none.
func (r *forgeRun) gitlabMRsOff(repo string) bool {
	off, ok := r.mrsOff[repo]
	if !ok {
		p, err := r.gitlabProjectOf(repo)
		off = err == nil && p.MRLevel == "disabled"
		if r.mrsOff == nil {
			r.mrsOff = map[string]bool{}
		}
		r.mrsOff[repo] = off
	}
	return off
}

// gitlabMain is repo's default branch, from a cache held for forgeMainTTL. A project that cannot be
// read, a 404 included, is an error: it has just listed an MR, and calling its default branch
// unknown would show a release MR as the branch's.
func (r *forgeRun) gitlabMain(repo string) (string, error) {
	now := time.Now()
	r.f.mu.Lock()
	e, ok := r.f.mains[repo]
	r.f.mu.Unlock()
	if ok && now.Sub(e.at) < forgeMainTTL {
		return e.name, nil
	}
	p, err := r.gitlabProjectOf(repo)
	if err != nil {
		return "", err
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	// Projects no session works in any more go with the next answer.
	for k, old := range r.f.mains {
		if now.Sub(old.at) >= forgeMainTTL {
			delete(r.f.mains, k)
		}
	}
	r.f.mains[repo] = mainEntry{name: p.DefaultBranch, at: now}
	return p.DefaultBranch, nil
}

func (r *forgeRun) gitlabMR(repo string, iid int) (*glMR, error) {
	body, _, err := r.get(gitlabProject(repo) + "/merge_requests/" + strconv.Itoa(iid))
	if errors.Is(err, errNotVisible) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m glMR
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("gitlab answer: %w", err)
	}
	if _, ok := gitlabState(m.State); !ok || m.IID != iid {
		return nil, nil
	}
	return &m, nil
}

// open reports whether m still reads as an open MR.
func (m *glMR) open() bool {
	state, _ := gitlabState(m.State)
	return state == "open"
}

// gitlabState maps an MR state onto the row's. GitLab locks an open MR for the moment it merges it
// and unlocks it when that fails, so a locked one is still open: read as closed, a merge in
// progress would pass for a PR closed unmerged.
func gitlabState(s string) (string, bool) {
	switch s {
	case "opened", "locked":
		return "open", true
	case "merged":
		return "merged", true
	case "closed":
		return "closed", true
	}
	return "", false
}

// gitlabMergeable maps detailed_merge_status onto Mergeable. Only "mergeable" is MERGEABLE: every
// other answer (need_rebase, discussions_not_resolved, blocked_status, ci_must_pass, …) names
// something still in the way, and a ready-to-merge notice must not be built on it.
func gitlabMergeable(status string) string {
	switch status {
	case "mergeable":
		return "MERGEABLE"
	case "conflict":
		return "CONFLICTING"
	case "unchecked", "checking", "preparing", "approvals_syncing", "":
		return "UNKNOWN"
	}
	return "BLOCKED"
}

func (r *forgeRun) gitlabPR(repo string, m *glMR) *PR {
	state, _ := gitlabState(m.State)
	pr := &PR{Number: m.IID, State: state, Draft: state == "open" && (m.Draft || m.WorkInProgress),
		URL: forgePRURL(r.s, repo, m.IID), Provider: r.s.Kind, Repo: repo, Title: m.Title, Head: m.SHA}
	if m.ID > 0 {
		pr.NodeID = "gitlab:" + strconv.FormatInt(m.ID, 10)
	}
	switch state {
	case "merged":
		pr.ClosedAt = forgeTime(m.MergedAt)
	case "closed":
		pr.ClosedAt = forgeTime(m.ClosedAt)
	}
	if state != "open" {
		return pr
	}
	r.f.readOpen(repo+"#"+strconv.Itoa(m.IID), time.Now())
	pr.Mergeable = gitlabMergeable(m.DetailedMergeStatus)
	pr.Conflict = m.HasConflicts || m.DetailedMergeStatus == "conflict"
	if pr.Conflict {
		pr.Mergeable = "CONFLICTING"
	}
	if m.detailCut {
		pr.ChecksCount.ReadFailed = true
	}
	// The reviewers are read last: a limit that runs out inside one MR's reads then costs the call
	// that was added to them, not the checks.
	r.gitlabHeadChecks(repo, m, pr)
	r.gitlabReview(repo, m, pr)
	return pr
}

// gitlabHeadChecks puts the checks of m's head pipeline on pr, when it has one that ran for the head.
func (r *forgeRun) gitlabHeadChecks(repo string, m *glMR, pr *PR) {
	p := m.HeadPipeline
	if p == nil || p.ID <= 0 {
		return
	}
	ofHead, err := r.gitlabPipelineOfHead(repo, m)
	if err != nil {
		pr.ChecksCount.ReadFailed = true
	}
	if !ofHead {
		return
	}
	project := gitlabProject(repo)
	if p.ProjectID > 0 && p.ProjectID != m.ProjectID {
		project = "/projects/" + strconv.FormatInt(p.ProjectID, 10)
	}
	c := r.gitlabChecks(project, repo+"#"+strconv.Itoa(m.IID), p)
	pr.ChecksBlocked = p.Status == "manual"
	pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = c.state, c.failing, c.pending, c.digest
	pr.ChecksCount, pr.ChecksCount.ReadFailed = c.count, c.readFailed
}

// gitlabReview puts the review state of the open MR m on pr. The reviewers' states are the answer:
// they name a request GitLab does not block the merge for (Free) and one an earlier merge check
// hides. detailed_merge_status still counts beside them: where a request blocks the merge
// (Premium), GitLab keeps blocking after the reviewer who asked is asked to review again or only
// comments, while their state says so no more.
func (r *forgeRun) gitlabReview(repo string, m *glMR, pr *PR) {
	status := m.DetailedMergeStatus
	// GitLab says whether approval is still owed (approval rules, Premium); otherwise no review is
	// required to merge.
	if status == "not_approved" {
		pr.ReviewDecision = "REVIEW_REQUIRED"
	}
	var reviewers []glReviewer
	var err error
	if m.Reviewers == nil || len(m.Reviewers) > 0 {
		reviewers, err = r.gitlabReviewers(repo, m.IID)
	}
	id := repo + "#" + strconv.Itoa(m.IID)
	var asking []int64
	for _, v := range reviewers {
		if v.State == "requested_changes" {
			asking = append(asking, v.User.ID)
		}
	}
	switch {
	case status == "requested_changes" || len(asking) > 0:
		r.f.noteRequesters(id, asking)
		pr.ChangesRequested, pr.ReviewDecision = true, "CHANGES_REQUESTED"
	case errors.Is(err, errNotVisible) || errors.Is(err, errForgeForbidden):
		// This server or token gives no reviewers list: the merge status is all there is.
		pr.ReviewUnread = !gitlabTellsReview(status)
	case err != nil:
		pr.ReviewUnread, pr.ReviewDecision = true, "REVIEW_REQUIRED" // never ready on partial evidence
	case !gitlabTellsReview(status):
		// No state names a request, and the status does not say whether one still blocks.
		pr.ReviewUnread = !r.f.requestsGone(id, reviewers)
	default:
		r.f.forgetRequesters(id) // GitLab says none blocks, and nobody asks
	}
}

func (f *forge) forgetRequesters(pr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.requesters, pr)
}

// noteRequesters adds who is asking for changes on pr, "repo#N".
func (f *forge) noteRequesters(pr string, asking []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, user := range asking {
		if f.requesters[pr] == nil {
			f.requesters[pr] = map[int64]bool{}
		}
		f.requesters[pr][user] = true
	}
}

// requestsGone reports whether reviewers prove that the requests on pr, "repo#N", are gone: each one
// seen asking has approved since, which drops their request (only an approval leads to
// "unapproved"). Nobody seen asking, or one no longer listed, proves nothing: a request outlives
// its author's place among the reviewers, and their asking to be reviewed again.
func (f *forge) requestsGone(pr string, reviewers []glReviewer) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	approved := map[int64]bool{}
	for _, v := range reviewers {
		approved[v.User.ID] = v.State == "approved" || v.State == "unapproved"
	}
	for user := range f.requesters[pr] {
		if !approved[user] {
			return false
		}
	}
	return len(f.requesters[pr]) > 0
}

type glReviewer struct {
	User struct {
		ID int64 `json:"id"`
	} `json:"user"`
	State string `json:"state"`
}

// gitlabReviewers is the MR's reviewers with their review states. With an error, those of the pages
// read before it.
func (r *forgeRun) gitlabReviewers(repo string, iid int) ([]glReviewer, error) {
	path := gitlabProject(repo) + "/merge_requests/" + strconv.Itoa(iid) + "/reviewers?per_page=100&page="
	var all []glReviewer
	for page := 1; page <= forgeStatusPages; page++ {
		body, h, err := r.get(path + strconv.Itoa(page))
		if err != nil {
			if page > 1 {
				// The list is there: a later 404 or 403 is a failed read, not a server without it.
				err = fmt.Errorf("gitlab reviewers page %d: %v", page, err)
			}
			return all, err
		}
		var reviewers []glReviewer
		if err := json.Unmarshal(body, &reviewers); err != nil {
			return all, fmt.Errorf("gitlab answer: %w", err)
		}
		all = append(all, reviewers...)
		if h.Get("X-Next-Page") == "" {
			return all, nil
		}
	}
	return all, errors.New("more reviewers than are read")
}

// gitlabTellsReview reports whether status says if a change request blocks the merge.
// detailed_merge_status names only the first check that fails, and a draft, a merge check still
// running (after every push), an external status check, a merge blocked by another MR and the like
// come before the requested changes: they hide a request, they do not withdraw it. The statuses here
// are the request itself and those GitLab reaches only past it (read from its source); one it adds
// later counts as hiding. The order is the current one; an older server (17.11) checks the request
// earlier.
func gitlabTellsReview(status string) bool {
	switch status {
	case "requested_changes", "mergeable", "ci_must_pass", "ci_still_running", "not_approved", "approvals_syncing",
		"discussions_not_resolved", "commits_status", "locked_paths", "locked_lfs_files", "title_regex",
		"security_policy_violations", "security_policy_pipeline_check", "need_rebase", "conflict":
		return true
	}
	return false
}

// gitlabPipelineOfHead reports whether m's head pipeline ran for its head commit. GitLab keeps the
// last pipeline on the MR until the new head has one, which a push that starts none never gets: read
// as the new head's, its failure would be told for a commit it never ran on, and that commit's own
// failure not at all. A merged-results pipeline runs on a commit GitLab made of the target branch and
// the head, so that commit's parents tell; they never change, so each is read once. A merge train's
// pipeline is taken as the head's: a push takes the MR off its train.
func (r *forgeRun) gitlabPipelineOfHead(repo string, m *glMR) (bool, error) {
	p := m.HeadPipeline
	mr := "refs/merge-requests/" + strconv.Itoa(m.IID)
	if p.SHA == "" || m.SHA == "" || strings.EqualFold(p.SHA, m.SHA) || p.Ref == mr+"/train" {
		return true, nil
	}
	if p.Ref != mr+"/merge" || !isHex(p.SHA) {
		return false, nil
	}
	key := repo + "#" + strconv.Itoa(m.IID)
	r.f.mu.Lock()
	known := r.f.mergeRefs[key]
	r.f.mu.Unlock()
	if known.sha != p.SHA {
		body, _, err := r.get(gitlabProject(repo) + "/repository/commits/" + p.SHA)
		if err != nil {
			return false, err
		}
		var c struct {
			Parents []string `json:"parent_ids"`
		}
		if err := json.Unmarshal(body, &c); err != nil {
			return false, fmt.Errorf("gitlab answer: %w", err)
		}
		if len(c.Parents) == 0 {
			return false, errors.New("gitlab answer names no parents of a merge commit")
		}
		known = mergeRef{sha: p.SHA, parents: c.Parents}
		r.f.mu.Lock()
		r.f.mergeRefs[key] = known
		r.f.mu.Unlock()
	}
	return slices.Contains(known.parents, m.SHA), nil
}

// unreadChecksWait is how long checks that a read had to leave out keep the ones it saw, none of them
// running, from being the result. Replaced in tests.
var unreadChecksWait = 15 * time.Minute

// checksRead is what is remembered of the checks of one PR, for its run: the pipeline on GitLab, the
// head commit on Gitea.
type checksRead struct {
	run string
	// known is the last answer that was taken as the result, parts the checks it was made of.
	known *rollup
	parts []string
	since time.Time // the first read that left checks out, none of the later ones having read them all
}

// checksKnown keeps c as run's result: read whole, or without the checks that are no longer waited
// for.
func (f *forge) checksKnown(pr, run string, c folded, whole bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := checksRead{run: run, known: &c.rollup, parts: c.parts}
	if old := f.checks[pr]; !whole && old.run == run {
		k.since = old.since
	}
	f.checks[pr] = k
}

// checksMoving drops what is kept of pr: its checks run.
func (f *forge) checksMoving(pr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.checks, pr)
}

// checksUnread answers for a read of run that saw no check running, only seen, and left others out:
// the known result when a call failed (broke) and seen is part of it, since what is known is not
// waited for again; otherwise whether what was left out is still waited for.
func (f *forge) checksUnread(pr, run string, seen []string, broke bool) (known *rollup, awaited bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.checks[pr]
	if k.run != run {
		k = checksRead{run: run}
	}
	if broke && k.known != nil {
		if !slices.ContainsFunc(seen, func(p string) bool { return !slices.Contains(k.parts, p) }) {
			return k.known, false
		}
		k = checksRead{run: run} // the checks changed: a new result is on its way
	}
	if k.since.IsZero() {
		k.since = time.Now()
	}
	f.checks[pr] = k
	return nil, time.Since(k.since) < unreadChecksWait
}

// gitlabPipelineState is the row's word for a pipeline's status. A pipeline waiting on a manual
// job that blocks it has not passed; a skipped one ran nothing.
func gitlabPipelineState(status string) string {
	switch status {
	case "success":
		return "success"
	case "failed", "canceled":
		return "failure"
	case "skipped", "":
		return ""
	}
	return "pending" // running, pending, created, preparing, waiting_for_resource, scheduled, manual, canceling
}

// gitlabChecks is the MR's head pipeline: its status is the verdict, as GitLab computed it over
// that pipeline alone (allowed failures, blocking manual jobs and all). Its jobs, retried ones
// left out, name the failures and give the count; older pipelines of the same commit never count.
// Jobs that cannot be read leave the verdict and mark the count as unread. project is the API path
// of the project the pipeline ran in, mr the "repo#N" it is read for.
func (r *forgeRun) gitlabChecks(project, mr string, p *glPipeline) rollup {
	pipeline, status := p.ID, p.Status
	state := gitlabPipelineState(status)
	var all []check
	path := project + "/pipelines/" + strconv.FormatInt(pipeline, 10) + "/jobs?per_page=100"
	more, broke, denied := false, false, false
	for page := 1; ; page++ {
		body, h, err := r.get(path + "&page=" + strconv.Itoa(page))
		if err != nil {
			more, broke = true, true
			denied = errors.Is(err, errNotVisible) || errors.Is(err, errForgeForbidden)
			break
		}
		var jobs []struct {
			Name         string `json:"name"`
			Status       string `json:"status"`
			WebURL       string `json:"web_url"`
			AllowFailure bool   `json:"allow_failure"`
			StartedAt    string `json:"started_at"`
			FinishedAt   string `json:"finished_at"`
		}
		if json.Unmarshal(body, &jobs) != nil {
			more, broke = true, true
			break
		}
		for _, j := range jobs {
			c := check{name: j.Name, url: j.WebURL, state: j.Status, stamp: j.StartedAt + "|" + j.FinishedAt}
			switch j.Status {
			case "success":
				c.verdict = checkPassed
			case "failed", "canceled":
				c.verdict = checkFailed
				if j.AllowFailure {
					c.verdict = checkPassed
				}
			case "manual":
				// A manual job allowed to fail is optional; one that is not blocks the pipeline.
				c.verdict = checkSkipped
				if !j.AllowFailure {
					c.verdict = checkPending
				}
			case "skipped":
				c.verdict = checkSkipped
			default:
				c.verdict = checkPending
			}
			all = append(all, c)
		}
		if h.Get("X-Next-Page") == "" {
			break
		}
		if page >= forgeStatusPages {
			more = true
			break
		}
	}
	c := foldChecks(all, more, broke)
	c.digest = digestOf(append(slices.Clone(c.parts), "pipeline|"+strconv.FormatInt(pipeline, 10)+"|"+status))
	// A failed pipeline is over: jobs past the pages read leave the count open, not the verdict. Jobs
	// that could not be read do for unreadChecksWait, or the failure would be told without its names; jobs
	// this account may not see (a private fork's) never come, so the failure stands without them.
	c.state, c.pending = state, state == "pending" || (state == "failure" && c.count.Pending > 0)
	run := strconv.FormatInt(pipeline, 10) + "|" + p.FinishedAt
	switch {
	case state != "failure" || c.pending:
		r.f.checksMoving(mr)
	case broke:
		known, awaited := r.f.checksUnread(mr, run, c.parts, true)
		if known != nil {
			return *known
		}
		if c.pending = awaited && !denied; !c.pending {
			r.f.checksKnown(mr, run, c, false)
		}
	default:
		r.f.checksKnown(mr, run, c, true)
	}
	switch {
	case state == "pending" && len(c.failing) > 0:
		// A job that blocks the pipeline already failed while others run: the pipeline fails
		// unless that job is retried, so it reads as failing early, as GitHub's rollup does. A
		// watch tells pr.checks.failing from it; the final verdict is still the pipeline's.
		c.state = "failure"
	case state != "failure":
		c.failing = nil
	}
	if state == "" {
		c.digest = "" // nothing ran, as rollupPages answers it
	}
	return c.rollup
}

// --- Gitea / Forgejo ---------------------------------------------------------------------------

type gtPull struct {
	ID     int64  `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	// Draft is absent before Gitea 1.22, where a draft is a title with a WIP prefix.
	Draft     *bool  `json:"draft"`
	Merged    bool   `json:"merged"`
	Mergeable bool   `json:"mergeable"`
	MergeBase string `json:"merge_base"`
	MergedAt  string `json:"merged_at"`
	ClosedAt  string `json:"closed_at"`
	Base      struct {
		SHA  string `json:"sha"`
		Repo *struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
	Head struct {
		Label string `json:"label"`
		Ref   string `json:"ref"`
		SHA   string `json:"sha"`
		Repo  *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	// single: the merge check is known to have started for these commits: this body was read by its
	// own GET, which (on Gitea's delayed merge check) starts it, or one was for the same commits.
	single bool
	// unreadable: that GET failed, so a false Mergeable from the list says nothing.
	unreadable bool
	// seq is which body read of the run this came from (forgeRun.reads): of two bodies of one PR the
	// higher one is the later read.
	seq int
}

// draft reports a draft PR: Gitea's own field, or before it existed the default WIP prefixes
// (WORK_IN_PROGRESS_PREFIXES).
func (p *gtPull) draft() bool {
	if p.Draft != nil {
		return *p.Draft
	}
	t := strings.ToUpper(strings.TrimSpace(p.Title))
	return strings.HasPrefix(t, "WIP:") || strings.HasPrefix(t, "[WIP]")
}

// branch is the source branch the PR was opened from. Once that branch is deleted (a merge that
// removes it), Gitea answers the PR's internal ref (refs/pull/N/head) as head.ref and keeps the
// branch name in head.label (measured on Gitea 28.4).
func (p *gtPull) branch() string {
	if strings.HasPrefix(p.Head.Ref, "refs/pull/") {
		return p.Head.Label
	}
	return p.Head.Ref
}

func giteaRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func (r *forgeRun) giteaFetch(repo string, keys []Key) {
	// A key whose read a hold cut off (r.held set by now) is left out of both done and failed: it
	// is asked again after the hold. Every PR read before the hold is still answered.
	cut := func(err error) bool { return err != nil && r.held != nil }
	pulls := map[Key]*gtPull{}
	var branches []Key
	for _, k := range keys {
		if k.Number <= 0 {
			branches = append(branches, k)
		}
	}
	// The bodies of the PRs asked by number and the one list that answers every branch are read in
	// the refresh order (keys is sorted by it), the list at the place of the first branch. Reading
	// all the bodies first would leave a window no larger than their number without a call for the
	// list, and the branches, whatever turn they had, would never be reached.
	listed := false
	for _, k := range keys {
		if k.Number <= 0 {
			if listed {
				continue
			}
			listed = true
			sent := r.held == nil // else every call of the list is refused unsent
			found, err := r.giteaBranchPulls(repo, branches)
			for _, b := range branches {
				switch p := found[b]; {
				case p != nil:
					pulls[b] = p
				case cut(err):
					if sent {
						if r.stuck == nil {
							r.stuck = map[Key]bool{}
						}
						r.stuck[b] = true
					}
				case err != nil:
					r.failed[b] = true
				default:
					r.answer(b, nil)
				}
			}
			continue
		}
		p, err := r.giteaPull(repo, k.Number)
		switch {
		case cut(err):
		case errors.Is(err, errNotVisible):
			r.answer(k, nil)
		case err != nil:
			r.failed[k] = true
		case p == nil:
			r.answer(k, nil)
		default:
			pulls[k] = p
		}
	}
	// One answer per PR, however many keys name it: a second build would cost its calls again
	// and read the same PR's merge state twice in one refresh. Once the host is held, the calls
	// below fail at once and the PRs are answered with those reads as unread.
	built := map[int]*PR{}
	short := map[int]bool{}
	// Of several bodies of one PR (by number and by its branch) the later read is the one that
	// answers: the list may have been read before the PR's own GET, which is then the newer state.
	latest, own := map[int]*gtPull{}, map[int]*gtPull{}
	for _, k := range keys {
		p := pulls[k]
		if p == nil {
			continue
		}
		if latest[p.Number] == nil || p.seq > latest[p.Number].seq {
			latest[p.Number] = p
		}
		if p.single {
			own[p.Number] = p
		}
	}
	for n, p := range latest {
		// A GET of its own for the same commits has started the merge check already, and its true
		// stands over the list's false, which may only mean a check not yet run.
		if o := own[n]; !p.single && o != nil && o.sig() == p.sig() {
			p.single, p.Mergeable = true, p.Mergeable || o.Mergeable
		}
	}
	for _, k := range keys {
		p := pulls[k]
		if p == nil {
			continue
		}
		p = latest[p.Number]
		pr, ok := built[p.Number]
		if !ok {
			lost := r.lost
			if p.mergeUnsure() && !p.single {
				// The list's false may be a check not yet run; the PR's own GET starts it.
				if a, err := r.giteaPull(repo, p.Number); err == nil && a != nil {
					a.single = true
					p = a
				} else {
					p.unreadable = true
				}
			}
			pr = r.giteaPR(repo, p)
			built[p.Number] = pr
			short[p.Number] = r.lost > lost
		}
		r.answer(k, pr)
		r.cut[k] = short[p.Number]
		if r.holders == nil {
			r.holders = map[string][]Key{}
		}
		id := repo + "#" + strconv.Itoa(p.Number)
		r.holders[id] = append(r.holders[id], k)
	}
}

// sig names the commits a PR's merge state was computed for: its head, target tip and merge base.
func (p *gtPull) sig() string { return p.Head.SHA + "|" + p.Base.SHA + "|" + p.MergeBase }

// mergeUnsure: an open, ready PR that says it cannot merge.
func (p *gtPull) mergeUnsure() bool {
	return p.State == "open" && !p.Merged && !p.draft() && !p.Mergeable
}

func (r *forgeRun) giteaPull(repo string, n int) (*gtPull, error) {
	body, _, err := r.get(giteaRepo(repo) + "/pulls/" + strconv.Itoa(n))
	if err != nil {
		return nil, err
	}
	var p gtPull
	if json.Unmarshal(body, &p) != nil {
		return nil, errors.New("gitea answer does not read")
	}
	if p.Number != n {
		return nil, nil
	}
	p.single = true
	r.reads++
	p.seq = r.reads
	return &p, nil
}

// giteaBranchPulls reads the repository's PRs newest first (the list's default order) and gives
// each branch the first one opened from it in the repository itself: a fork's branch of the same
// name is someone else's work. A branch's answer does not depend on which other branches are
// asked with it: the newest PR of a branch comes before its older ones on every page. The default
// branch, which every PR's base names, is given none: it is the base of everyone's PRs.
func (r *forgeRun) giteaBranchPulls(repo string, keys []Key) (map[Key]*gtPull, error) {
	want := map[string]Key{}
	for _, k := range keys {
		want[k.Branch] = k
	}
	found := map[Key]*gtPull{}
	seen := 0
	for page := 1; page <= forgeListPages && len(found) < len(want); page++ {
		q := url.Values{"state": {"all"}, "limit": {strconv.Itoa(forgePageLen)}, "page": {strconv.Itoa(page)}}
		body, h, err := r.get(giteaRepo(repo) + "/pulls?" + q.Encode())
		if errors.Is(err, errNotVisible) {
			return found, nil
		}
		if err != nil {
			return found, err // what the earlier pages found stands
		}
		var ps []gtPull
		if json.Unmarshal(body, &ps) != nil {
			return found, errors.New("gitea answer does not read")
		}
		r.reads++
		seen += len(ps)
		for i := range ps {
			p := &ps[i]
			if p.Base.Repo != nil {
				delete(want, p.Base.Repo.DefaultBranch)
			}
			k, ok := want[p.branch()]
			if _, done := found[k]; !ok || done || p.Number <= 0 || p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, repo) {
				continue
			}
			p.seq = r.reads
			found[k] = p
		}
		if len(ps) == 0 || !forgeMore(h, seen) {
			break
		}
	}
	return found, nil
}

// giteaConfirmAfter is how long after a first "cannot merge" the same answer, for the same head,
// target tip and merge base, confirms a conflict. Replaced in tests.
var giteaConfirmAfter = 30 * time.Second

// giteaConflict reports whether an open, ready PR's false mergeable is a conflict. Gitea answers
// false while it (re)tests a PR, after a failed test and for unrelated histories as well as for a
// conflict, and its API tells them apart nowhere (measured on Gitea 28.4: a clean PR read false
// right after its base took a merge, true seconds later). A test settles in seconds, so a false
// that two reads at least giteaConfirmAfter apart agree on, for the same head, target tip and merge
// base, is taken as the conflict it almost always is; until then the state is unknown. The target
// tip is part of it because a target that moves keeps its merge base and starts a new test.
// Anything else, a draft included, forgets the first read.
func (f *forge) giteaConflict(repo string, p *gtPull, now time.Time) bool {
	key := repo + "#" + strconv.Itoa(p.Number)
	sig := p.sig()
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.Mergeable || p.State != "open" || p.draft() {
		delete(f.unmergeable, key)
		return false
	}
	seen, ok := f.unmergeable[key]
	if !ok || seen.sig != sig {
		f.unmergeable[key] = unmergeableSeen{at: now, sig: sig}
		return false
	}
	return now.Sub(seen.at) >= giteaConfirmAfter
}

func (r *forgeRun) giteaPR(repo string, p *gtPull) *PR {
	state := "open"
	switch {
	case p.Merged:
		state = "merged"
	case p.State == "closed":
		state = "closed"
	}
	draft := state == "open" && p.draft()
	pr := &PR{Number: p.Number, State: state, Draft: draft,
		URL: forgePRURL(r.s, repo, p.Number), Provider: r.s.Kind, Repo: repo, Title: p.Title, Head: p.Head.SHA}
	if p.ID > 0 {
		pr.NodeID = "gitea:" + strconv.FormatInt(p.ID, 10)
	}
	switch state {
	case "merged":
		pr.ClosedAt = forgeTime(p.MergedAt)
	case "closed":
		pr.ClosedAt = forgeTime(p.ClosedAt)
	}
	if state != "open" {
		r.f.giteaConflict(repo, p, time.Now()) // forgets it
		return pr
	}
	r.f.readOpen(repo+"#"+strconv.Itoa(p.Number), time.Now())
	// Gitea's mergeable is false for a draft as well as for a conflict (measured on Gitea 28.4:
	// a clean draft reads false, the same PR out of draft reads true).
	switch {
	case draft:
		r.f.giteaConflict(repo, p, time.Now()) // forgets it
		pr.Mergeable = "UNKNOWN"
	case p.unreadable:
		pr.Mergeable = "UNKNOWN"
	case p.Mergeable:
		r.f.giteaConflict(repo, p, time.Now())
		pr.Mergeable = "MERGEABLE"
	case r.f.giteaConflict(repo, p, time.Now()):
		pr.Mergeable, pr.Conflict = "CONFLICTING", true
	default:
		pr.Mergeable = "UNKNOWN"
	}
	r.giteaFollowUps(repo, p, pr)
	return pr
}

// giteaFollowUps reads an open PR's reviews and statuses. A limit may leave room for only one of
// the two however early the PR is read, so a refresh that a hold cuts sets which goes first next
// time: the other one, once the first was read whole. When the first was itself refused, neither
// is read and Cache.keepFront picks: a limit on one of them alone would otherwise hide the other.
func (r *forgeRun) giteaFollowUps(repo string, p *gtPull, pr *PR) {
	reviews := func() {
		pr.ReviewDecision, pr.ChangesRequested, pr.ReviewUnread = r.giteaReviews(repo, p.Number)
	}
	statuses := func() {
		if isHex(p.Head.SHA) {
			c := r.giteaChecks(repo, repo+"#"+strconv.Itoa(p.Number), p.Head.SHA)
			pr.ChecksBlocked = c.blocked
			pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = c.state, c.failing, c.pending, c.digest
			pr.ChecksCount, pr.ChecksCount.ReadFailed = c.count, c.readFailed
		}
	}
	id := repo + "#" + strconv.Itoa(p.Number)
	r.f.mu.Lock()
	swapped := r.f.statusesFirst[id]
	r.f.mu.Unlock()
	first, second := reviews, statuses
	if swapped {
		first, second = statuses, reviews
	}
	held, lost := r.held != nil, r.lost
	first()
	firstCut := r.lost > lost
	second()
	next := !swapped
	switch {
	case held:
		// First: the window never reached this PR. Whether the first read went out says nothing then
		// (statuses of a body with no head SHA send nothing), and the refused second one is no read.
		return
	case r.lost == lost:
		next = false // read whole
	case !firstCut:
	case r.f.keepFront():
		next = swapped
	}
	if r.order == nil {
		r.order = map[string]bool{}
	}
	r.order[id] = next
}

// keepOrder applies the run's follow-up order changes. kept names the keys answered with a PR
// snapshot of this run that some cache entry still holds, the key's own or a sibling's: a PR none of
// its keys is among was read again by a newer call while this one ran, and what this run learned
// about its reads no longer holds. nil applies every change.
func (r *forgeRun) keepOrder(kept map[Key]bool) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	for id, swapped := range r.order {
		if kept != nil && !slices.ContainsFunc(r.holders[id], func(k Key) bool { return kept[k] }) {
			continue
		}
		if swapped {
			r.f.statusesFirst[id] = true
		} else {
			delete(r.f.statusesFirst, id)
		}
	}
}

// giteaReviews is the review decision from each reviewer's latest standing review, over every page.
// Gitea's API does not say whether the branch requires an approval, so, as on Bitbucket, a PR
// counts as reviewed only once someone approved it. A read that fails, on any page, or reviews
// left unread say REVIEW_REQUIRED: never ready on partial evidence.
//
// X-Total-Count counts every review, while the body leaves out other people's pending ones, so a
// page may come back short or empty with more after it: pages are read until they cover the
// total at the server's page length (giteaPageLen). When that length cannot be read, the longest
// page seen (1 while none had any) stands in for it.
func (r *forgeRun) giteaReviews(repo string, n int) (decision string, changes, unread bool) {
	type review struct {
		ID        int64  `json:"id"`
		State     string `json:"state"`
		Dismissed bool   `json:"dismissed"`
		Stale     bool   `json:"stale"`
		User      *struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	var rs []review
	longest := 0
	for page := 1; ; page++ {
		body, h, err := r.get(giteaRepo(repo) + "/pulls/" + strconv.Itoa(n) + "/reviews?limit=" + strconv.Itoa(forgePageLen) + "&page=" + strconv.Itoa(page))
		if err != nil {
			return "REVIEW_REQUIRED", false, true
		}
		var pageRs []review
		if json.Unmarshal(body, &pageRs) != nil {
			return "REVIEW_REQUIRED", false, true
		}
		rs = append(rs, pageRs...)
		longest = max(longest, len(pageRs))
		total, err := strconv.Atoi(h.Get("X-Total-Count"))
		if err != nil || len(rs) >= total {
			break
		}
		// Short of the total: pending reviews left out, or more pages. Only now does the page
		// length matter, and its read costs a call at most once per refresh.
		pageLen := r.giteaPageLen()
		if pageLen <= 0 {
			pageLen = max(longest, 1)
		}
		if page*pageLen >= total {
			break
		}
		if page >= forgeStatusPages {
			return "REVIEW_REQUIRED", false, true
		}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	latest := map[int64]string{}
	for _, v := range rs {
		if v.User == nil || v.Dismissed {
			continue
		}
		switch v.State {
		case "APPROVED", "REQUEST_CHANGES":
			if v.State == "APPROVED" && v.Stale {
				continue // approved an older head
			}
			latest[v.User.ID] = v.State
		}
	}
	approved := false
	for _, st := range latest {
		if st == "REQUEST_CHANGES" {
			return "CHANGES_REQUESTED", true, false
		}
		approved = true
	}
	if approved {
		return "APPROVED", false, false
	}
	return "REVIEW_REQUIRED", false, false
}

// giteaPageLen is the length of a page asked for forgePageLen items: the server answers at most
// its MAX_RESPONSE_ITEMS (/settings/api). Read at most once per refresh, and not kept past it: a
// limit lowered since would make a list read short look whole. -1 when it cannot be read.
func (r *forgeRun) giteaPageLen() int {
	if r.pageLen != 0 {
		return r.pageLen
	}
	r.pageLen = -1
	body, _, err := r.get("/settings/api")
	if err != nil {
		return r.pageLen
	}
	var st struct {
		MaxResponseItems int `json:"max_response_items"`
	}
	if json.Unmarshal(body, &st) == nil && st.MaxResponseItems > 0 {
		r.pageLen = min(forgePageLen, st.MaxResponseItems)
	}
	return r.pageLen
}

// giteaChecks folds the head commit's statuses (Gitea Actions report through them too): the
// latest status of each context, every page of them. The combined endpoint's state and
// total_count describe the page alone (measured on Gitea 28.4: 56 statuses with the failure on
// the second page read state "success", total_count 50, then "failure", 6), so the verdict is
// folded from the statuses themselves, and statuses left unread keep it from being a success, and for
// unreadChecksWait a failure from being the result. pr is the "repo#N" it is read for.
func (r *forgeRun) giteaChecks(repo, pr, sha string) rollup {
	var all []check
	more, broke := false, false
	for page := 1; ; page++ {
		body, h, err := r.get(giteaRepo(repo) + "/commits/" + sha + "/status?limit=" + strconv.Itoa(forgePageLen) + "&page=" + strconv.Itoa(page))
		if err != nil {
			if page == 1 {
				return rollup{readFailed: true}
			}
			more, broke = true, true
			break
		}
		var cs struct {
			Statuses []struct {
				Status    string `json:"status"`
				Context   string `json:"context"`
				TargetURL string `json:"target_url"`
				UpdatedAt string `json:"updated_at"`
			} `json:"statuses"`
		}
		if json.Unmarshal(body, &cs) != nil {
			if page == 1 {
				return rollup{readFailed: true}
			}
			more, broke = true, true
			break
		}
		for _, v := range cs.Statuses {
			c := check{name: v.Context, url: v.TargetURL, state: v.Status, stamp: v.UpdatedAt}
			switch v.Status {
			case "success", "warning":
				c.verdict = checkPassed
			case "failure", "error":
				c.verdict = checkFailed
			case "pending":
				c.verdict = checkPending
			default:
				c.verdict = checkSkipped
			}
			all = append(all, c)
		}
		if len(cs.Statuses) == 0 || !forgeMore(h, len(all)) {
			break
		}
		if page >= forgeStatusPages {
			more = true
			break
		}
	}
	c := foldChecks(all, more, broke)
	switch {
	case c.count.Pending > 0:
		r.f.checksMoving(pr)
	case more:
		known, awaited := r.f.checksUnread(pr, sha, c.parts, broke)
		if known != nil {
			return *known
		}
		if !awaited {
			// Not green, but nothing is known to run either.
			c.pending, c.blocked = c.state == "pending", c.state == "pending"
			r.f.checksKnown(pr, sha, c, false)
		}
	default:
		r.f.checksKnown(pr, sha, c, true)
	}
	return c.rollup
}

// --- shared rollup -----------------------------------------------------------------------------

type checkVerdict int

const (
	checkSkipped checkVerdict = iota
	checkPassed
	checkFailed
	checkPending
)

type check struct {
	name, url, state, stamp string
	verdict                 checkVerdict
}

// folded is a rollup with the parts its digest was made of, so a caller can fold more into it.
type folded struct {
	rollup
	parts []string
}

func digestOf(parts []string) string {
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:6])
}

// foldChecks is rollupPages for the forges' job and status lists: the same three words, failing
// checks by name, pending and a digest of every status folded. more says statuses were left
// unread, which keeps the verdict from being a success; broke that a later page failed rather
// than the bound being reached.
func foldChecks(all []check, more, broke bool) folded {
	var failed, passed, pending bool
	var failing []Check
	var parts []string
	count := ChecksCount{Complete: !more}
	for _, c := range all {
		parts = append(parts, c.name+"|"+c.state+"|"+c.stamp)
		if c.verdict == checkSkipped {
			continue
		}
		count.Total++
		switch c.verdict {
		case checkFailed:
			failed = true
			count.Failed++
			failing = addFailing(failing, Check{Name: c.name, URL: c.url})
		case checkPending:
			pending = true
			count.Pending++
		case checkPassed:
			passed = true
		}
	}
	r := rollup{digest: digestOf(parts), count: count, readFailed: broke}
	switch {
	case failed:
		r.state, r.failing, r.pending = "failure", failing, pending || more
	case pending || more:
		r.state, r.pending = "pending", true
	case passed:
		r.state = "success"
	default:
		r.digest = "" // nothing ran, as rollupPages answers it
	}
	return folded{rollup: r, parts: parts}
}

// partialHold is a fetch error that holds the host off after some keys were answered: done names
// them (answered with the fetch's map, absent meaning no PR), and the cache stores those before it
// holds, so a host that rate-limits at the same point of every refresh still moves forward.
type partialHold struct {
	err    error
	done   map[Key]bool
	failed map[Key]bool // tried and not answered, as fetch's failed map: each waits its own backoff
	cut    map[Key]bool // of done: a follow-up read was lost to the hold
	// stuck names keys neither done nor failed whose own read was sent and cut by the hold, at its
	// first call or a later one: the cache treats each as it treats a cut key (it keeps the front or
	// yields, or keeps a place behind the keys the hold never reached).
	stuck map[Key]bool
	// keep is called once the answers are stored, with the keys of done whose PR snapshot from this
	// call some entry holds, the key's own or a sibling's (a newer read of the PR may have
	// replaced it meanwhile); nil for none.
	keep func(kept map[Key]bool)
}

func (p *partialHold) Error() string { return p.err.Error() }
func (p *partialHold) Unwrap() error { return p.err }
