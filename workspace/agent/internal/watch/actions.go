package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The GitHub Actions source of ADR 0133 §9 ("CI on its own"): a workflow run that is not tied
// to a pull request. It is its own source, github_actions, so a pull request reference stays
// what it always was, and the event types of each source are checked by the engine as for any
// other source (a run cannot be asked for pr.merged). It reads through the GitHub source, so the
// token, the conditional requests and the 10% share of the hourly limit are the same ones.
//
// Two subjects:
//
//	run       github:o/r/actions/runs/<id>[/attempts/<n>]
//	workflow  github:o/r/actions/workflows/<file>/after/<floor id>-<floor unix>[/branch/<b>]
//
// A workflow watch is for the NEXT run, so its subject carries the floor that separates old
// runs from new ones. The floor is taken from GitHub's own answer when the watch is made (the
// highest run id and the newest creation time it listed, or its Date header when the workflow
// has no run yet), never from this host's clock: a skewed local clock cannot make an old run
// look new. Run ids only grow, so id > floor is the rule; the creation time is a second guard.
// The floor sits runGraceWindow (10 minutes) before GitHub's clock when the workflow has runs, so
// a run that started just before the watch was made still counts (see graceFloorOf).
// A floor in the subject also means watches made while the workflow is quiet share one read.

// Event types of the CI run sources (Actions and Bitbucket Pipelines), shared across providers
// (ADR 0133 §3). The Actions source used to name them github.workflow_run.*; that spelling is an
// alias that the engine rewrites to the shared one (see TypeAliases), never a second event.
const (
	EventRunCompleted = "ci.run.completed"
	EventRunFailed    = "ci.run.failed"
)

// legacyRunPrefix is the old provider-prefixed family, kept as an accepted spelling.
const legacyRunPrefix = "github.workflow_run"

// ActionsKind is the Actions source's name.
const ActionsKind = "github_actions"

const (
	actionsBusyAfter   = 15 * time.Second // a run is in progress
	actionsQueuedAfter = 30 * time.Second // queued, waiting for approval or a runner
	actionsIdleAfter   = 2 * time.Minute  // a workflow with no run in flight; a 304 is free
	// actionsFreshWindow is how long after a run completed it is still read at actionsFreshAfter:
	// "I re-ran it right after it finished" is the common case, and a re-run moves updated_at.
	actionsFreshWindow = 10 * time.Minute
	actionsFreshAfter  = time.Minute
	// actionsListSize is how many runs one page of a workflow's list holds: those created after
	// the floor, newest first.
	actionsListSize = 20
	// actionsMaxPages bounds how far the list is followed (100 runs). Past it the newest runs
	// are still read; only the oldest of a burst larger than that wait for a later read.
	actionsMaxPages = 5
)

// GitHubActions watches workflow runs.
type GitHubActions struct {
	GH *GitHub
}

// NewGitHubActions returns the Actions source over gh.
func NewGitHubActions(gh *GitHub) *GitHubActions { return &GitHubActions{GH: gh} }

func (a *GitHubActions) Kind() string    { return ActionsKind }
func (a *GitHubActions) Types() []string { return []string{EventRunCompleted, EventRunFailed} }

// TypeAliases keeps subscriptions that name github.workflow_run.* working: they are rewritten to
// ci.run.* when made and when stored state is loaded, with their told versions.
func (a *GitHubActions) TypeAliases() map[string]string {
	return map[string]string{legacyRunPrefix: "ci.run"}
}

const (
	actRepo = `[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+`
	actFile = `[A-Za-z0-9_.-]+\.ya?ml`
)

