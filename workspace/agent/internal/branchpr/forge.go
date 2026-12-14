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
// is asked once per branch; Gitea once per repository for its newest PRs, which every branch of
// that repository is matched against. An open PR costs one more call for its head's statuses,
// and on Gitea one for its reviews. gitlab.com allows 2,000 API calls a minute per user and a
// self-hosted forge rarely limits at all, so forgeOpenTTL stays near GitHub's.

const (
	forgeOpenTTL = 3 * time.Minute
	// forgeListPages bounds the Gitea pages of newest PRs a branch is looked for in. A branch whose
	// PR is older than that many updates shows none, which is a stale branch on a busy repository.
	forgeListPages = 3
	forgePageLen   = 50
	// forgeStatusPages bounds the pages of a head's statuses one read follows.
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

// NewForge returns the cache of the forge connected at host. site is read on every refresh, so a
// connection saved, changed or removed takes effect without a restart; an error means the store
// could not be read, which keeps the answers held.
func NewForge(host string, site func() (ForgeSite, error)) *Cache {
	c := &Cache{
		Async:   func(f func()) { go f() },
		entries: map[Key]*entry{},
		batch:   batchSize,
		openTTL: forgeOpenTTL,
		Label:   host,
	}
	// The cache's token is only a "connected" marker here: the credential stays inside
	// ForgeSite.Authorize, and fetch reads the site again so a changed base URL is used at once.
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
		var wait time.Duration
		var err error
		if s.Kind == "gitlab" {
			got, bad, wait, err = gitlabFetch(s, repo, byRepo[repo])
		} else {
			got, bad, wait, err = giteaFetch(s, repo, byRepo[repo])
		}
		if err != nil {
			return nil, nil, wait, err
		}
		markFailed(failed, bad)
		for k, pr := range got {
			out[k] = pr
		}
	}
	return out, failed, 0, nil
}

// forgeGet performs one GET of path under the API base. A non-zero wait comes with an error that
// holds this host off (a rejected token, a refused scope, the rate limit); errNotVisible is a 404,
// which answers "no PR"; any other error is about this one call.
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
	UpdatedAt           string `json:"updated_at"`
}

func gitlabProject(repo string) string { return "/projects/" + url.PathEscape(repo) }

func gitlabFetch(s ForgeSite, repo string, keys []Key) (map[Key]*PR, []Key, time.Duration, error) {
	out := map[Key]*PR{}
	var failed []Key
	for _, k := range keys {
		var mr *glMR
		var wait time.Duration
		var err error
		if k.Number > 0 {
			mr, wait, err = gitlabMR(s, repo, k.Number)
		} else {
			mr, wait, err = gitlabBranchMR(s, repo, k.Branch)
		}
		switch {
		case err != nil && wait > 0:
			return nil, nil, wait, err
		case err != nil:
			failed = append(failed, k)
		case mr != nil:
			out[k] = gitlabPR(s, repo, mr)
		}
	}
	return out, failed, 0, nil
}

// gitlabBranchMR is the newest MR whose source is branch of repo itself: an MR from a fork whose
// branch shares the name is someone else's work, as on GitHub. nil when there is none.
func gitlabBranchMR(s ForgeSite, repo, branch string) (*glMR, time.Duration, error) {
	q := url.Values{"source_branch": {branch}, "state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"}, "per_page": {"20"}}
	body, _, wait, err := forgeGet(s, gitlabProject(repo)+"/merge_requests?"+q.Encode())
	if errors.Is(err, errNotVisible) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, wait, err
	}
	var mrs []glMR
	if err := json.Unmarshal(body, &mrs); err != nil {
		return nil, 0, fmt.Errorf("gitlab answer: %w", err)
	}
	for i := range mrs {
		m := &mrs[i]
		if m.SourceBranch == branch && m.SourceProjectID == m.ProjectID && m.IID > 0 {
			if _, ok := gitlabState(m.State); ok {
				return m, 0, nil
			}
		}
	}
	return nil, 0, nil
}

func gitlabMR(s ForgeSite, repo string, iid int) (*glMR, time.Duration, error) {
	body, _, wait, err := forgeGet(s, gitlabProject(repo)+"/merge_requests/"+strconv.Itoa(iid))
	if errors.Is(err, errNotVisible) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, wait, err
	}
	var m glMR
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, 0, fmt.Errorf("gitlab answer: %w", err)
	}
	if _, ok := gitlabState(m.State); !ok || m.IID != iid {
		return nil, 0, nil
	}
	return &m, 0, nil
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

