package branchpr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// GitLab (merge requests) and Gitea / Forgejo (pull requests) on a host the member connected with
// a base URL. One Cache per connected host: a self-hosted forge fails, rate-limits or is
// disconnected on its own, and a hold on one must not hide another's rows. Key.Repo is the
// repository path under the base URL ("group/sub/proj" on GitLab, "owner/name" on Gitea).
//
// Neither API answers several branches in one call the way GraphQL aliases or Bitbucket's `q` do:
// GitLab filters by one source branch per call, and Gitea's list has no head filter at all. GitLab
// is asked once per branch, plus the open MR itself (its head pipeline and a fresh merge status)
// and that pipeline's jobs. Gitea is asked once per repository for its newest PRs, which every
// branch of that repository is matched against, plus the statuses and reviews of each open PR.
// gitlab.com allows 2,000 API calls a minute per user and a self-hosted forge rarely limits at
// all, so forgeOpenTTL stays near GitHub's.

const (
	forgeOpenTTL = 3 * time.Minute
	// forgeListPages bounds the pages of a Gitea repository's newest PRs a branch is looked for in.
	// A branch whose PR is older than that many PRs shows none.
	forgeListPages = 3
	// forgePageLen is the page asked for. A server may answer fewer (Gitea's MAX_RESPONSE_ITEMS),
	// so the end of a list is read from its Link header, never from a short page.
	forgePageLen = 50
	// forgeStatusPages bounds the pages of jobs, statuses or reviews one read follows.
	forgeStatusPages = 4
)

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
		Async:   func(f func()) { go f() },
		entries: map[Key]*entry{},
		batch:   batchSize,
		openTTL: forgeOpenTTL,
		Label:   host,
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
	f := &forge{site: site}
	c.fetch = f.fetch
	return c
}

type forge struct {
	site func() (ForgeSite, error)
}

func (f *forge) fetch(_ string, keys []Key) (map[Key]*PR, map[Key]bool, time.Duration, error) {
	s, err := f.site()
	if err != nil {
		return nil, nil, failBackoff, err
	}
	if s.Kind == "" {
		return nil, nil, failBackoff, errNotConnected
	}
	r := &forgeRun{s: s}
	out, failed := map[Key]*PR{}, map[Key]bool{}
	byRepo := map[string][]Key{}
	var repos []string
	for _, k := range keys {
		if _, ok := byRepo[k.Repo]; !ok {
			repos = append(repos, k.Repo)
		}
		byRepo[k.Repo] = append(byRepo[k.Repo], k)
	}
	for _, repo := range repos {
		var got map[Key]*PR
		var bad []Key
		if s.Kind == "gitlab" {
			got, bad = r.gitlabFetch(repo, byRepo[repo])
		} else {
			got, bad = r.giteaFetch(repo, byRepo[repo])
		}
		if r.held != nil {
			// Any call this host refused for the whole host (rate limit, rejected token, refused
			// scope) fails the batch, keeping the answers held: what was read after it is partial.
			return nil, nil, r.wait, r.held
		}
		markFailed(failed, bad)
		for k, pr := range got {
			out[k] = pr
		}
	}
	return out, failed, 0, nil
}

// forgeRun is one refresh of one host. The first answer that holds the host off stops every call
// after it, the follow-up reads (jobs, statuses, reviews) included.
type forgeRun struct {
	s    ForgeSite
	held error
	wait time.Duration
}

var errForgeHeld = errors.New("held off after an earlier answer")

// get performs one GET of path under the API base. errNotVisible is a 404, which answers "no PR";
// any other error is about this one call, or the host's hold (r.held).
func (r *forgeRun) get(path string) ([]byte, http.Header, error) {
	if r.held != nil {
		return nil, nil, errForgeHeld
	}
	body, h, wait, err := forgeGet(r.s, path)
	if err != nil && wait > 0 {
		r.held, r.wait = err, wait
	}
	return body, h, err
}

// forgeGet performs one GET of path under the API base. A non-zero wait comes with an error that
// holds this host off (a rejected token, a refused scope, the rate limit).
func forgeGet(s ForgeSite, path string) ([]byte, http.Header, time.Duration, error) {
	req, err := http.NewRequest("GET", s.APIBase+path, nil)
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
	case http.StatusForbidden:
		// A token without the API scope (read_api on GitLab, read:repository on Gitea) will not
		// gain it until it is replaced in Settings.
		return nil, nil, settledTTL, fmt.Errorf("%s refused the read (%d)", s.Kind, resp.StatusCode)
	case http.StatusTooManyRequests:
		return nil, nil, rateWait(resp.Header, time.Now()), fmt.Errorf("%s rate limit", s.Kind)
	}
	return nil, nil, 0, fmt.Errorf("%s %d", s.Kind, resp.StatusCode)
}