var (
	actRunURLRE = regexp.MustCompile(`^https://github\.com/(` + actRepo + `)/actions/runs/([1-9][0-9]{0,17})(?:/attempts/([1-9][0-9]{0,3}))?(?:[/?#].*)?$`)
	actWfURLRE  = regexp.MustCompile(`^https://github\.com/(` + actRepo + `)/actions/workflows/(` + actFile + `)(?:[?#].*)?$`)
	actRunRE    = regexp.MustCompile(`^(?:(` + actRepo + `):)?run/([1-9][0-9]{0,17})(?:/attempts/([1-9][0-9]{0,3}))?$`)
	actWfRE     = regexp.MustCompile(`^(?:(` + actRepo + `):)?(` + actFile + `)(?:@([A-Za-z0-9._/-]{1,100}))?$`)

	actRunSubjectRE = regexp.MustCompile(`^github:(` + actRepo + `)/actions/runs/([1-9][0-9]{0,17})(?:/attempts/([1-9][0-9]{0,3}))?$`)
	actWfSubjectRE  = regexp.MustCompile(`^github:(` + actRepo + `)/actions/workflows/(` + actFile + `)/after/([0-9]{1,18})-([0-9]{1,12})(?:/branch/([A-Za-z0-9._/-]{1,100}))?$`)
)

// actionsRef is a parsed reference: a run (runID set) or a workflow (file set).
type actionsRef struct {
	repo    string
	runID   int64
	attempt int
	file    string
	branch  string
}

// LooksLikeActionsRef reports whether ref is in one of the Actions forms, so the watch handler
// can send it to this source when the caller left the source at its github default. A pull
// request reference never matches: those are owner/repo#N, #N, N and /pull/ URLs.
func LooksLikeActionsRef(ref string) bool {
	_, ok := matchActionsRef(strings.TrimSpace(ref), "x/x")
	return ok
}

