package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

// Bitbucket reads pull requests through the session list's Bitbucket PR cache. Bitbucket
// Cloud allows 1,000 requests an hour per account and the list already spends most of them, so
// this source asks no faster than the list would (an open PR is re-read after the cache's own
// interval) and shares its answers with the list's rows (ADR 0133 rule 6.2).
type Bitbucket struct {
	// Read answers one PR: from the cache when fresh, otherwise by asking Bitbucket and waiting.
	// A nil PR with no error means the PR does not exist or the connection cannot see it.
	Read func(ctx context.Context, repo string, number int) (*branchpr.PR, error)
}

// bitbucketTypes are the types this source can produce. Bitbucket's pull requests carry no
// resolved state for comment threads, and reading every comment page of every watched PR does
// not fit the hourly budget, so pr.review.threads_unresolved is refused (ADR 0133 §3).
var bitbucketTypes = []string{
	"pr.checks.completed", "pr.checks.failing", "pr.checks.failed",
	"pr.conflict", "pr.mergeable", "pr.ready",
	"pr.merged", "pr.closed",
	"pr.review.changes_requested",
}

// Poll intervals: a cheap cache read each minute; the cache decides when Bitbucket is asked.
const (
	bbOpenAfter    = time.Minute
	bbSettledAfter = 30 * time.Minute
)

func (b *Bitbucket) Kind() string    { return "bitbucket" }
func (b *Bitbucket) Types() []string { return append([]string(nil), bitbucketTypes...) }

var (
	bbRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	bbRefRE  = regexp.MustCompile(`^(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#|#)?([1-9][0-9]{0,9})$`)
	bbURLRE  = regexp.MustCompile(`^https://bitbucket\.org/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull-requests/([1-9][0-9]{0,9})(?:[/?#].*)?$`)
)

// ParseBitbucketRef turns "workspace/repo#12", "#12" / "12" (with defaultRepo) or a pull request
// URL into the repository and number.
func ParseBitbucketRef(ref, defaultRepo string) (repo string, number int, ok bool) {
	ref = strings.TrimSpace(ref)
	if m := bbURLRE.FindStringSubmatch(ref); m != nil {
		repo, number = m[1], atoi(m[2])
	} else if m := bbRefRE.FindStringSubmatch(ref); m != nil {
		repo, number = m[1], atoi(m[2])
		if repo == "" {
			repo = defaultRepo
		}
	} else {
		return "", 0, false
	}
	if !validBBRepo(repo) || number <= 0 {
		return "", 0, false
	}
	// Lower-cased so one PR is one subject; branchpr lower-cases the keys it shares with the list.
	return strings.ToLower(repo), number, true
}

func validBBRepo(repo string) bool {
	if !bbRepoRE.MatchString(repo) {
		return false
	}
	ws, slug, _ := strings.Cut(repo, "/")
	return ws != "." && ws != ".." && slug != "." && slug != ".."
}

func bbSubject(repo string, n int) SubjectID {
	return SubjectID(fmt.Sprintf("bitbucket:%s#%d", repo, n))
}

func parseBBSubject(id SubjectID) (string, int, bool) {
	rest, ok := strings.CutPrefix(string(id), "bitbucket:")
	if !ok {
		return "", 0, false
	}
	repo, num, ok := strings.Cut(rest, "#")
	if !ok || !validBBRepo(repo) {
		return "", 0, false
	}
	n := atoi(num)
	return repo, n, n > 0
}

// errBBNotConnected is a refusal: only the member can connect Bitbucket.
var errBBNotConnected = &ErrRefused{"Bitbucket is not connected (Settings > Connections)"}

func (b *Bitbucket) read(ctx context.Context, repo string, n int) (*branchpr.PR, error) {
	pr, err := b.Read(ctx, repo, n)
	if branchpr.ErrNotConnected(err) {
		return nil, errBBNotConnected
	}
	var st interface{ HTTPStatus() int }
	if errors.As(err, &st) && is5xx(st.HTTPStatus()) {
		// First, so that the Console's bounded error text cuts the rest and not the hint.
		err = fmt.Errorf("Bitbucket answered %d%s: %w", st.HTTPStatus(), outageHint("bitbucket", st.HTTPStatus()), err)
	}
	return pr, err
}

func (b *Bitbucket) Resolve(ctx context.Context, ref, defaultRepo string) (Resolved, error) {
	repo, n, ok := ParseBitbucketRef(ref, defaultRepo)
	if !ok {
		if defaultRepo == "" && bbRefRE.MatchString(strings.TrimSpace(ref)) {
			return Resolved{}, &ErrRefused{"a bare #N needs a Bitbucket repository in this session's working copy; give workspace/repo#N"}
		}
		return Resolved{}, &ErrRefused{"give a pull request as workspace/repo#N, #N in this session's repository, or its https://bitbucket.org/… URL"}
	}
	pr, err := b.read(ctx, repo, n)
	if err != nil {
		return Resolved{}, err
	}
	if pr == nil {
		return Resolved{}, &ErrRefused{fmt.Sprintf("%s#%d is not a pull request your Bitbucket connection can read", repo, n)}
	}
	return Resolved{Subject: bbSubject(repo, n), URL: SafeURL(pr.URL)}, nil
}