// linkNext reports whether a Gitea answer's Link header names a next page.
func linkNext(h http.Header) bool {
	for _, v := range h.Values("Link") {
		for _, part := range strings.Split(v, ",") {
			if strings.Contains(part, `rel="next"`) {
				return true
			}
		}
	}
	return false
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
	// HeadPipeline is the MR's own pipeline for its head (only on a single MR's answer). nil: no
	// pipeline ran for it.
	HeadPipeline *struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	} `json:"head_pipeline"`
}

func gitlabProject(repo string) string { return "/projects/" + url.PathEscape(repo) }

// gitlabListLen is the page of a branch's MRs searched for one from the repository itself. MRs
// from forks whose branch shares the name come first only on a busy, fork-heavy project.
const gitlabListLen = 100

func (r *forgeRun) gitlabFetch(repo string, keys []Key) (map[Key]*PR, []Key) {
	out := map[Key]*PR{}
	var failed []Key
	for _, k := range keys {
		var mr *glMR
		var err error
		if k.Number > 0 {
			mr, err = r.gitlabMR(repo, k.Number)
		} else if mr, err = r.gitlabBranchMR(repo, k.Branch); err == nil && mr != nil && mr.State == "opened" {
			// The list carries no head pipeline; the MR itself does, with its merge status
			// computed afresh after the list's recheck.
			mr, err = r.gitlabMR(repo, mr.IID)
		}
		switch {
		case r.held != nil:
			return nil, nil
		case err != nil:
			failed = append(failed, k)
		case mr != nil:
			out[k] = r.gitlabPR(repo, mr)
		}
	}
	return out, failed
}

// gitlabBranchMR is the newest MR whose source is branch of repo itself: an MR from a fork whose
// branch shares the name is someone else's work, as on GitHub. nil when there is none.
func (r *forgeRun) gitlabBranchMR(repo, branch string) (*glMR, error) {
	q := url.Values{"source_branch": {branch}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"},
		"per_page": {strconv.Itoa(gitlabListLen)}, "with_merge_status_recheck": {"true"}}
	body, _, err := r.get(gitlabProject(repo) + "/merge_requests?" + q.Encode())
	if errors.Is(err, errNotVisible) {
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
				return m, nil
			}
		}
	}
	return nil, nil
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