func matchActionsRef(ref, defaultRepo string) (actionsRef, bool) {
	if m := actRunURLRE.FindStringSubmatch(ref); m != nil {
		return actionsRef{repo: m[1], runID: atoi64(m[2]), attempt: atoi(m[3])}, true
	}
	if m := actWfURLRE.FindStringSubmatch(ref); m != nil {
		return actionsRef{repo: m[1], file: m[2]}, true
	}
	if m := actRunRE.FindStringSubmatch(ref); m != nil {
		return actionsRef{repo: orDefault(m[1], defaultRepo), runID: atoi64(m[2]), attempt: atoi(m[3])}, true
	}
	if m := actWfRE.FindStringSubmatch(ref); m != nil {
		return actionsRef{repo: orDefault(m[1], defaultRepo), file: m[2], branch: m[3]}, true
	}
	return actionsRef{}, false
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func atoi64(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

const actionsRefHelp = "give a workflow run as its https://github.com/o/r/actions/runs/<id> URL (or o/r:run/<id>, optionally /attempts/<n>), " +
	"or the next run of a workflow as o/r:<file>.yml, optionally with a branch as o/r:<file>.yml@<branch>"

func parseActionsRef(ref, defaultRepo string) (actionsRef, error) {
	r, ok := matchActionsRef(strings.TrimSpace(ref), defaultRepo)
	if !ok {
		return actionsRef{}, &ErrRefused{actionsRefHelp}
	}
	if r.repo == "" {
		return actionsRef{}, &ErrRefused{"this form needs a GitHub repository in this session's working copy; give o/r:" + orDefault(r.file, "run/<id>")}
	}
	if !validRepo(r.repo) {
		return actionsRef{}, &ErrRefused{actionsRefHelp}
	}
	r.repo = strings.ToLower(r.repo) // one spelling, one subject
	if r.branch != "" && !validBranch(r.branch) {
		return actionsRef{}, &ErrRefused{"that branch name is not accepted; use letters, digits and . _ - / only"}
	}
	return r, nil
}

// validBranch keeps a branch to the header token set, which the subject is written in.
func validBranch(b string) bool {
	return b != "" && !strings.Contains(b, "..") && !strings.HasPrefix(b, "/") && !strings.HasSuffix(b, "/") &&
		!strings.Contains(b, "//") && !strings.HasPrefix(b, "-")
}

func runSubject(repo string, id int64, attempt int) SubjectID {
	s := fmt.Sprintf("github:%s/actions/runs/%d", repo, id)
	if attempt > 0 {
		s += fmt.Sprintf("/attempts/%d", attempt)
	}
	return SubjectID(s)
}

func workflowSubject(repo, file, branch string, floorID, floorUnix int64) SubjectID {
	s := fmt.Sprintf("github:%s/actions/workflows/%s/after/%d-%d", repo, file, floorID, floorUnix)
	if branch != "" {
		s += "/branch/" + branch
	}
	return SubjectID(s)
}

// ActionsPokeKey is the form of an Actions subject that is registered with the Control Plane and
// that a webhook can name (ADR 0133 §4). A run subject is its own key. A workflow subject loses
// its floor, which only this Agent knows, so every watch of that workflow (and branch) answers to
// one key. ok is false for a subject that is not an Actions one.
func ActionsPokeKey(subject SubjectID) (key string, ok bool) {
	if m := actRunSubjectRE.FindStringSubmatch(string(subject)); m != nil {
		return string(subject), repoFitsWire(m[1])
	}
	if m := actWfSubjectRE.FindStringSubmatch(string(subject)); m != nil {
		if !repoFitsWire(m[1]) {
			return "", false
		}
		key = "github:" + m[1] + "/actions/workflows/" + m[2]
		if m[5] != "" {
			key += "/branch/" + m[5]
		}
		return key, true
	}
	return "", false
}

// ghRun is the part of a workflow run this source uses.
type ghRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	RunNumber  int    `json:"run_number"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HTMLURL    string `json:"html_url"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

type ghRunList struct {
	Total int     `json:"total_count"`
	Runs  []ghRun `json:"workflow_runs"`
}

type ghJobList struct {
	Jobs []struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
	} `json:"jobs"`
}

// actionsCursor is what one Poll keeps for the next: each read's ETag and last answer.
type actionsCursor struct {
	Run  ghCached[ghRun]     `json:"run"`
	List ghCached[ghRunList] `json:"list"`
	// ListPages are the pages after the first, by path with their own ETags, so a burst of runs
	// costs counted requests only while it changes.
	ListPages map[string]ghCached[ghRunList] `json:"list_pages,omitempty"`
	Jobs      ghCached[ghJobList]            `json:"jobs"`
}

func runPath(repo string, id int64, attempt int) string {
	if attempt > 0 {
		return fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d", repo, id, attempt)
	}
	return fmt.Sprintf("/repos/%s/actions/runs/%d", repo, id)
}

// workflowRunsPath lists a workflow's runs, newest first. With a floor it asks only for runs
// created at or after it, so a quiet workflow answers with a short (or empty) page.
func workflowRunsPath(repo, file, branch string, size int, floorUnix int64) string {
	p := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?per_page=%d", repo, file, size)
	if branch != "" {
		p += "&branch=" + url.QueryEscape(branch)
	}
	if floorUnix > 0 {
		p += "&created=" + url.QueryEscape(">="+time.Unix(floorUnix, 0).UTC().Format("2006-01-02T15:04:05Z"))
	}
	return p
}

func (a *GitHubActions) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	r, err := parseActionsRef(ref, defaultRepo)
	if err != nil {
		return Resolved{}, err
	}
	if r.runID != 0 {
		var run ghRun
		status, _, err := a.GH.get(ctx, runPath(r.repo, r.runID, r.attempt), "", &run)
		if err != nil {
			return Resolved{}, err
		}
		if (status == http.StatusNotFound || status == http.StatusForbidden) && r.attempt > 0 {
			ok, err := a.baseRunReadable(ctx, r.repo, r.runID)
			if err != nil {
				return Resolved{}, err
			}
			if ok {
				// The run exists but this attempt does not yet: wait for it.
				return Resolved{Subject: runSubject(r.repo, r.runID, r.attempt)}, nil
			}
		}
		switch {
		case status == http.StatusNotFound || status == http.StatusForbidden:
			return Resolved{}, &ErrRefused{fmt.Sprintf("%s run %d is not a workflow run your GitHub connection can read", r.repo, r.runID)}
		case status != http.StatusOK:
			return Resolved{}, errors.New(ghAnswered(status))
		}
		return Resolved{Subject: runSubject(r.repo, r.runID, r.attempt), URL: SafeURL(run.HTMLURL)}, nil
	}
	var list ghRunList
	status, _, hdr, err := a.GH.getHdr(ctx, workflowRunsPath(r.repo, r.file, r.branch, 5, 0), "", &list)
	switch {
	case err != nil:
		return Resolved{}, err
	case status == http.StatusNotFound || status == http.StatusForbidden:
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s is not a workflow file in a repository your GitHub connection can read", r.repo+"/"+r.file)}
	case status != http.StatusOK:
		return Resolved{}, errors.New(ghAnswered(status))
	}
	floorID, floorUnix := floorOf(list.Runs)
	if d, err := http.ParseTime(hdr.Get("Date")); err == nil && len(list.Runs) > 0 {
		floorID, floorUnix = graceFloorOf(d, len(list.Runs), func(i int) (int64, string) { return list.Runs[i].ID, list.Runs[i].CreatedAt })
	}
	if floorUnix == 0 && floorID == 0 {
		// No run yet: GitHub's own clock, from the answer, is the floor.
		if d, err := http.ParseTime(hdr.Get("Date")); err == nil {
			// To the minute, so watches made within a minute of each other on a workflow with no
			// run yet still share one subject. Earlier is the safe side: no run exists to be old.
			floorUnix = d.Unix() - d.Unix()%60
		}
	}
	subj := workflowSubject(r.repo, r.file, r.branch, floorID, floorUnix)
	if !TokenOK(string(subj)) {
		return Resolved{}, &ErrRefused{"that reference is too long"}
	}
	return Resolved{Subject: subj, URL: SafeURL("https://github.com/" + r.repo + "/actions/workflows/" + r.file)}, nil
}