// bbCursor keeps what a version needs across reads: Bitbucket gives no id for a change request
// or a conflict, so each counts the times its condition came back.
type bbCursor struct {
	CREpisode       int  `json:"cr_episode,omitempty"`
	CRWas           bool `json:"cr_was,omitempty"`
	ConflictEpisode int  `json:"conflict_episode,omitempty"`
	ConflictWas     bool `json:"conflict_was,omitempty"`
	CloseEpisode    int  `json:"close_episode,omitempty"`
	ClosedWas       bool `json:"closed_was,omitempty"`
	// ViewHead, ViewChecks and ViewMerge are the CI and merge state the last view of an open PR
	// showed, for the head it showed them on: a read that could not refresh one keeps it.
	ViewHead   string     `json:"view_head,omitempty"`
	ViewChecks ViewChecks `json:"view_checks,omitempty"`
	ViewMerge  string     `json:"view_merge,omitempty"`
}

// MaxSubscriptions bounds the live Bitbucket watches of a workspace: a watched open PR the list
// does not show costs about 50 requests an hour of the account's 1,000, which the list already
// spends most of.
func (Bitbucket) MaxSubscriptions() int { return bbMaxSubscriptions }

const bbMaxSubscriptions = 10

// Only conditions that end a watch: a connection that lost access answers a held-off or failed
// read, which stays a plain error (unlike GitHub, which also maps a permanent 403 to gone).
const goneBBPull = "the pull request was deleted, its repository is gone, or there is no such pull request"

func (b *Bitbucket) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, _ []string) ([]Event, json.RawMessage, Hint, error) {
	repo, n, ok := parseBBSubject(subject)
	if !ok {
		return nil, raw, Hint{}, fmt.Errorf("not a bitbucket subject: %s", subject)
	}
	pr, err := b.read(ctx, repo, n)
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if pr == nil {
		// A definite "no such PR" (404 on the repository or PR, or no PR with that number): the
		// engine ends the watch after goneConfirm reads. A failed or held read is an error
		// above, never nil, so it never ends a watch.
		return nil, raw, Hint{}, &ErrGone{goneBBPull}
	}
	events, out, hint := cachedPRPoll("bitbucket", subject, "PR", fmt.Sprintf("%s#%d", repo, n), "was declined or superseded", raw, pr)
	return events, out, hint, nil
}

