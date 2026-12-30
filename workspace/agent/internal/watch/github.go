package watch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// GitHub event types this source produces over REST. pr.review.threads_unresolved needs
// GraphQL (REST has no resolved state for a thread); it is offered only when Threads is set.
var githubTypes = []string{
	"pr.checks.completed", "pr.checks.failing", "pr.checks.failed",
	"pr.conflict", "pr.mergeable", "pr.ready",
	"pr.merged", "pr.closed",
	"pr.review.changes_requested",
}

const typeThreads = "pr.review.threads_unresolved"

// ghThreadFailLimit is how many threads reads in a row may fail before the whole read fails.
const ghThreadFailLimit = 3

// Poll intervals the source suggests.
const (
	ghBusyAfter    = 15 * time.Second // checks running, or mergeability still being computed
	ghOpenAfter    = time.Minute
	ghSettledAfter = 30 * time.Minute // merged or closed: only a reopen can change it
)

// ghLimitWait is the wait after a rate-limit answer that names no time; GitHub asks for at least a
// minute after a secondary limit.
const ghLimitWait = 2 * time.Minute

// ghBudgetShare is the share of the token's hourly limit this source may spend (ADR 0133 rule
// 6.2). A 304 is not counted by GitHub and is not counted here.
const ghBudgetShare = 10

// GitHub reads pull requests over REST with conditional requests: a 304 costs nothing against
// the primary rate limit, so a watched PR that did not change is nearly free to ask about.
type GitHub struct {
	// Token returns the member's github.com token, "" when GitHub is not connected.
	Token func() (string, error)
	// Renew returns a fresh token after GitHub rejected the given one.
	Renew func(rejected string) (string, error)
	// Threads counts a PR's unresolved review threads. It is read only for a subject whose
	// watches ask for pr.review.threads_unresolved, and each read is one counted request.
	Threads func(ctx context.Context, repo string, number int) (int, error)
	// API is the REST base; tests point it at a local server.
	API    string
	Client *http.Client

	mu          sync.Mutex
	windowStart time.Time
	spent       int       // counted requests in the current hour
	limit       int       // the token's hourly limit as GitHub last stated it
	gqlUntil    time.Time // a GraphQL rate limit holds every GraphQL read until then
	now         func() time.Time
}

// NewGitHub returns the github.com source.
func NewGitHub(token func() (string, error), renew func(string) (string, error)) *GitHub {
	return &GitHub{Token: token, Renew: renew, API: "https://api.github.com", Client: redirectpolicy.Client(20 * time.Second)}
}

func (g *GitHub) Kind() string { return "github" }

func (g *GitHub) Types() []string {
	t := append([]string(nil), githubTypes...)
	if g.Threads != nil {
		t = append(t, typeThreads)
	}
	return t
}