// runGraceWindow is how long before a workflow watch was made a run may have started and still
// count as the next one. A run chained from the one the caller just waited for starts seconds
// before that run's notice arrives, so the watch is made after it; without the window that run
// is never seen. Anything older stays old news.
const runGraceWindow = 10 * time.Minute

// graceFloorOf is the floor of a watch made at GitHub's time now over n listed runs (at(i) gives
// run i's id and creation time): the highest id among runs created before the window opened, and
// the window's opening time to the minute so watches made within a minute share a subject. A run
// above that id and created inside the window counts, completed or not. When no listed run is
// older than the window the id floor is 0: every older run fails the time guard instead.
func graceFloorOf(now time.Time, n int, at func(i int) (id int64, created string)) (floorID, floorUnix int64) {
	open := now.Unix() - int64(runGraceWindow/time.Second)
	floorUnix = open - open%60
	for i := 0; i < n; i++ {
		id, created := at(i)
		if t, err := time.Parse(time.RFC3339, created); err == nil && t.Unix() < floorUnix {
			floorID = max(floorID, id)
		}
	}
	return floorID, floorUnix
}

// floorOf is the highest run id and the newest creation time (unix seconds) among runs.
func floorOf(runs []ghRun) (id, unix int64) {
	for _, r := range runs {
		id = max(id, r.ID)
		if t, err := time.Parse(time.RFC3339, r.CreatedAt); err == nil {
			unix = max(unix, t.Unix())
		}
	}
	return id, unix
}

// baseRunReadable is true when the run itself (any attempt) can be read. A read that did not
// answer (5xx included) is an error, not "unreadable": that would refuse or end the watch.
func (a *GitHubActions) baseRunReadable(ctx context.Context, repo string, id int64) (bool, error) {
	var run ghRun
	status, _, err := a.GH.get(ctx, runPath(repo, id, 0), "", &run)
	if err == nil && status >= 500 {
		err = errors.New(ghAnswered(status))
	}
	return err == nil && status == http.StatusOK, err
}

