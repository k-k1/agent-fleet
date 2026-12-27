package watch

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
)

// PRCursor is what PRConditions keeps about one PR between observations. Neither provider names
// a change request, a conflict or a rise in unresolved threads, so each is counted here and the
// count is the event's version (ADR 0133 §5).
type PRCursor struct {
	CREpisode int  `json:"cr_episode,omitempty"`
	CRWas     bool `json:"cr_was,omitempty"`
	// CRUnreadAt is when the reads began to say nothing of the reviews while a request stood (zero:
	// the last read told). A request not told yet holds its idle owner for crUnreadTTL from it.
	CRUnreadAt      time.Time `json:"cr_unread_at,omitempty"`
	ConflictEpisode int       `json:"conflict_episode,omitempty"`
	ConflictWas     bool      `json:"conflict_was,omitempty"`
	// ThreadRise counts the times the unresolved threads rose; Threads is the last count seen. A
	// fall is no news, a rise after one is: two threads, one resolved, a new one is news again.
	ThreadRise int `json:"thread_rise,omitempty"`
	Threads    int `json:"threads,omitempty"`
	// Closed is the state of the close in progress ("merged", "closed", "" while open) and
	// ClosedAt the close time first seen for it: the version of pr.merged / pr.closed. Bitbucket
	// has no close time and reports its last update instead, which a comment on a merged PR
	// moves; pinned here, one close is one event. The other providers' close time is a real one, so a
	// later one on the same state is a re-close the cursor never saw open (ClosedAgain). ClosedSeen
	// is the time that is compared with: GitLab writes a close before its time, so ClosedAt can stay
	// "" for a close whose time arrives later.
	// ChecksPending is whether the last observation of the open PR saw checks still running: a
	// CI notice is on its way then, which is what keeps an idle owner waiting (Engine.holdsOwner).
	// Head is the head commit that observation was about and ChecksAt when it last saw the
	// checks running; a silent cache leaves them as they were, and holdsOwner stops waiting on a
	// running state older than checksPendingTTL.
	ChecksPending bool   `json:"checks_pending,omitempty"`
	Head          string `json:"head,omitempty"`
	// HeadAt is when Head was first seen: the optimistic hold of a head with no check reported
	// lasts checksUnreportedGrace from it, so a repository without CI is let go.
	HeadAt   time.Time `json:"head_at,omitempty"`
	ChecksAt time.Time `json:"checks_at,omitempty"`
	// Failed is whether the last read of Head's checks saw them all finished with a failure, and
	// FailedData the checks it named: a read that fails afterwards (unreadChecks) takes nothing back.
	Failed     bool       `json:"failed,omitempty"`
	FailedData []DataItem `json:"failed_data,omitempty"`

	Closed     string `json:"closed,omitempty"`
	ClosedAt   string `json:"closed_at,omitempty"`
	ClosedSeen string `json:"closed_seen,omitempty"`
	// ClosedRead is when the read that first saw this close was sent: a close timed after it is
	// another one (ClosedSince). ClosedSpell is the reader's mark of the open state the close
	// followed (branchpr.PR.CloseSpell): two marks are two closes.
	ClosedRead  time.Time `json:"closed_read,omitempty"`
	ClosedSpell string    `json:"closed_spell,omitempty"`
}

// closeClockSlack is how far a forge's clock may run ahead of this one before a close it timed
// passes for one made after a read of ours.
const closeClockSlack = 5 * time.Minute

// ClosedSince reports whether closedAt is the time of a close made after the read sent at read,
// which therefore saw another one. A source without a real close time never says so.
func ClosedSince(source, closedAt string, read time.Time) bool {
	if !RealCloseTime(source) || read.IsZero() {
		return false
	}
	at, err := time.Parse(time.RFC3339, closedAt)
	return err == nil && at.After(read.Add(closeClockSlack))
}

// anotherClose reports whether pr's recorded close is not the one cur holds although the times do
// not show it: it followed another open state, or cur never saw a time and this one is later than
// the read cur took its close from. A close no record names (CloseSpell "") never says so: it can
// be the same one under another version.
func anotherClose(source string, cur PRCursor, pr *branchpr.PR) bool {
	if pr.CloseSpell == "" || pr.ClosedAt == cur.ClosedAt {
		return false
	}
	if cur.ClosedSpell != "" && cur.ClosedSpell != pr.CloseSpell {
		return true
	}
	return cur.ClosedSeen == "" && closeTime(cur.ClosedAt) == "" && ClosedSince(source, pr.ClosedAt, cur.ClosedRead)
}

// RealCloseTime reports whether the close time source gives a closed PR is the close itself.
// Bitbucket's stands for the PR's last update, which a comment on a closed PR moves. GitHub's,
// GitLab's and Gitea's do not move with a comment (Gitea measured on 28.4).
func RealCloseTime(source string) bool { return source != "bitbucket" }