var (
	ghRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	ghRefRE  = regexp.MustCompile(`^(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#|#)?([1-9][0-9]{0,9})$`)
	ghURLRE  = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,9})(?:[/?#].*)?$`)
)

// ParseGitHubRef turns "owner/repo#12", "#12" / "12" (with defaultRepo) or a pull request URL
// into the repository and number.
func ParseGitHubRef(ref, defaultRepo string) (repo string, number int, ok bool) {
	ref = strings.TrimSpace(ref)
	if m := ghURLRE.FindStringSubmatch(ref); m != nil {
		repo, number = m[1], atoi(m[2])
	} else if m := ghRefRE.FindStringSubmatch(ref); m != nil {
		repo, number = m[1], atoi(m[2])
		if repo == "" {
			repo = defaultRepo
		}
	} else {
		return "", 0, false
	}
	if !validRepo(repo) || number <= 0 {
		return "", 0, false
	}
	// GitHub names are case-insensitive; one spelling keeps one subject per PR.
	return strings.ToLower(repo), number, true
}

// validRepo is owner/repo with neither part "." or "..", which would change the API path.
func validRepo(repo string) bool {
	if !ghRepoRE.MatchString(repo) {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	return owner != "." && owner != ".." && name != "." && name != ".."
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func ghSubject(repo string, n int) SubjectID { return SubjectID(fmt.Sprintf("github:%s#%d", repo, n)) }

func parseGHSubject(id SubjectID) (string, int, bool) {
	rest, ok := strings.CutPrefix(string(id), "github:")
	if !ok {
		return "", 0, false
	}
	repo, num, ok := strings.Cut(rest, "#")
	if !ok || !validRepo(repo) {
		return "", 0, false
	}
	n := atoi(num)
	return repo, n, n > 0
}

func (g *GitHub) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	repo, n, ok := ParseGitHubRef(ref, defaultRepo)
	if !ok {
		if defaultRepo == "" && ghRefRE.MatchString(strings.TrimSpace(ref)) {
			return Resolved{}, &ErrRefused{"a bare #N needs a GitHub repository in this session's working copy; give owner/repo#N"}
		}
		return Resolved{}, &ErrRefused{"give a pull request as owner/repo#N, #N in this session's repository, or its https://github.com/… URL"}
	}
	var pr ghPull
	status, err := g.getJSON(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), "", &pr)
	switch {
	case err != nil:
		return Resolved{}, err
	case status == http.StatusNotFound:
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is not a pull request your GitHub connection can read; for an issue, watch issue.closed, issue.reopened, issue.labeled or issue.commented, and for a discussion, discussion.commented or discussion.answered", repo, n)}
	case status != http.StatusOK:
		return Resolved{}, errors.New(ghAnswered(status))
	}
	return Resolved{Subject: ghSubject(repo, n), URL: SafeURL(pr.HTMLURL)}, nil
}

// ghCursor is what one Poll keeps for the next: each endpoint's ETag and the part of its last
// 200 answer this source uses, so a 304 can be answered from it.
type ghCursor struct {
	Pull    ghCached[ghPull]      `json:"pull"`
	Runs    ghCached[ghCheckRuns] `json:"runs"`
	Status  ghCached[ghStatus]    `json:"status"`
	Reviews ghCached[[]ghReview]  `json:"reviews"`
	// ThreadEpisode counts the times the unresolved threads went back to zero, and ThreadHigh is
	// the most seen since: the version of pr.review.threads_unresolved, so a rise is news and a
	// fall is not.
	// ViewV is the cursor's format: 0 predates the pull request's title being kept, so its cached
	// answer has an ETag but no title, and a 304 would keep it that way.
	ViewV int `json:"view_v,omitempty"`
	// StatusV is ViewV's for the combined status: 0 predates the description being kept.
	StatusV int `json:"status_v,omitempty"`
	// StatusHeads is what the commit statuses of the latest heads last said and since when, the
	// current head last. A force-push can bring an earlier head back with its result already told.
	StatusHeads   []ghHeadStatuses `json:"status_heads,omitempty"`
	ThreadEpisode int              `json:"thread_episode,omitempty"`
	ThreadHigh    int              `json:"thread_high,omitempty"`
	ThreadFails   int              `json:"thread_fails,omitempty"` // consecutive failed threads reads
	// Later pages, by path, with their own ETags: a PR with many checks would otherwise spend
	// counted requests on every read even when nothing changed.
	RunPages    map[string]ghCached[ghCheckRuns] `json:"run_pages,omitempty"`
	StatusPages map[string]ghCached[ghStatus]    `json:"status_pages,omitempty"`
	ReviewPages map[string]ghCached[[]ghReview]  `json:"review_pages,omitempty"`
}

const (
	ghViewV   = 1
	ghStatusV = 1
	// ghStatusHeads bounds StatusHeads; a head older than that is read as new.
	ghStatusHeads = 8
)

type ghHeadStatuses struct {
	Head     string                  `json:"head"`
	Contexts map[string]ghStatusSeen `json:"contexts"`
}

type ghStatusSeen struct {
	State       string `json:"state"`
	TargetURL   string `json:"target_url,omitempty"`
	Description string `json:"description,omitempty"`
	Since       string `json:"since,omitempty"` // updated_at when this was first read
}

// stampStatuses gives each status the updated_at at which its current state, target URL and
// description were first read. A workflow that re-posts the same verdict (migration-version.yml,
// on every push to the base) then keeps the version, while a result that changed and came back,
// with a pending or other state read in between, is a new one. A re-run that no read saw in any
// other state and that posts the same words and URL cannot be told from a re-post. Times are kept
// per head and never carried to another. A cursor from before has none, so a re-post between its
// last read and the next one is told once more.
func (c *ghCursor) stampStatuses(head string, st []ghStatusItem) {
	if len(st) == 0 {
		return // nothing to keep, and no reason to push an earlier head out
	}
	var was map[string]ghStatusSeen
	if i := slices.IndexFunc(c.StatusHeads, func(h ghHeadStatuses) bool { return h.Head == head }); i >= 0 {
		was = c.StatusHeads[i].Contexts
		c.StatusHeads = slices.Delete(c.StatusHeads, i, i+1)
	}
	seen := make(map[string]ghStatusSeen, len(st))
	for i, s := range st {
		now := ghStatusSeen{State: s.State, TargetURL: s.TargetURL, Description: s.Description, Since: s.UpdatedAt}
		if w, ok := was[s.Context]; ok && w.State == now.State && w.TargetURL == now.TargetURL && w.Description == now.Description {
			now.Since = w.Since
		}
		seen[s.Context] = now
		st[i].UpdatedAt = now.Since
	}
	c.StatusHeads = append(c.StatusHeads, ghHeadStatuses{Head: head, Contexts: seen})
	c.StatusHeads = c.StatusHeads[max(0, len(c.StatusHeads)-ghStatusHeads):]
}

type ghCached[T any] struct {
	Key  string `json:"key,omitempty"` // the path asked; a new head SHA is a new key
	ETag string `json:"etag,omitempty"`
	Val  T      `json:"val"`
}

type ghPull struct {
	// MergeableMissing says the answer had no `mergeable` key (a truncated or foreign body): null
	// is GitHub's own "still computing", a missing key is no answer about mergeability.
	// Persisted with the cursor, so a 304 served from it keeps the verdict.
	MergeableMissing bool   `json:"mergeable_missing,omitempty"`
	Title            string `json:"title"`
	State            string `json:"state"`
	Merged           bool   `json:"merged"`
	Draft            bool   `json:"draft"`
	Mergeable        *bool  `json:"mergeable"`
	MergeableState   string `json:"mergeable_state"`
	HTMLURL          string `json:"html_url"`
	ClosedAt         string `json:"closed_at"`
	MergedAt         string `json:"merged_at"`
	Head             struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		SHA string `json:"sha"`
	} `json:"base"`
}