// actionsGet reads path with the cursor's ETag and keeps the answer on a 200. A subject that is
// gone or no longer readable is ErrGone, so the watch ends with a reason.
func actionsGet[T any](g *GitHub, ctx context.Context, path string, c *ghCached[T], gone string) error {
	etag := ""
	if c.Key == path {
		etag = c.ETag
	}
	var v T
	status, tag, hdr, err := g.getHdr(ctx, path, etag, &v)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNotModified:
		return nil
	case http.StatusOK:
		c.Key, c.ETag, c.Val = path, tag, v
		return nil
	case http.StatusForbidden:
		// A 403 that asks for SSO re-authorization is readable again once the member
		// re-authorizes the token, so it is a retried error, never "gone".
		if hdr.Get("X-GitHub-SSO") != "" {
			return fmt.Errorf("GitHub answered 403 for %s: the token needs SSO authorization", path)
		}
		return &ErrGone{gone}
	case http.StatusNotFound, http.StatusGone:
		return &ErrGone{gone}
	}
	return fmt.Errorf("%s for %s", ghAnswered(status), path)
}

func (a *GitHubActions) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, _ []string) ([]Event, json.RawMessage, Hint, error) {
	var cur actionsCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if m := actRunSubjectRE.FindStringSubmatch(string(subject)); m != nil {
		return a.pollRun(ctx, subject, m[1], atoi64(m[2]), atoi(m[3]), &cur, raw)
	}
	if m := actWfSubjectRE.FindStringSubmatch(string(subject)); m != nil {
		return a.pollWorkflow(ctx, subject, m[1], m[2], m[5], atoi64(m[3]), atoi64(m[4]), &cur, raw)
	}
	return nil, raw, Hint{}, fmt.Errorf("not a github_actions subject: %s", subject)
}

const goneWorkflow = "the workflow or its repository can no longer be read with your GitHub connection"

const goneRun = "the workflow run was deleted or can no longer be read with your GitHub connection"

func (a *GitHubActions) pollRun(ctx context.Context, subject SubjectID, repo string, id int64, attempt int, cur *actionsCursor, raw json.RawMessage) ([]Event, json.RawMessage, Hint, error) {
	if err := actionsGet(a.GH, ctx, runPath(repo, id, attempt), &cur.Run, goneRun); err != nil {
		var gone *ErrGone
		if attempt > 0 && errors.As(err, &gone) {
			ok, baseErr := a.baseRunReadable(ctx, repo, id)
			if baseErr != nil {
				return nil, raw, Hint{}, baseErr
			}
			if ok {
				// A pinned attempt that has not started yet is not a deleted run.
				return nil, raw, Hint{After: actionsQueuedAfter}, nil
			}
		}
		return nil, raw, Hint{}, err
	}
	run := cur.Run.Val
	label := fmt.Sprintf("Workflow run #%d (%s run %d)", run.RunNumber, repo, run.ID)
	evs, err := a.runEvents(ctx, subject, repo, label, run, cur)
	if err != nil {
		return nil, raw, Hint{}, err
	}
	out, _ := json.Marshal(cur)
	if run.Status == "completed" {
		// A re-run of the run (a new attempt) can still follow: read soon after the finish, rarely later.
		return evs, out, Hint{After: a.finishedAfter(run), Settled: true}, nil
	}
	return evs, out, Hint{After: runWait(run.Status)}, nil
}

// finishedAfter is the read interval for a completed run: actionsFreshAfter while it finished
// less than actionsFreshWindow ago, ghSettledAfter otherwise. An unreadable updated_at answers the
// slow interval, the cheap side. Reads of an unchanged run are 304s, which are not counted.
func (a *GitHubActions) finishedAfter(run ghRun) time.Duration {
	t, err := time.Parse(time.RFC3339, run.UpdatedAt)
	if err != nil {
		return ghSettledAfter
	}
	age := a.GH.clock().Sub(t)
	// Tolerate a clock a minute ahead; a larger skew would keep the short interval for far longer
	// than the window.
	if age > -actionsFreshAfter && age < actionsFreshWindow {
		return actionsFreshAfter
	}
	return ghSettledAfter
}