// ClosedAgain reports whether closedAt is a later close than pinned, the one known for a PR that
// still reads closed: a PR reopened and closed again between two observations. A source without a
// real close time never says so (RealCloseTime). A read with no close time, or one older than what
// is pinned, changes nothing.
func ClosedAgain(source, pinned, closedAt string) bool {
	if !RealCloseTime(source) {
		return false
	}
	was, err := time.Parse(time.RFC3339, pinned)
	if err != nil {
		return false
	}
	now, err := time.Parse(time.RFC3339, closedAt)
	return err == nil && now.After(was)
}

// closedAfterHeld reports whether pr names a close by a version that is no time and says it follows
// one timed no earlier than held, the time the cursor has: a later close than the cursor's, although
// no time of its own shows that yet and only another reader saw the reopen.
func closedAfterHeld(source, held string, pr *branchpr.PR) bool {
	return RealCloseTime(source) && pr.ClosedAt != "" && closeTime(pr.ClosedAt) == "" &&
		held != "" && pr.ClosedAfter != "" && !ClosedAgain(source, pr.ClosedAfter, held)
}

// closeTime is s where it is a close time, "" for any other version a caller names a close by.
func closeTime(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}

// PRConditions are the conditions that hold now for one PR the session list's caches answered,
// in the event vocabulary, with versions that keep the notices of the features they replace:
//   - pr.checks.failing once per head commit, from the first failed check while others still run;
//   - pr.checks.failed once per head commit, and only when every check of it finished, so the
//     notice names every failure;
//   - pr.review.changes_requested once each time a change request is made anew;
//   - pr.review.threads_unresolved each time the unresolved threads rise;
//   - pr.conflict once per conflict episode;
//   - pr.ready once per head commit;
//   - pr.merged / pr.closed once per close, versioned by the close time first seen for it, so a
//     PR reopened and closed again is news and a later update to a closed PR is not.
//
// The summaries are composed from fields the cache controls; check names are provider text and
// go into Data (rule 6.5).
// A nil pr (the cache has not answered) is no observation: ok is false, and the caller's
// ObserveBuiltin then changes nothing, so a baseline is not taken from an unanswered read.
func PRConditions(subject SubjectID, pr *branchpr.PR, raw json.RawMessage, now time.Time) (events []Event, next json.RawMessage, ok bool) {
	var cur PRCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if pr == nil {
		return nil, raw, false
	}
	open := pr.State == "open"
	cr := open && pr.ChangesRequested
	if cr && !cur.CRWas {
		cur.CREpisode++
	}
	if !open || !pr.ReviewUnread {
		// A read that says nothing of the reviews leaves the episode standing, so the next one that
		// sees the request is no new one. The request is no condition of this read either: one still
		// owed waits for a read that sees it, since it may have been withdrawn.
		cur.CRWas, cur.CRUnreadAt = cr, time.Time{}
	} else if cur.CRWas && cur.CRUnreadAt.IsZero() {
		cur.CRUnreadAt = now.UTC()
	}
	conflict := open && pr.Conflict
	if open && pr.Mergeable == "UNKNOWN" {
		// UNKNOWN is no observation of the conflict (GitHub answers it for a while after the base
		// moves, a failed Bitbucket read does too), so the last state holds. Ending the episode
		// here would start a new one on the next answering read and repeat the notice after every
		// merge to the base.
		conflict = cur.ConflictWas
	}
	if conflict && !cur.ConflictWas {
		cur.ConflictEpisode++
	}
	cur.ConflictWas = conflict
	threads := 0
	if open {
		threads = pr.UnresolvedThreads
	}
	if threads > cur.Threads {
		cur.ThreadRise++
	}
	cur.Threads = threads
	switch pr.State {
	case "merged", "closed":
		seen, own := cmp.Or(pr.ClosedSeen, closeTime(pr.ClosedAt)), cmp.Or(cur.ClosedSeen, closeTime(cur.ClosedAt))
		// A cursor that never saw a time compares with the earlier close the caller knows of:
		// other readers can have seen this close's time, or the reopen, without the cursor.
		switch {
		case cur.Closed != pr.State || ClosedAgain(sourceOf(subject), cmp.Or(own, pr.ClosedAfter), seen) ||
			closedAfterHeld(sourceOf(subject), own, pr) || anotherClose(sourceOf(subject), cur, pr):
			cur.Closed, cur.ClosedAt, cur.ClosedSeen = pr.State, pr.ClosedAt, seen
			cur.ClosedRead, cur.ClosedSpell = cmp.Or(pr.ObservedAt, now).UTC(), pr.CloseSpell
		case own == "":
			// Only a shared record's time: a bare read's could be the previous close's.
			cur.ClosedSeen = pr.ClosedSeen
		}
	default:
		cur.Closed, cur.ClosedAt, cur.ClosedSeen = "", "", ""
		cur.ClosedRead, cur.ClosedSpell = time.Time{}, ""
	}
	if cur.Closed != "" && pr.ClosedAt == cur.ClosedAt {
		cur.ClosedSpell = cmp.Or(cur.ClosedSpell, pr.CloseSpell)
	}

	pushed := pr.Head != "" && pr.Head != cur.Head
	if pushed {
		cur.HeadAt = now.UTC()
	}
	cur.Head = pr.Head
	unread := open && unreadChecks(pr) && !pushed
	if !unread {
		cur.Failed, cur.FailedData = false, nil
	}
	cur.ChecksPending, cur.ChecksAt = cursorChecksRunning(cur, pr, open, pushed, now)
	source := sourceOf(subject)
	ev := func(typ, version, summary string, data []DataItem) {
		events = append(events, Event{Source: source, Subject: subject, Type: typ, Version: version, Summary: summary, Data: data, At: now.UTC()})
	}
	switch pr.State {
	case "merged":
		ev("pr.merged", cur.ClosedAt, "The PR was merged.", nil)
	case "closed":
		ev("pr.closed", cur.ClosedAt, "The PR was closed without merging.", nil)
	case "open":
		if pr.Checks == "failure" && pr.Head != "" {
			data := make([]DataItem, 0, len(pr.FailingChecks))
			for _, c := range pr.FailingChecks {
				data = append(data, DataItem{Text: c.Name, URL: c.URL})
			}
			if !pr.ChecksPending {
				cur.Failed, cur.FailedData = true, data
				ev(typeChecksFailed, pr.Head, "CI failed on head commit "+shortHead(pr.Head)+".", data)
			} else if len(data) > 0 {
				ev(typeChecksFailing, pr.Head, "CI is failing on head commit "+shortHead(pr.Head)+", other checks still run.", data)
			}
		}
		if unread && cur.Failed {
			ev(typeChecksFailed, pr.Head, "CI failed on head commit "+shortHead(pr.Head)+".", cur.FailedData)
		}
		if cr {
			ev(typeChangesRequested, strconv.Itoa(cur.CREpisode), "A reviewer requested changes.", nil)
		}
		if threads > 0 {
			ev("pr.review.threads_unresolved", strconv.Itoa(cur.ThreadRise), fmt.Sprintf("%d review thread(s) are unresolved.", threads), nil)
			events[len(events)-1].Count = threads
		}
		if conflict {
			ev("pr.conflict", strconv.Itoa(cur.ConflictEpisode), "The PR has a merge conflict with its base.", nil)
		}
		if pr.Ready() && pr.Head != "" {
			ev("pr.ready", pr.Head, "The PR is ready to merge.", nil)
		}
	}
	out, _ := json.Marshal(cur)
	return events, out, true
}