type ghCheckRuns struct {
	Total int          `json:"total_count"`
	Runs  []ghCheckRun `json:"check_runs"`
	// Defect says the answer was not a whole check-run list: no count or no array (`{}`, `null`),
	// or an entry without a status, or a completed one without a conclusion. The events keep their
	// reading of what is there; the row's view does not call it confirmed (ViewChecks.Unverified).
	// Persisted with the cursor so a 304 served from it keeps the verdict.
	Defect bool `json:"defect,omitempty"`
}

func (c *ghCheckRuns) UnmarshalJSON(b []byte) error {
	var a struct {
		Total  *int          `json:"total_count"`
		Runs   *[]ghCheckRun `json:"check_runs"`
		Defect bool          `json:"defect"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*c = ghCheckRuns{Defect: a.Defect || a.Total == nil || *a.Total < 0 || a.Runs == nil}
	if a.Total != nil {
		c.Total = *a.Total
	}
	if a.Runs != nil {
		c.Runs = *a.Runs
	}
	for _, r := range c.Runs {
		if r.Status == "" || (r.Status == "completed" && r.Conclusion == "") {
			c.Defect = true
		}
	}
	return nil
}

type ghCheckRun struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	CompletedAt string `json:"completed_at"`
	HTMLURL     string `json:"html_url"`
}

type ghStatus struct {
	Total    int            `json:"total_count"`
	Statuses []ghStatusItem `json:"statuses"`
	// Defect is ghCheckRuns.Defect's for a combined status: no count or array, or an entry with no state.
	Defect bool `json:"defect,omitempty"`
}

func (c *ghStatus) UnmarshalJSON(b []byte) error {
	var a struct {
		Total    *int            `json:"total_count"`
		Statuses *[]ghStatusItem `json:"statuses"`
		Defect   bool            `json:"defect"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*c = ghStatus{Defect: a.Defect || a.Total == nil || *a.Total < 0 || a.Statuses == nil}
	if a.Total != nil {
		c.Total = *a.Total
	}
	if a.Statuses != nil {
		c.Statuses = *a.Statuses
	}
	for _, s := range c.Statuses {
		if s.State == "" {
			c.Defect = true
		}
	}
	return nil
}

type ghStatusItem struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	UpdatedAt   string `json:"updated_at"`
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
}

type ghReview struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
	User  struct {
		Login string `json:"login"`
	} `json:"user"`
}

const gonePull = "the pull request was deleted, its repository is gone, or it can no longer be read with your GitHub connection"