func (a *GitHubActions) pollWorkflow(ctx context.Context, subject SubjectID, repo, file, branch string, floorID, floorUnix int64, cur *actionsCursor, raw json.RawMessage) ([]Event, json.RawMessage, Hint, error) {
	path := workflowRunsPath(repo, file, branch, actionsListSize, floorUnix)
	if err := actionsGet(a.GH, ctx, path, &cur.List, goneWorkflow); err != nil {
		return nil, raw, Hint{}, err
	}
	runs, capped, err := a.morePages(ctx, repo, file, branch, floorUnix, cur)
	if err != nil {
		return nil, raw, Hint{}, err
	}
	var best *ghRun
	wait := time.Duration(0)
	for i := range runs {
		r := &runs[i]
		if !startedAfter(*r, floorID, floorUnix) {
			continue
		}
		if r.Status != "completed" {
			if w := runWait(r.Status); wait == 0 || w < wait {
				wait = w
			}
			continue
		}
		if best == nil || r.ID > best.ID {
			best = r
		}
	}
	var evs []Event
	if best != nil {
		label := fmt.Sprintf("Workflow %s run #%d (%s run %d)", file, best.RunNumber, repo, best.ID)
		if evs, err = a.runEvents(ctx, subject, repo, label, *best, cur); err != nil {
			return nil, raw, Hint{}, err
		}
	}
	out, _ := json.Marshal(cur)
	if wait == 0 || capped {
		// A list longer than the page cap costs the cap in counted requests per read; at the busy
		// pace a hot workflow would spend this source's share of the hourly limit in minutes.
		wait = max(wait, actionsIdleAfter)
	}
	return evs, out, Hint{After: wait}, nil
}

// morePages returns the first page's runs followed by those of the pages after it, while the
// list says there are more (total_count) and up to actionsMaxPages. Each page is read with its
// own ETag. Runs are deduplicated by id: a run that starts between two page reads pushes one run
// from a page to the next, and it must not be counted twice. A failure on a later page fails the
// whole read (the caller keeps the previous raw cursor, so nothing is persisted), so a run on a
// page that could not be read is never judged missing. capped reports that the loop stopped at
// actionsMaxPages with more still listed. The loop runs while the last page was full and the
// unique runs so far are fewer than total_count, so a list that shifted under the reads
// may cost extra pages, bounded by the cap.
func (a *GitHubActions) morePages(ctx context.Context, repo, file, branch string, floorUnix int64, cur *actionsCursor) (runs []ghRun, capped bool, err error) {
	runs = append([]ghRun(nil), cur.List.Val.Runs...)
	seen := make(map[int64]bool, len(runs))
	for _, r := range runs {
		seen[r.ID] = true
	}
	pages := map[string]ghCached[ghRunList]{}
	last := len(cur.List.Val.Runs)
	for page := 2; last == actionsListSize && len(runs) < cur.List.Val.Total && page <= actionsMaxPages; page++ {
		path := workflowRunsPath(repo, file, branch, actionsListSize, floorUnix) + "&page=" + strconv.Itoa(page)
		c := cur.ListPages[path]
		if err := actionsGet(a.GH, ctx, path, &c, goneWorkflow); err != nil {
			return nil, false, err
		}
		pages[path] = c
		last = len(c.Val.Runs)
		for _, r := range c.Val.Runs {
			if !seen[r.ID] {
				seen[r.ID] = true
				runs = append(runs, r)
			}
		}
	}
	cur.ListPages = pages
	return runs, last == actionsListSize && len(runs) < cur.List.Val.Total, nil
}

// startedAfter is the next-run rule: a run counts only when its id is above the floor (ids only
// grow) and it was created at or after the floor's creation time.
func startedAfter(r ghRun, floorID, floorUnix int64) bool {
	if r.ID <= floorID {
		return false
	}
	t, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		return false // cannot show it is new: never fire for a run that may be old
	}
	return t.Unix() >= floorUnix
}