func gitlabPR(s ForgeSite, repo string, m *glMR) *PR {
	state, _ := gitlabState(m.State)
	pr := &PR{Number: m.IID, State: state, Draft: state == "open" && (m.Draft || m.WorkInProgress),
		URL: forgePRURL(s, repo, m.IID), Provider: s.Kind, Title: m.Title, Head: m.SHA}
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
	switch m.DetailedMergeStatus {
	case "conflict":
		pr.Mergeable = "CONFLICTING"
	case "unchecked", "checking", "preparing", "approvals_syncing", "":
		pr.Mergeable = "UNKNOWN"
	default:
		pr.Mergeable = "MERGEABLE"
	}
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
	if isHex(m.SHA) {
		r := gitlabChecks(s, repo, m.SHA)
		pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = r.state, r.failing, r.pending, r.digest
		pr.ChecksCount, pr.ChecksCount.ReadFailed = r.count, r.readFailed
	}
	return pr
}

type glStatus struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	TargetURL    string `json:"target_url"`
	AllowFailure bool   `json:"allow_failure"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at"`
	CreatedAt    string `json:"created_at"`
}

// gitlabChecks folds the head commit's statuses: GitLab's CI jobs and external statuses alike,
// the latest of each name only. A failed job allowed to fail did not fail the pipeline.
func gitlabChecks(s ForgeSite, repo, sha string) rollup {
	var all []check
	path := gitlabProject(repo) + "/repository/commits/" + sha + "/statuses?per_page=100"
	for page := 1; ; page++ {
		body, h, _, err := forgeGet(s, path+"&page="+strconv.Itoa(page))
		if err != nil {
			if page == 1 {
				return rollup{readFailed: true}
			}
			return foldChecks(all, true, true)
		}
		var sts []glStatus
		if json.Unmarshal(body, &sts) != nil {
			return rollup{readFailed: true}
		}
		for _, v := range sts {
			c := check{name: v.Name, url: v.TargetURL, stamp: v.CreatedAt + "|" + v.StartedAt + "|" + v.FinishedAt}
			switch v.Status {
			case "success":
				c.verdict = checkPassed
			case "failed", "canceled":
				c.verdict = checkFailed
				if v.AllowFailure {
					c.verdict = checkPassed
				}
			case "running", "pending", "created", "preparing", "waiting_for_resource", "scheduled":
				c.verdict = checkPending
			default: // manual, skipped: nothing ran, and nothing will without a person
				c.verdict = checkSkipped
			}
			c.state = v.Status
			all = append(all, c)
		}
		if h.Get("X-Next-Page") == "" {
			return foldChecks(all, false, false)
		}
		if page >= forgeStatusPages {
			return foldChecks(all, true, false)
		}
	}
}

// --- Gitea / Forgejo ---------------------------------------------------------------------------