func (g *GitHub) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error) {
	repo, n, ok := parseGHSubject(subject)
	if !ok {
		return nil, raw, Hint{}, fmt.Errorf("not a github subject: %s", subject)
	}
	var cur ghCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	unserved := false // a poked read whose thread count could not be refreshed
	// The pull request itself missing or unreadable is ErrGone (the Actions source's definition:
	// 404, 403 that is not a rate limit, 410; a 5xx or a rate limit never is). The other reads
	// stay plain errors: a 404 on a head SHA's checks is a force-push, not a vanished PR.
	if cur.ViewV < ghViewV {
		cur.Pull.ETag = "" // one full read of the pull request fills the title in
	}
	if err := actionsGet(g, ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), &cur.Pull, gonePull); err != nil {
		return nil, raw, Hint{}, err
	}
	cur.ViewV = ghViewV
	pr := cur.Pull.Val
	at := g.clock()
	num := fmt.Sprintf("%s#%d", repo, n)
	ev := func(typ, version, summary string, data []DataItem) Event {
		return Event{Source: "github", Subject: subject, Type: typ, Version: version, Summary: summary, Data: data, At: at.UTC(), Ref: num}
	}
	ref := "PR " + num
	if pr.Merged || pr.State == "closed" {
		out, _ := json.Marshal(cur)
		if pr.Merged {
			return []Event{ev("pr.merged", "merged", ref+" was merged.", nil)}, out,
				Hint{After: ghSettledAfter, Settled: true, View: &SubjectView{Title: pr.Title, State: ViewMerged}}, nil
		}
		return []Event{ev("pr.closed", "closed:"+pr.ClosedAt, ref+" was closed without merging.", nil)}, out,
			Hint{After: ghSettledAfter, Settled: true, View: &SubjectView{Title: pr.Title, State: ViewClosed}}, nil
	}

	head := pr.Head.SHA
	busy := pr.Mergeable == nil
	checksOK := true
	var events []Event
	var checks ViewChecks
	if head != "" {
		if err := g.cached(ctx, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", repo, head), &cur.Runs); err != nil {
			return nil, raw, Hint{}, err
		}
		if cur.StatusV < ghStatusV {
			cur.Status.ETag, cur.StatusPages = "", nil // one full read fills the descriptions in
		}
		if err := g.cached(ctx, fmt.Sprintf("/repos/%s/commits/%s/status?per_page=100", repo, head), &cur.Status); err != nil {
			return nil, raw, Hint{}, err
		}
		runs, status, err := g.allChecks(ctx, repo, head, &cur)
		if err != nil {
			return nil, raw, Hint{}, err
		}
		cur.StatusV = ghStatusV
		cur.stampStatuses(head, status.Statuses)
		cs := summarizeChecks(runs, status)
		// Pages the read stopped short of (the page limit) may hold a failing or running check: the
		// view says it is partial and never "passed", and counts only what it observed.
		unread := max(0, runs.Total-len(runs.Runs)) + max(0, status.Total-len(status.Statuses))
		checks = cs.view(unread, runs.Defect || status.Defect)
		switch {
		case cs.pending:
			busy, checksOK = true, false
			if len(cs.failed) > 0 {
				// Version is the head alone: a second failure on the same head is not told again.
				events = append(events, ev(typeChecksFailing, head,
					fmt.Sprintf("Checks on %s are failing on %s (%d failed so far), others still run.", ref, short(head), len(cs.failed)), cs.failed))
			}
		case cs.total > 0:
			version := head + ":" + cs.fingerprint
			result := "passed"
			if len(cs.failed) > 0 {
				result = fmt.Sprintf("failed (%d of %d)", len(cs.failed), cs.total)
			}
			sum := fmt.Sprintf("Checks on %s finished on %s: %s.", ref, short(head), result)
			completed := ev("pr.checks.completed", version, sum, cs.failed)
			completed.Failed = len(cs.failed) > 0
			completed.Result = checksResult(completed.Failed)
			events = append(events, completed)
			if len(cs.failed) > 0 {
				checksOK = false
				events = append(events, ev("pr.checks.failed", version, sum, cs.failed))
			}
		}
	}
	if head == "" {
		// No head to read checks for: the row's CI is unconfirmed, not "no CI".
		checks = ViewChecks{Unverified: true}
	}
	pair := head + ":" + pr.Base.SHA
	if pr.Mergeable != nil {
		if *pr.Mergeable {
			events = append(events, ev("pr.mergeable", pair, ref+" can be merged into its base.", nil))
		} else if pr.MergeableState == "dirty" {
			events = append(events, ev("pr.conflict", pair, ref+" has a merge conflict with its base.", nil))
		}
	}
	// "clean" is GitHub's own verdict (mergeable, required checks and reviews satisfied), but it
	// ignores checks that are not required, so ready also needs every check finished and none
	// failed.
	if !pr.Draft && pr.MergeableState == "clean" && checksOK {
		events = append(events, ev("pr.ready", pair, ref+" is ready to merge: checks passed, mergeable, reviews satisfied.", nil))
	}
	if err := g.cached(ctx, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo, n), &cur.Reviews); err != nil {
		return nil, raw, Hint{}, err
	}
	reviews, err := g.allReviews(ctx, repo, n, &cur)
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if id, who := changesRequested(reviews); id != 0 {
		data := make([]DataItem, 0, len(who))
		for _, w := range who {
			data = append(data, DataItem{Text: w})
		}
		events = append(events, ev("pr.review.changes_requested", strconv.FormatInt(id, 10),
			fmt.Sprintf("Changes were requested on %s.", ref), data))
	}
	if g.Threads != nil && selects(want, typeThreads) {
		count, err := g.Threads(ctx, repo, n)
		if err != nil {
			// The REST answers and their ETags stay good: only the threads are unknown this
			// round. A failure that persists fails the whole read, so it shows in
			// list_watches and backs off instead of going silent.
			cur.ThreadFails++
			unserved = !PokedSince(ctx).IsZero()
			if cur.ThreadFails >= ghThreadFailLimit {
				var st interface{ HTTPStatus() int }
				if errors.As(err, &st) && st.HTTPStatus() >= 500 {
					return nil, raw, Hint{}, fmt.Errorf("unresolved review threads could not be read %d times; latest error: %s: %w", cur.ThreadFails, ghAnswered(st.HTTPStatus()), err)
				}
				return nil, raw, Hint{}, fmt.Errorf("unresolved review threads could not be read %d times: %w", cur.ThreadFails, err)
			}
			if cur.ThreadFails == 1 {
				log.Printf("watch: unresolved threads of %s: %v", ref, err)
			}
			goto done
		}
		cur.ThreadFails = 0
		g.charge()
		switch {
		case count == 0 && cur.ThreadHigh > 0:
			cur.ThreadEpisode++
			cur.ThreadHigh = 0
		case count > cur.ThreadHigh:
			cur.ThreadHigh = count
		}
		if count > 0 {
			threads := ev(typeThreads, fmt.Sprintf("%d.%d", cur.ThreadEpisode, cur.ThreadHigh),
				fmt.Sprintf("%s has %d unresolved review thread(s).", ref, count), nil)
			threads.Count = count
			events = append(events, threads)
		}
	} else {
		// Not read this round: a later run of failures starts counting from zero.
		cur.ThreadFails = 0
	}

