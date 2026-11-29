// Package cifold is the one definition of how a pull request's CI is counted: which check runs
// and commit statuses are pending, which are failed, and how the counts settle into a state.
//
// Three readers count the same CI from different transports — the work-item panel (REST
// check-runs plus commit statuses, workitems), the watch source (the same two REST reads under
// ETag cursors, watch) and the inbox rail (GraphQL statusCheckRollup, workitems). Each used to
// carry its own copy of the vocabulary, so reads made at the same moment disagreed on
// total/pending/failed. They now only differ in how they obtain the items; classifying and
// counting happen here.
//
// Pure: no I/O, no clock. What each reader fetches stays its own business — the panel's extra
// lookups (queued workflow runs, unreported required contexts) are layered on top of this base
// fold by the panel alone.
package cifold

import "strings"

// Kind is how one check run or commit status counts.
type Kind int

const (
	// Settled is finished and not red: success, neutral, skipped. Neutral and skipped are jobs
	// that decided not to have an opinion — neither failed nor pending.
	Settled Kind = iota
	Pending
	Failed
)

// RunFailed reports whether a finished check run's conclusion makes it red. Case-insensitive,
// so REST (lower case) and GraphQL (upper case) spellings agree.
func RunFailed(conclusion string) bool {
	switch strings.ToLower(conclusion) {
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
		return true
	}
	return false
}

// ClassifyRun classifies a REST check run. Anything not yet "completed" (queued, in_progress,
// waiting, requested, pending) is pending; a completed run is failed only by its conclusion.
func ClassifyRun(status, conclusion string) Kind {
	if strings.ToLower(status) != "completed" {
		return Pending
	}
	if RunFailed(conclusion) {
		return Failed
	}
	return Settled
}

// ClassifyStatus classifies a REST commit status. Only success is settled; failure and error
// are red; every other value (pending, or one GitHub adds later) is still waiting, so an
// unknown state never reads as green.
func ClassifyStatus(state string) Kind {
	switch strings.ToLower(state) {
	case "success":
		return Settled
	case "failure", "error":
		return Failed
	}
	return Pending
}

// ClassifyRollupRun classifies a GraphQL CheckRunState (the key of checkRunCountsByState).
// That enum names the unfinished states directly, and the finished ones by their conclusion.
func ClassifyRollupRun(state string) Kind {
	switch strings.ToUpper(state) {
	case "QUEUED", "IN_PROGRESS", "PENDING", "WAITING", "REQUESTED":
		return Pending
	}
	if RunFailed(state) {
		return Failed
	}
	return Settled
}

// ClassifyRollupStatus classifies a GraphQL StatusState (the key of statusContextCountsByState).
// EXPECTED is a required status nobody has reported yet — still waiting, like PENDING.
func ClassifyRollupStatus(state string) Kind {
	switch strings.ToUpper(state) {
	case "SUCCESS":
		return Settled
	case "FAILURE", "ERROR":
		return Failed
	}
	return Pending
}

// Counts is the folded CI of one commit.
type Counts struct {
	Total, Pending, Failed int
}

// Add counts n items of the given kind.
func (c *Counts) Add(k Kind, n int) {
	c.Total += n
	switch k {
	case Pending:
		c.Pending += n
	case Failed:
		c.Failed += n
	}
}

// Run is the part of a REST check run the fold reads.
type Run struct{ Status, Conclusion string }

// Status is the part of a REST commit status the fold reads.
type Status struct{ State string }

// Fold counts check runs and commit statuses.
func Fold(runs []Run, statuses []Status) Counts {
	var c Counts
	for _, r := range runs {
		c.Add(ClassifyRun(r.Status, r.Conclusion), 1)
	}
	for _, s := range statuses {
		c.Add(ClassifyStatus(s.State), 1)
	}
	return c
}

// State values of Counts.State.
const (
	StateFailure = "failure"
	StatePending = "pending"
	StateSuccess = "success"
)

// State settles the counts. Any failure outranks anything still running: a red job stays red
// however the rest finish. No checks at all has no state ("") — it must not read as passed.
func (c Counts) State() string {
	switch {
	case c.Total == 0:
		return ""
	case c.Failed > 0:
		return StateFailure
	case c.Pending > 0:
		return StatePending
	}
	return StateSuccess
}
