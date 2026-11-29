package branchpr

import (
	"strings"
	"time"
)

// Read is what a pull request's detail read (the work-item panel) says about it, in this
// package's vocabulary. It is a subset of PR on purpose: the read has no review decision, closing
// issues, failing-check names or check digest, so it can only be merged into an entry that has
// them (MergeRead), never stored in place of one.
type Read struct {
	// At is when the call that read it was sent, by the same rule as an entry's fetched time.
	At time.Time
	// State is "open", "merged" or "closed"; "" says nothing.
	State string
	Draft bool
	// Title is "" when the read did not carry one.
	Title string
	// Head is the commit the read's checks and mergeability belong to; "" when unknown.
	Head string
	// ChecksRead says Checks and ChecksPending are an answer rather than a missing field: an empty
	// Checks is both "no CI" and "could not read". MergeableRead is the same for Mergeable.
	ChecksRead    bool
	Checks        string // "success", "failure", "pending" or "" (no checks)
	ChecksPending bool
	MergeableRead bool
	Mergeable     string // "MERGEABLE", "CONFLICTING" or "UNKNOWN"
}

// MergeRead folds a detail read into the newest snapshot of PR number in repo and reports whether
// it changed anything. It updates state, draft, title, checks and mergeability and keeps every
// other field of the snapshot, because Closes, FailingChecks, ReviewDecision, NodeID, ClosedAt and
// the check digest feed notices that a detail read cannot recompute.
//
// A read sent no later than the newest snapshot changes nothing, and a PR with no entry gains
// none: the chip asks for the keys it shows, so an entry nobody asked for would only be pruned.
// The merged snapshot is a copy (callers of Lookup hold the old pointer) and goes to every key
// holding that PR, as storeLocked does, so no key shows an older read than another.
//
// Checks and mergeability are merged only into a snapshot of the same head and an open PR: a
// result for another commit would sit under the old head's notice versions. A Bitbucket
// completion notice is versioned head+digest and a merge cannot recompute the digest, so a settled
// verdict is left to the next refresh there (the pending state, which announces nothing, is
// merged).
func (c *Cache) MergeRead(repo string, number int, r Read) bool {
	if number <= 0 || r.At.IsZero() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, curAt := c.newestLocked(repo, number, time.Time{})
	if cur == nil || !r.At.After(curAt) {
		return false
	}
	pr := *cur
	pr.FailingChecks = append([]Check(nil), cur.FailingChecks...)
	pr.Closes = append([]string(nil), cur.Closes...)
	switch r.State {
	case "open", "merged", "closed":
		pr.State = r.State
	}
	pr.Draft = r.Draft && pr.State == "open"
	if r.Title != "" {
		pr.Title = r.Title
	}
	if pr.State == "open" && sameHead(cur.Head, r.Head) {
		if r.ChecksRead && (!c.digestVersions || r.Checks == "pending" || r.Checks == "") {
			pr.Checks, pr.ChecksPending = r.Checks, r.ChecksPending || r.Checks == "pending"
		}
		if r.MergeableRead {
			pr.Mergeable = r.Mergeable
			switch r.Mergeable {
			case "CONFLICTING":
				pr.Conflict = true
			case "MERGEABLE":
				pr.Conflict = false
			}
		}
	}
	pr.ObservedAt = r.At
	for k, e := range c.entries {
		if !strings.EqualFold(k.Repo, repo) || r.At.Before(e.fetched) {
			continue
		}
		if k.Number == number || (k.Number == 0 && e.pr != nil && e.pr.Number == number) {
			e.pr, e.fetched = &pr, r.At
		}
	}
	return true
}

// sameHead compares commit IDs where either side may be abbreviated (Bitbucket reports a prefix);
// an unknown head on either side matches, since the read then cannot say it is another commit.
func sameHead(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	a, b = strings.ToLower(a), strings.ToLower(b)
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