done:
	out, _ := json.Marshal(cur)
	hint := Hint{After: ghOpenAfter, PokeUnserved: unserved, View: ghOpenView(pr, checks)}
	if pr.State != "open" {
		// Neither merged nor closed nor open (the answer had no state): there is no row to show.
		hint.View = nil
	}
	if busy {
		hint.After = ghBusyAfter
	}
	return events, out, hint, nil
}

// ghOpenView is the row's snapshot of an open PR. GitHub's mergeable is null while it computes
// the answer, which is unknown and never "mergeable"; a false that is not "dirty" (blocked by
// something other than a conflict) is not a conflict either.
func ghOpenView(pr ghPull, checks ViewChecks) *SubjectView {
	v := &SubjectView{Title: pr.Title, State: ViewOpen, Merge: MergeUnknown, Checks: checks, Head: pr.Head.SHA, MergeUnread: pr.MergeableMissing}
	if pr.Draft {
		v.State = ViewDraft
	}
	switch {
	case pr.Mergeable != nil && *pr.Mergeable:
		v.Merge = MergeMergeable
	case pr.Mergeable != nil && pr.MergeableState == "dirty":
		v.Merge = MergeConflict
	}
	return v
}

// checksResult is a finished CI's Event.Result.
func checksResult(failed bool) string {
	if failed {
		return ChecksFailed
	}
	return ChecksPassed
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// failedConclusions is the conclusions the notification reading treats as failed, for the PR
// checks and the Actions source's run.failed alike. It is deliberately not cifold's (which also
// counts "stale"): widening it would fire events that never fired before.
var failedConclusions = map[string]bool{
	"failure": true, "timed_out": true, "cancelled": true, "action_required": true, "startup_failure": true,
}

// checkSummary keeps two readings of one fetch, on purpose. counts is the shared fold
// (internal/cifold) behind the row's numbers and state. pending and failed are the notification
// reading — an exact match on the lower-case values GitHub sends, as the events have always
// used — which decides busy, checksOK and which of pr.checks.completed / failing / failed fire.
// Widening the notification reading to cifold's (stale, expected, unknown or upper-case values)
// would add or suppress events, so only the counts moved.
type checkSummary struct {
	total  int
	counts cifold.Counts
	// seen is counts over the entries that were whole (a status, and a conclusion once completed;
	// a state for a commit status): what the row's view can tell as a lower bound when the answer
	// had a defective entry.
	seen        cifold.Counts
	pending     bool
	failed      []DataItem
	fingerprint string
}

// summarizeChecks combines check runs and commit statuses. What counts as pending or failed in
// the row is internal/cifold's, shared with the work-item panel and the rail. The panel's extra
// lookups (queued workflow runs, unreported required contexts) are not made here: a poll spends
// a rate budget the panel does not (ADR 0133 rule 6.2), so this can read lower than the panel
// only when such a run or context exists. The fingerprint covers every check's identity, state
// and completion time, so a re-run on the same commit is a new version. A commit status's time
// is the one stampStatuses keeps, not GitHub's latest.
func summarizeChecks(runs ghCheckRuns, st ghStatus) checkSummary {
	var cs checkSummary
	var parts []string
	for _, r := range runs.Runs {
		cs.total++
		cs.counts.Add(cifold.ClassifyRun(r.Status, r.Conclusion), 1)
		if r.Status != "" && (r.Status != "completed" || r.Conclusion != "") {
			cs.seen.Add(cifold.ClassifyRun(r.Status, r.Conclusion), 1)
		}
		if r.Status != "completed" {
			cs.pending = true
		} else if failedConclusions[r.Conclusion] {
			cs.failed = append(cs.failed, DataItem{Text: r.Name, URL: r.HTMLURL})
		}
		parts = append(parts, fmt.Sprintf("r%d|%s|%s|%s", r.ID, r.Status, r.Conclusion, r.CompletedAt))
	}
	for _, s := range st.Statuses {
		cs.total++
		cs.counts.Add(cifold.ClassifyStatus(s.State), 1)
		if s.State != "" {
			cs.seen.Add(cifold.ClassifyStatus(s.State), 1)
		}
		switch s.State {
		case "pending":
			cs.pending = true
		case "failure", "error":
			cs.failed = append(cs.failed, DataItem{Text: s.Context, URL: s.TargetURL})
		}
		parts = append(parts, fmt.Sprintf("s%s|%s|%s", s.Context, s.State, s.UpdatedAt))
	}
	sort.Strings(parts)
	h := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	cs.fingerprint = hex.EncodeToString(h[:6])
	return cs
}

// view is the summary as a watch row shows it. A head with no check at all has no state: it must
// not read as passed. Numbers and state come from the shared counts; a head that is failing and
// still running stays "running" (the row says it is failing so far).
//
// defect says an entry of the answer was not whole: the numbers then count only the whole entries
// (a lower bound), and the view is Unverified.
func (cs checkSummary) view(unread int, defect bool) ViewChecks {
	c := cs.counts
	if defect {
		c = cs.seen
	}
	v := ViewChecks{Total: c.Total + unread, Pending: c.Pending, Failed: c.Failed, Partial: unread > 0, Unverified: defect}
	if unread > 0 || defect {
		v.Observed = c.Total
	}
	switch {
	case c.Pending > 0:
		v.State = ChecksRunning
	case c.Failed > 0:
		v.State = ChecksFailed
	case unread > 0:
		v.State = ChecksPartial
	case c.Total > 0:
		v.State = ChecksPassed
	}
	return v
}

// changesRequested is the newest review id among reviewers whose latest decisive review asks for
// changes, and their logins. A comment-only review does not undo a request.
func changesRequested(reviews []ghReview) (int64, []string) {
	latest := map[string]ghReview{}
	for _, r := range reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			if p, ok := latest[r.User.Login]; !ok || r.ID > p.ID {
				latest[r.User.Login] = r
			}
		}
	}
	var id int64
	var who []string
	for login, r := range latest {
		if r.State != "CHANGES_REQUESTED" {
			continue
		}
		who = append(who, login)
		id = max(id, r.ID)
	}
	sort.Strings(who)
	return id, who
}