// gitlabState maps an MR state onto the row's. A locked MR is closed to further work.
func gitlabState(s string) (string, bool) {
	switch s {
	case "opened":
		return "open", true
	case "merged":
		return "merged", true
	case "closed", "locked":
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
		URL: forgePRURL(r.s, repo, m.IID), Provider: r.s.Kind, Title: m.Title, Head: m.SHA}
	if m.ID > 0 {
		pr.NodeID = "gitlab:" + strconv.FormatInt(m.ID, 10)
	}
	switch state {
	case "merged":
		pr.ClosedAt = m.MergedAt
	case "closed":
		pr.ClosedAt = m.ClosedAt
	}
	if state != "open" {
		return pr
	}
	pr.Mergeable = gitlabMergeable(m.DetailedMergeStatus)
	pr.Conflict = m.HasConflicts || m.DetailedMergeStatus == "conflict"
	if pr.Conflict {
		pr.Mergeable = "CONFLICTING"
	}
	// GitLab says whether approval is still owed (approval rules, Premium) and whether a reviewer
	// asked for changes (16.x+); otherwise no review is required to merge.
	switch m.DetailedMergeStatus {
	case "requested_changes":
		pr.ChangesRequested, pr.ReviewDecision = true, "CHANGES_REQUESTED"
	case "not_approved":
		pr.ReviewDecision = "REVIEW_REQUIRED"
	}
	if p := m.HeadPipeline; p != nil && p.ID > 0 {
		c := r.gitlabChecks(repo, p.ID, p.Status)
		pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = c.state, c.failing, c.pending, c.digest
		pr.ChecksCount, pr.ChecksCount.ReadFailed = c.count, c.readFailed
	}
	return pr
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
// Jobs that cannot be read leave the verdict and mark the count as unread.
func (r *forgeRun) gitlabChecks(repo string, pipeline int64, status string) rollup {
	state := gitlabPipelineState(status)
	var all []check
	path := gitlabProject(repo) + "/pipelines/" + strconv.FormatInt(pipeline, 10) + "/jobs?per_page=100"
	more, broke := false, false
	for page := 1; ; page++ {
		body, h, err := r.get(path + "&page=" + strconv.Itoa(page))
		if err != nil {
			more, broke = true, true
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
	c.digest = digestOf(append(c.parts, "pipeline|"+strconv.FormatInt(pipeline, 10)+"|"+status))
	c.state, c.pending = state, state == "pending" || (state == "failure" && c.pending)
	if state != "failure" {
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
	MergedAt  string `json:"merged_at"`
	ClosedAt  string `json:"closed_at"`
	Head      struct {
		Label string `json:"label"`
		Ref   string `json:"ref"`
		SHA   string `json:"sha"`
		Repo  *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	// recheckFailed: the second read of a PR that said it cannot merge failed, so its merge state
	// is unknown rather than a conflict.
	recheckFailed bool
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

func (r *forgeRun) giteaFetch(repo string, keys []Key) (map[Key]*PR, []Key) {
	var failed, branches []Key
	pulls := map[Key]*gtPull{}
	for _, k := range keys {
		if k.Number <= 0 {
			branches = append(branches, k)
			continue
		}
		p, err := r.giteaPull(repo, k.Number)
		switch {
		case r.held != nil:
			return nil, nil
		case errors.Is(err, errNotVisible):
		case err != nil:
			failed = append(failed, k)
		case p != nil:
			pulls[k] = p
		}
	}
	if len(branches) > 0 {
		found, err := r.giteaBranchPulls(repo, branches)
		switch {
		case r.held != nil:
			return nil, nil
		case err != nil:
			failed = append(failed, branches...)
		}
		for k, p := range found {
			pulls[k] = p
		}
	}
	r.giteaRecheck(repo, pulls)
	if r.held != nil {
		return nil, nil
	}
	out := map[Key]*PR{}
	for k, p := range pulls {
		out[k] = r.giteaPR(repo, p)
	}
	return out, failed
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
	return &p, nil
}

// giteaBranchPulls reads the repository's PRs newest first (the list's default order) and gives
// each branch the first one opened from it in the repository itself: a fork's branch of the same
// name is someone else's work. A branch's answer does not depend on which other branches are
// asked with it: the newest PR of a branch comes before its older ones on every page.
func (r *forgeRun) giteaBranchPulls(repo string, keys []Key) (map[Key]*gtPull, error) {
	want := map[string]Key{}
	for _, k := range keys {
		want[k.Branch] = k
	}
	found := map[Key]*gtPull{}
	for page := 1; page <= forgeListPages && len(found) < len(want); page++ {
		q := url.Values{"state": {"all"}, "limit": {strconv.Itoa(forgePageLen)}, "page": {strconv.Itoa(page)}}
		body, h, err := r.get(giteaRepo(repo) + "/pulls?" + q.Encode())
		if errors.Is(err, errNotVisible) {
			return found, nil
		}
		if err != nil {
			return nil, err
		}
		var ps []gtPull
		if json.Unmarshal(body, &ps) != nil {
			return nil, errors.New("gitea answer does not read")
		}
		for i := range ps {
			p := &ps[i]
			k, ok := want[p.branch()]
			if _, done := found[k]; !ok || done || p.Number <= 0 || p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, repo) {
				continue
			}
			found[k] = p
		}
		if !linkNext(h) {
			break
		}
	}
	return found, nil
}

// giteaRecheckDelay is the wait before a second read of the PRs that said they cannot merge.
// Gitea answers mergeable=false while it re-tests a PR whose base moved, not only for a conflict
// (measured on Gitea 28.4: a clean PR read false right after its base took a merge, true a few
// seconds later), and a row would then show a conflict until its next refresh. One wait per
// repository, however many PRs it covers. Replaced in tests.
var giteaRecheckDelay = 3 * time.Second

// giteaRecheck reads each open, ready PR of pulls that said it cannot merge once more after
// giteaRecheckDelay and keeps that answer. A second read that fails leaves the merge state unknown.
func (r *forgeRun) giteaRecheck(repo string, pulls map[Key]*gtPull) {
	var due []Key
	for k, p := range pulls {
		if p.State == "open" && !p.Merged && !p.draft() && !p.Mergeable {
			due = append(due, k)
		}
	}
	if len(due) == 0 {
		return
	}
	time.Sleep(giteaRecheckDelay)
	again := map[int]*gtPull{}
	for _, k := range due {
		p := pulls[k]
		if a, ok := again[p.Number]; ok {
			pulls[k] = a
			continue
		}
		a, err := r.giteaPull(repo, p.Number)
		if r.held != nil {
			return
		}
		if err != nil || a == nil {
			cp := *p
			cp.recheckFailed = true
			a = &cp
		}
		again[p.Number] = a
		pulls[k] = a
	}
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
		URL: forgePRURL(r.s, repo, p.Number), Provider: r.s.Kind, Title: p.Title, Head: p.Head.SHA}
	if p.ID > 0 {
		pr.NodeID = "gitea:" + strconv.FormatInt(p.ID, 10)
	}
	switch state {
	case "merged":
		pr.ClosedAt = p.MergedAt
	case "closed":
		pr.ClosedAt = p.ClosedAt
	}
	if state != "open" {
		return pr
	}
	// Gitea's mergeable is false for a draft as well as for a conflict (measured on Gitea 28.4:
	// a clean draft reads false, the same PR out of draft reads true), so only a ready PR's false,
	// confirmed by giteaRecheck, is a conflict.
	switch {
	case draft || p.recheckFailed:
		pr.Mergeable = "UNKNOWN"
	case p.Mergeable:
		pr.Mergeable = "MERGEABLE"
	default:
		pr.Mergeable, pr.Conflict = "CONFLICTING", true
	}
	pr.ReviewDecision, pr.ChangesRequested = r.giteaReviews(repo, p.Number)
	if isHex(p.Head.SHA) {
		c := r.giteaChecks(repo, p.Head.SHA)
		pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = c.state, c.failing, c.pending, c.digest
		pr.ChecksCount, pr.ChecksCount.ReadFailed = c.count, c.readFailed
	}
	return pr
}

// giteaReviews is the review decision from each reviewer's latest standing review, over every page.
// Gitea's API does not say whether the branch requires an approval, so, as on Bitbucket, a PR
// counts as reviewed only once someone approved it. A read that fails, on any page, says
// REVIEW_REQUIRED: never ready on partial evidence.
func (r *forgeRun) giteaReviews(repo string, n int) (string, bool) {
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
	for page := 1; ; page++ {
		body, h, err := r.get(giteaRepo(repo) + "/pulls/" + strconv.Itoa(n) + "/reviews?limit=" + strconv.Itoa(forgePageLen) + "&page=" + strconv.Itoa(page))
		if err != nil {
			return "REVIEW_REQUIRED", false
		}
		var pageRs []review
		if json.Unmarshal(body, &pageRs) != nil {
			return "REVIEW_REQUIRED", false
		}
		rs = append(rs, pageRs...)
		// The reviews list sends X-Total-Count but no Link header.
		total, err := strconv.Atoi(h.Get("X-Total-Count"))
		if err != nil || len(pageRs) == 0 || len(rs) >= total {
			break
		}
		if page >= forgeStatusPages {
			return "REVIEW_REQUIRED", false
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
			return "CHANGES_REQUESTED", true
		}
		approved = true
	}
	if approved {
		return "APPROVED", false
	}
	return "REVIEW_REQUIRED", false
}

// giteaChecks folds the head commit's statuses (Gitea Actions report through them too). The
// combined status endpoint answers the latest status of each context. Its state covers every
// status, not just the page, and is the verdict; its total_count is the page's length, so the
// pages are followed by their Link header (measured on Gitea 28.4: 56 statuses read as
// total_count 50 and 6, X-Total-Count 56).
func (r *forgeRun) giteaChecks(repo, sha string) rollup {
	var all []check
	verdict := ""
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
			State    string `json:"state"`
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
		if page == 1 {
			verdict = cs.State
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
		if !linkNext(h) {
			break
		}
		if page >= forgeStatusPages {
			more = true
			break
		}
	}
	c := foldChecks(all, more, broke)
	if len(all) == 0 {
		return c.rollup // nothing ran
	}
	switch verdict {
	case "failure", "error":
		c.state = "failure"
	case "pending":
		c.state, c.pending = "pending", true
	case "success", "warning":
		c.state, c.pending = "success", false
	}
	if c.state != "failure" {
		c.failing = nil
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
// unread; broke that a later page failed rather than the bound being reached.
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