func runWait(status string) time.Duration {
	if status == "in_progress" {
		return actionsBusyAfter
	}
	return actionsQueuedAfter
}

// conclusionHeld is the conclusion of a workflow run that waits for a maintainer's approval.
// failedConclusions keeps it for check runs, where action_required is a check asking for action.
const conclusionHeld = "action_required"

// conclusionWord keeps the summary to words this source knows; anything else GitHub might send
// is not written into it.
func conclusionWord(c string) string {
	switch c {
	case "success", "failure", "cancelled", "skipped", "timed_out", "neutral", "action_required", "startup_failure", "stale":
		return c
	}
	return "unknown"
}

// runEvents is the events a completed run holds: completed always, failed besides when the
// conclusion is a failure. A workflow held for a maintainer's approval (a fork's pull request, a
// first-time contributor's) completes as action_required with no job: nothing ran, so it is not
// a failure and a watch for failed runs stays quiet. The version is run id and attempt, so a
// re-run is news and the same attempt seen twice is not. The summary uses only numbers and words
// this source controls; the workflow's name and the failed jobs, which a repository writer
// chose, go into Data.
func (a *GitHubActions) runEvents(ctx context.Context, subject SubjectID, repo, label string, run ghRun, cur *actionsCursor) ([]Event, error) {
	if run.Status != "completed" {
		return nil, nil
	}
	attempt := max(run.RunAttempt, 1)
	version := fmt.Sprintf("%d:%d", run.ID, attempt)
	summary := fmt.Sprintf("%s attempt %d completed: %s.", label, attempt, conclusionWord(run.Conclusion))
	data := []DataItem{{Text: "Workflow: " + run.Name, URL: SafeURL(run.HTMLURL), Role: RoleRun, Name: strings.TrimSpace(fmt.Sprintf("%s #%d", run.Name, run.RunNumber))}}
	failed := failedConclusions[run.Conclusion] && run.Conclusion != conclusionHeld
	if failed {
		jobs := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=100", repo, run.ID, attempt)
		if err := actionsGet(a.GH, ctx, jobs, &cur.Jobs, goneRun); err != nil {
			return nil, err
		}
		for _, j := range cur.Jobs.Val.Jobs {
			if failedConclusions[j.Conclusion] {
				data = append(data, DataItem{Text: "Failed job: " + j.Name, URL: SafeURL(j.HTMLURL), Role: RoleJob, Name: j.Name})
			}
		}
	}
	at := a.GH.clock().UTC()
	mk := func(typ string) Event {
		return Event{Source: ActionsKind, Subject: subject, Type: typ, Version: version, Summary: summary, Data: data, At: at,
			Ref: repo, Result: conclusionWord(run.Conclusion)}
	}
	evs := []Event{mk(EventRunCompleted)}
	if failed {
		evs = append(evs, mk(EventRunFailed))
	}
	return evs, nil
}

// repoFitsWire reports whether repo (owner/name) is within what the Control Plane's registration
// accepts: each half at most 100 characters. A key it would refuse must not be registered, since
// one refused subject makes it reject the whole set.
func repoFitsWire(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && len(owner) <= 100 && len(name) <= 100
}

// IsActionsPokeKey reports whether s is the registered form of an Actions subject: a run
// subject, or a workflow without its floor. The Control Plane builds exactly these from a
// workflow_run delivery, so the shape is the one it accepts: lower-case repository, valid branch.
func IsActionsPokeKey(s string) bool {
	if m := actRunSubjectRE.FindStringSubmatch(s); m != nil {
		return m[1] == strings.ToLower(m[1]) && repoFitsWire(m[1])
	}
	m := actWfKeyRE.FindStringSubmatch(s)
	return m != nil && m[1] == strings.ToLower(m[1]) && repoFitsWire(m[1]) && (m[3] == "" || validBranch(m[3]))
}

var actWfKeyRE = regexp.MustCompile(`^github:(` + actRepo + `)/actions/workflows/(` + actFile + `)(?:/branch/([A-Za-z0-9._/-]{1,100}))?$`)