// GitHubStatusHint names the status watch that waits for GitHub to recover. It goes with every
// report of a GitHub 5xx, here and from the gh wrapper (internal/ghrun).
var GitHubStatusHint = StatusHint("github")

// ghAnswered words an answer GitHub gave that a read cannot use. The hint of a 5xx comes before
// any path so that the Console's bounded error text cuts the path, not the hint.
func ghAnswered(status int) string {
	return fmt.Sprintf("GitHub answered %d%s", status, outageHint("github", status))
}

// cached GETs path with the stored ETag and refreshes c on a 200; a 304 keeps it.
func cachedDecode[T any](g *GitHub, ctx context.Context, path string, c *ghCached[T]) error {
	etag := ""
	if c.Key == path {
		etag = c.ETag
	}
	var v T
	status, newTag, err := g.get(ctx, path, etag, &v)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
		c.Key, c.ETag, c.Val = path, newTag, v
		return nil
	case http.StatusNotFound:
		return errors.New("GitHub answered 404: the pull request is gone or no longer readable with your connection")
	default:
		return fmt.Errorf("%s for %s", ghAnswered(status), path)
	}
}

func (g *GitHub) cached(ctx context.Context, path string, c any) error {
	switch c := c.(type) {
	case *ghCached[ghPull]:
		return cachedDecode(g, ctx, path, c)
	case *ghCached[ghCheckRuns]:
		return cachedDecode(g, ctx, path, c)
	case *ghCached[ghStatus]:
		return cachedDecode(g, ctx, path, c)
	case *ghCached[[]ghReview]:
		return cachedDecode(g, ctx, path, c)
	}
	return fmt.Errorf("watch: no decoder for %T", c)
}