// cachedPRPoll turns one answer from a PR cache the session rows share (Bitbucket, GitLab,
// Gitea / Forgejo) into the source's events, its cursor and the poll hint. These caches answer
// with branchpr.PR and carry no id for a change request or a conflict, so the cursor counts the
// times each condition came back. closed completes "<ref> …" for a PR closed without a merge.
func cachedPRPoll(source string, subject SubjectID, noun, num, closed string, raw json.RawMessage, pr *branchpr.PR) ([]Event, json.RawMessage, Hint) {
	var cur bbCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	at := time.Now().UTC()
	ev := func(typ, version, summary string, data []DataItem) Event {
		return Event{Source: source, Subject: subject, Type: typ, Version: version, Summary: summary, Data: data, At: at, Ref: num}
	}
	ref := noun + " " + num
	isClosed := pr.State == "closed"
	if isClosed && !cur.ClosedWas {
		cur.CloseEpisode++ // declined, reopened and declined again is a second close
	}
	cur.ClosedWas = isClosed
	if pr.State != "open" {
		// A close ends the conflict: a PR reopened still in conflict is a new episode, even when
		// the conflict was held through an unknown read just before the close.
		cur.ConflictWas = false
	}
	switch pr.State {
	case "merged":
		out, _ := json.Marshal(cur)
		return []Event{ev("pr.merged", "merged", ref+" was merged.", nil)}, out,
			Hint{After: bbSettledAfter, Settled: true, View: &SubjectView{Title: pr.Title, State: ViewMerged, ReadAt: pr.ObservedAt}}
	case "closed":
		out, _ := json.Marshal(cur)
		return []Event{ev("pr.closed", fmt.Sprintf("closed:%d", cur.CloseEpisode), ref+" "+closed+".", nil)}, out,
			Hint{After: bbSettledAfter, Settled: true, View: &SubjectView{Title: pr.Title, State: ViewClosed, ReadAt: pr.ObservedAt}}
	}

	var events []Event
	head := pr.Head
	checksDone := !pr.ChecksPending && (pr.Checks == "success" || pr.Checks == "failure")
	if pr.ChecksPending && pr.Checks == "failure" && len(pr.FailingChecks) > 0 && head != "" {
		var data []DataItem
		for _, c := range pr.FailingChecks {
			data = append(data, DataItem{Text: c.Name, URL: c.URL})
		}
		events = append(events, ev(typeChecksFailing, head,
			fmt.Sprintf("Checks on %s are failing on %s (%d failed so far), others still run.", ref, short(head), len(pr.FailingChecks)), data))
	}
	if checksDone && head != "" {
		version := head + ":" + pr.ChecksDigest
		var data []DataItem
		for _, c := range pr.FailingChecks {
			data = append(data, DataItem{Text: c.Name, URL: c.URL})
		}
		result := "passed"
		if pr.Checks == "failure" {
			result = fmt.Sprintf("failed (%d failing)", len(pr.FailingChecks))
		}
		sum := fmt.Sprintf("Checks on %s finished on %s: %s.", ref, short(head), result)
		completed := ev("pr.checks.completed", version, sum, data)
		completed.Failed = pr.Checks == "failure"
		completed.Result = checksResult(completed.Failed)
		events = append(events, completed)
		if pr.Checks == "failure" {
			events = append(events, ev("pr.checks.failed", version, sum, data))
		}
	}

	conflict := pr.Mergeable == "CONFLICTING"
	if pr.Mergeable == "UNKNOWN" {
		// A failed conflict read is no observation, so the last state holds. Ending the episode
		// here would start a new one on the next answering read and repeat the notice.
		conflict = cur.ConflictWas
	}
	if conflict && !cur.ConflictWas {
		cur.ConflictEpisode++
	}
	cur.ConflictWas = conflict
	// The cached PR does not say where the destination stood, so mergeable and ready carry the
	// conflict episode: mergeable again after a conflict on the same head is news again.
	pair := fmt.Sprintf("%s:%d", head, cur.ConflictEpisode)
	if head != "" {
		switch pr.Mergeable {
		case "CONFLICTING":
			events = append(events, ev("pr.conflict", pair, ref+" has a merge conflict with its destination.", nil))
		case "MERGEABLE":
			events = append(events, ev("pr.mergeable", pair, ref+" can be merged into its destination.", nil))
		}
		if pr.Ready() {
			events = append(events, ev("pr.ready", pair, ref+" is ready to merge: checks passed, no conflict, approved, no changes requested.", nil))
		}
	}

	// Reviews that could not be read this time say nothing: the episode stands, so the next read
	// that sees a request is not a new one, and no watch is told of a request not seen now.
	if !pr.ReviewUnread {
		if pr.ChangesRequested && !cur.CRWas {
			cur.CREpisode++
		}
		cur.CRWas = pr.ChangesRequested
		if pr.ChangesRequested {
			events = append(events, ev("pr.review.changes_requested", fmt.Sprintf("%d", cur.CREpisode), fmt.Sprintf("Changes were requested on %s.", ref), nil))
		}
	}
	view := bbOpenView(pr, &cur)
	out, _ := json.Marshal(cur)
	return events, out, Hint{After: bbOpenAfter, View: view}
}

// bbOpenView is the row's snapshot of an open PR, and records in cur what it showed. Bitbucket's
// UNKNOWN mergeability and a status list that could not be read are failed reads, not answers:
// they keep what the last view showed for the same head and say the view is stale. The count of
// checks is known only when every page of statuses was read; otherwise just the failures seen.
func bbOpenView(pr *branchpr.PR, cur *bbCursor) *SubjectView {
	v := &SubjectView{Title: pr.Title, State: ViewOpen, Merge: MergeUnknown, ReadAt: pr.ObservedAt}
	if pr.Draft {
		v.State = ViewDraft
	}
	switch pr.Mergeable {
	case "MERGEABLE":
		v.Merge = MergeMergeable
	case "CONFLICTING":
		v.Merge = MergeConflict
	}
	n := pr.ChecksCount
	v.Checks.Failed = max(n.Failed, len(pr.FailingChecks))
	v.Checks.Pending = n.Pending
	if n.Complete {
		v.Checks.Total = n.Total
	} else {
		v.Checks.Partial = pr.Checks != "" // a page of statuses was left unread
	}
	switch {
	case v.Checks.Partial:
		// What was observed: running only when a build was seen running, failed only when one
		// was seen failed.
		switch {
		case n.Pending > 0:
			v.Checks.State = ChecksRunning
		case v.Checks.Failed > 0:
			v.Checks.State = ChecksFailed
		default:
			v.Checks.State = ChecksPartial
		}
	case pr.ChecksPending:
		v.Checks.State = ChecksRunning
	case pr.Checks == "failure":
		v.Checks.State = ChecksFailed
	case pr.Checks == "success":
		v.Checks.State = ChecksPassed
	}
	same := pr.Head != "" && cur.ViewHead == pr.Head
	if n.ReadFailed {
		v.Stale = true
		v.Checks = ViewChecks{}
		if same {
			v.Checks = cur.ViewChecks
		}
	}
	if pr.Mergeable == "UNKNOWN" {
		v.Stale = true
		if same {
			v.Merge = cur.ViewMerge
		}
	}
	cur.ViewHead, cur.ViewChecks, cur.ViewMerge = pr.Head, v.Checks, v.Merge
	return v
}