// shortHead is the 12-character head the PR feedback notice has always shown.
func shortHead(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

const (
	// checksPendingTTL bounds how long an unrefreshed "checks running" holds an idle owner.
	checksPendingTTL = 30 * time.Minute
	// checksRunningRefresh is how often an unchanged running state is re-stamped: a stamp per
	// one-minute sweep would rewrite the state file every sweep, and the slowest PR cache
	// answers every five minutes.
	checksRunningRefresh = 5 * time.Minute
	// checksUnreportedGrace is how long a head with no check reported yet is taken as running:
	// the slowest cache (5 minutes) plus the Control Plane's two closing reads. GitHub reports no
	// checks at all for a commit of a repository without CI, which must not hold for ever.
	checksUnreportedGrace = 15 * time.Minute
	// checksSilentMax is how old an answer may be and still say that checks run. A cache that cannot
	// read keeps giving its last one: it must outlast an hour's rate limit, and not hold for good.
	checksSilentMax = 90 * time.Minute
	// crUnreadTTL bounds how long a change request that is not told yet, and that the reads no longer
	// speak of, holds an idle owner.
	crUnreadTTL = 30 * time.Minute
)

// unreadChecks reports a read that got no answer about pr's checks.
func unreadChecks(pr *branchpr.PR) bool { return pr.Checks == "" && pr.ChecksCount.ReadFailed }

// cursorChecksRunning decides whether a result is still on its way for the open PR. Running
// checks say so, ones that wait for a person (ChecksBlocked) do not: an owner held for those would be
// held for good. A head first seen less than checksUnreportedGrace ago with no check reported
// counts too: a push whose checks are not created yet must not read as settled, or the owner is
// let go before the result and nobody is left to tell. Known limits, kept on purpose: a stale
// cache still showing the old head as finished cannot be told from a settled PR, and a
// provider-confirmed running head whose read goes empty is released after the grace. A read that
// failed is no answer: the checks of the same head are as last seen, running ones under the time they
// were seen, so checksPendingTTL ends that. pushed says the head is new to cur.
func cursorChecksRunning(cur PRCursor, pr *branchpr.PR, open, pushed bool, now time.Time) (bool, time.Time) {
	if !open {
		return false, time.Time{}
	}
	if unreadChecks(pr) && !pushed {
		return cur.ChecksPending, cur.ChecksAt
	}
	silent := !pr.ObservedAt.IsZero() && now.Sub(pr.ObservedAt) >= checksSilentMax
	running := (pr.ChecksPending && !pr.ChecksBlocked && !silent) ||
		(pr.Head != "" && pr.Checks == "" && now.Sub(cur.HeadAt) < checksUnreportedGrace)
	if !running {
		return false, time.Time{}
	}
	if cur.ChecksPending && now.Sub(cur.ChecksAt) < checksRunningRefresh {
		return true, cur.ChecksAt
	}
	return true, now.UTC()
}