func (g *GitHub) getJSON(ctx context.Context, path, etag string, v any) (int, error) {
	status, _, err := g.get(ctx, path, etag, v)
	return status, err
}

// getHdr performs one GET, renewing the token once on a 401, and decodes a 200 into v. It
// enforces the source's share of the hourly limit and turns GitHub's rate-limit answers into
// ErrRateLimited.
func (g *GitHub) getHdr(ctx context.Context, path, etag string, v any) (int, string, http.Header, error) {
	if until, ok := g.overBudget(); ok {
		return 0, "", nil, &ErrRateLimited{Until: until}
	}
	tok, err := g.Token()
	if err != nil {
		return 0, "", nil, err
	}
	if tok == "" {
		return 0, "", nil, &ErrRefused{"GitHub is not connected (Settings > Connections)"}
	}
	resp, err := g.do(ctx, path, etag, tok)
	if err == nil && resp.StatusCode == http.StatusUnauthorized && g.Renew != nil {
		resp.Body.Close()
		fresh, rerr := g.Renew(tok)
		switch {
		case rerr != nil:
			return 0, "", nil, fmt.Errorf("GitHub rejected the connection's token and renewing it failed: %w", rerr)
		case fresh == "" || fresh == tok:
			return 0, "", nil, errRejected
		}
		resp, err = g.do(ctx, path, etag, fresh)
	}
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	g.account(resp)
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return resp.StatusCode, etag, resp.Header, nil
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		if until, ok := rateLimitUntil(resp, g.clock()); ok {
			return 0, "", nil, &ErrRateLimited{Until: until}
		}
		// A secondary limit can come without a wait header; a 429 always is a limit, and a 403
		// is one when its body says so. Taken for a refusal, it would end a watch as gone.
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(string(b)), "rate limit") {
			return 0, "", nil, &ErrRateLimited{Until: g.clock().Add(ghLimitWait)}
		}
		return resp.StatusCode, "", resp.Header, nil
	case resp.StatusCode == http.StatusUnauthorized:
		return 0, "", nil, errRejected
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, "", resp.Header, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v); err != nil {
		return 0, "", nil, fmt.Errorf("GitHub answer for %s could not be read: %w", path, err)
	}
	return resp.StatusCode, resp.Header.Get("ETag"), resp.Header, nil
}

func (g *GitHub) get(ctx context.Context, path, etag string, v any) (int, string, error) {
	status, tag, _, err := g.getHdr(ctx, path, etag, v)
	return status, tag, err
}

// errRejected is a refusal: only the member can fix it, by reconnecting.
var errRejected = &ErrRefused{"GitHub rejected the connection's token; reconnect GitHub in Settings > Connections"}

// ghMaxPages bounds how far a list is followed: 1,000 checks or reviews on one PR.
const ghMaxPages = 10