type gtPull struct {
	ID        int64  `json:"id"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	Merged    bool   `json:"merged"`
	Mergeable bool   `json:"mergeable"`
	MergedAt  string `json:"merged_at"`
	ClosedAt  string `json:"closed_at"`
	Head      struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func giteaRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func giteaFetch(s ForgeSite, repo string, keys []Key) (map[Key]*PR, []Key, time.Duration, error) {
	out := map[Key]*PR{}
	var failed, branches []Key
	for _, k := range keys {
		if k.Number <= 0 {
			branches = append(branches, k)
			continue
		}
		body, _, wait, err := forgeGet(s, giteaRepo(repo)+"/pulls/"+strconv.Itoa(k.Number))
		switch {
		case errors.Is(err, errNotVisible):
			continue
		case err != nil && wait > 0:
			return nil, nil, wait, err
		case err != nil:
			failed = append(failed, k)
			continue
		}
		var p gtPull
		if json.Unmarshal(body, &p) != nil {
			failed = append(failed, k)
			continue
		}
		if p.Number == k.Number {
			out[k] = giteaPR(s, repo, giteaRecheck(s, repo, &p))
		}
	}
	if len(branches) == 0 {
		return out, failed, 0, nil
	}
	want := map[string]Key{}
	for _, k := range branches {
		want[k.Branch] = k
	}
	found := map[Key]*gtPull{}
	for page := 1; page <= forgeListPages && len(found) < len(want); page++ {
		q := url.Values{"state": {"all"}, "sort": {"recentupdate"}, "limit": {strconv.Itoa(forgePageLen)}, "page": {strconv.Itoa(page)}}
		body, _, wait, err := forgeGet(s, giteaRepo(repo)+"/pulls?"+q.Encode())
		if errors.Is(err, errNotVisible) {
			return out, failed, 0, nil
		}
		if err != nil {
			if wait > 0 {
				return nil, nil, wait, err
			}
			return out, append(failed, branches...), 0, nil
		}
		var ps []gtPull
		if json.Unmarshal(body, &ps) != nil {
			return out, append(failed, branches...), 0, nil
		}
		for i := range ps {
			p := &ps[i]
			k, ok := want[p.Head.Ref]
			// The newest PR of the branch, from this repository itself: a fork's branch of the
			// same name is someone else's work.
			if !ok || p.Number <= 0 || p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, repo) {
				continue
			}
			if cur := found[k]; cur == nil || p.Number > cur.Number {
				found[k] = p
			}
		}
		if len(ps) < forgePageLen {
			break
		}
	}
	for k, p := range found {
		out[k] = giteaPR(s, repo, giteaRecheck(s, repo, p))
	}
	return out, failed, 0, nil
}

// giteaRecheckDelay is the wait before a second read of a PR that said it cannot merge. Gitea
// answers mergeable=false while it re-tests a PR whose base moved, not only for a conflict
// (measured on Gitea 28.4: a clean PR read false right after its base took a merge, true a few
// seconds later), and a row would then show a conflict until its next refresh. Replaced in tests.
var giteaRecheckDelay = 3 * time.Second

// giteaRecheck reads an open, ready PR that said it cannot merge once more after
// giteaRecheckDelay, and answers that read; p itself when the second read fails or is not needed.
func giteaRecheck(s ForgeSite, repo string, p *gtPull) *gtPull {
	if p.State != "open" || p.Merged || p.Draft || p.Mergeable {
		return p
	}
	time.Sleep(giteaRecheckDelay)
	body, _, _, err := forgeGet(s, giteaRepo(repo)+"/pulls/"+strconv.Itoa(p.Number))
	if err != nil {
		return p
	}
	var again gtPull
	if json.Unmarshal(body, &again) != nil || again.Number != p.Number {
		return p
	}
	return &again
}

func giteaPR(s ForgeSite, repo string, p *gtPull) *PR {
	state := "open"
	switch {
	case p.Merged:
		state = "merged"
	case p.State == "closed":
		state = "closed"
	}
	pr := &PR{Number: p.Number, State: state, Draft: state == "open" && p.Draft,
		URL: forgePRURL(s, repo, p.Number), Provider: s.Kind, Title: p.Title, Head: p.Head.SHA}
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
	case p.Draft:
		pr.Mergeable = "UNKNOWN"
	case p.Mergeable:
		pr.Mergeable = "MERGEABLE"
	default:
		pr.Mergeable, pr.Conflict = "CONFLICTING", true
	}
	pr.ReviewDecision, pr.ChangesRequested = giteaReviews(s, repo, p.Number)
	if isHex(p.Head.SHA) {
		r := giteaChecks(s, repo, p.Head.SHA)
		pr.Checks, pr.FailingChecks, pr.ChecksPending, pr.ChecksDigest = r.state, r.failing, r.pending, r.digest
		pr.ChecksCount, pr.ChecksCount.ReadFailed = r.count, r.readFailed
	}
	return pr
}

// giteaReviews is the review decision from each reviewer's latest standing review. Gitea's API does
// not say whether the branch requires an approval, so, as on Bitbucket, a PR counts as reviewed
// only once someone approved it. A failed read says REVIEW_REQUIRED: never ready on no evidence.
func giteaReviews(s ForgeSite, repo string, n int) (string, bool) {
	body, _, _, err := forgeGet(s, giteaRepo(repo)+"/pulls/"+strconv.Itoa(n)+"/reviews?limit=50")
	if err != nil {
		return "REVIEW_REQUIRED", false
	}
	var rs []struct {
		ID        int64  `json:"id"`
		State     string `json:"state"`
		Dismissed bool   `json:"dismissed"`
		Stale     bool   `json:"stale"`
		User      *struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	if json.Unmarshal(body, &rs) != nil {
		return "REVIEW_REQUIRED", false
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	latest := map[int64]string{}
	for _, r := range rs {
		if r.User == nil || r.Dismissed {
			continue
		}
		switch r.State {
		case "APPROVED", "REQUEST_CHANGES":
			if r.State == "APPROVED" && r.Stale {
				continue // approved an older head
			}
			latest[r.User.ID] = r.State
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
// combined status endpoint answers the latest status of each context.
func giteaChecks(s ForgeSite, repo, sha string) rollup {
	var all []check
	for page := 1; ; page++ {
		body, _, _, err := forgeGet(s, giteaRepo(repo)+"/commits/"+sha+"/status?limit="+strconv.Itoa(forgePageLen)+"&page="+strconv.Itoa(page))
		if err != nil {
			if page == 1 {
				return rollup{readFailed: true}
			}
			return foldChecks(all, true, true)
		}
		var cs struct {
			TotalCount int `json:"total_count"`
			Statuses   []struct {
				Status    string `json:"status"`
				Context   string `json:"context"`
				TargetURL string `json:"target_url"`
				UpdatedAt string `json:"updated_at"`
			} `json:"statuses"`
		}
		if json.Unmarshal(body, &cs) != nil {
			return rollup{readFailed: true}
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
		if len(cs.Statuses) < forgePageLen || len(all) >= cs.TotalCount {
			return foldChecks(all, false, false)
		}
		if page >= forgeStatusPages {
			return foldChecks(all, true, false)
		}
	}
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

// foldChecks is rollupPages for the forges' status lists: the same three words, failing checks by
// name, pending and a digest of every status folded. more says statuses were left unread; broke
// that a later page failed rather than the bound being reached.
func foldChecks(all []check, more, broke bool) rollup {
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
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	digest := hex.EncodeToString(sum[:6])
	r := rollup{digest: digest, count: count, readFailed: broke}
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
	return r
}