// allChecks completes the first pages of check runs and statuses with the pages after them,
// each read conditionally with its own ETag, so a PR is never judged on its first hundred
// checks and an unchanged page stays free.
func (g *GitHub) allChecks(ctx context.Context, repo, head string, cur *ghCursor) (ghCheckRuns, ghStatus, error) {
	runs := ghCheckRuns{Total: cur.Runs.Val.Total, Runs: append([]ghCheckRun(nil), cur.Runs.Val.Runs...), Defect: cur.Runs.Val.Defect}
	runPages := map[string]ghCached[ghCheckRuns]{}
	for page := 2; len(runs.Runs) < runs.Total && page <= ghMaxPages; page++ {
		path := fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100&page=%d", repo, head, page)
		c := cur.RunPages[path]
		if err := cachedDecode(g, ctx, path, &c); err != nil {
			return ghCheckRuns{}, ghStatus{}, err
		}
		runPages[path] = c
		if len(c.Val.Runs) == 0 {
			break
		}
		runs.Runs = append(runs.Runs, c.Val.Runs...)
		runs.Defect = runs.Defect || c.Val.Defect
	}
	st := ghStatus{Total: cur.Status.Val.Total, Statuses: append([]ghStatusItem(nil), cur.Status.Val.Statuses...), Defect: cur.Status.Val.Defect}
	statusPages := map[string]ghCached[ghStatus]{}
	for page := 2; len(st.Statuses) < st.Total && page <= ghMaxPages; page++ {
		path := fmt.Sprintf("/repos/%s/commits/%s/status?per_page=100&page=%d", repo, head, page)
		c := cur.StatusPages[path]
		if err := cachedDecode(g, ctx, path, &c); err != nil {
			return ghCheckRuns{}, ghStatus{}, err
		}
		statusPages[path] = c
		if len(c.Val.Statuses) == 0 {
			break
		}
		st.Statuses = append(st.Statuses, c.Val.Statuses...)
		st.Defect = st.Defect || c.Val.Defect
	}
	cur.RunPages, cur.StatusPages = runPages, statusPages
	return runs, st, nil
}

// allReviews follows the reviews list past its first page (it has no total, so a full page
// means there may be more).
func (g *GitHub) allReviews(ctx context.Context, repo string, n int, cur *ghCursor) ([]ghReview, error) {
	out := append([]ghReview(nil), cur.Reviews.Val...)
	pages := map[string]ghCached[[]ghReview]{}
	last := len(out)
	for page := 2; last == 100 && page <= ghMaxPages; page++ {
		path := fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100&page=%d", repo, n, page)
		c := cur.ReviewPages[path]
		if err := cachedDecode(g, ctx, path, &c); err != nil {
			return nil, err
		}
		pages[path] = c
		out = append(out, c.Val...)
		last = len(c.Val)
	}
	cur.ReviewPages = pages
	return out, nil
}

func (g *GitHub) do(ctx context.Context, path, etag, tok string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.API, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	client := g.Client
	if client == nil {
		client = redirectpolicy.Client(0)
	}
	return client.Do(req)
}

func (g *GitHub) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// account counts a request that GitHub counts (anything but a 304) against this source's share,
// and learns the token's hourly limit from the answer.
func (g *GitHub) account(resp *http.Response) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	if now.Sub(g.windowStart) >= time.Hour {
		g.windowStart, g.spent = now, 0
	}
	if l, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Limit")); err == nil && l > 0 {
		g.limit = l
	}
	if resp.StatusCode != http.StatusNotModified {
		g.spent++
	}
}

// charge counts one request made outside get (the threads read) against the source's share.
func (g *GitHub) charge() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.clock().Sub(g.windowStart) >= time.Hour {
		g.windowStart, g.spent = g.clock(), 0
	}
	g.spent++
}

func (g *GitHub) overBudget() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	if now.Sub(g.windowStart) >= time.Hour {
		return time.Time{}, false
	}
	limit := g.limit
	if limit <= 0 {
		limit = 5000
	}
	if g.spent >= limit*ghBudgetShare/100 {
		return g.windowStart.Add(time.Hour), true
	}
	return time.Time{}, false
}

// rateLimitUntil reads GitHub's primary (X-RateLimit-Remaining 0 + Reset) and secondary
// (Retry-After) rate-limit answers.
func rateLimitUntil(resp *http.Response, now time.Time) (time.Time, bool) {
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
		return now.Add(time.Duration(s) * time.Second), true
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if r, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return time.Unix(r, 0), true
		}
	}
	return time.Time{}, false
}

func (p *ghPull) UnmarshalJSON(b []byte) error {
	type plain ghPull
	var a struct {
		plain
		MergeableRaw json.RawMessage `json:"mergeable"`
		Missing      bool            `json:"mergeable_missing"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*p = ghPull(a.plain)
	p.Mergeable, p.MergeableMissing = nil, a.Missing
	switch {
	case len(a.MergeableRaw) == 0:
		p.MergeableMissing = true
	case string(a.MergeableRaw) == "null":
	default:
		var v bool
		if json.Unmarshal(a.MergeableRaw, &v) != nil {
			p.MergeableMissing = true
		} else {
			p.Mergeable = &v
		}
	}
	return nil
}
