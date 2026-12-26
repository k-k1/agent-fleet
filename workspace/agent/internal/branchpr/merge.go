package branchpr

import (
	"strings"
	"time"
)

// Read is what a pull request's detail read (the work-item panel) says about it, in this
// package's vocabulary. It is a subset of PR on purpose: the read has no review decision, closing
// issues, failing-check names, close time or check digest, so it is kept beside the snapshot and
// shown over it (NoteRead, Display), never stored as the snapshot.
type Read struct {
	// At is when the call that read it was sent, by the same rule as an entry's fetched time.
	At time.Time
	// State is "open", "merged" or "closed"; "" says nothing.
	State string
	Draft bool
	// Title is "" when the read did not carry one.
	Title string
	// Head is the commit the read's checks and mergeability belong to; "" when unknown, and then
	// neither is shown.
	Head string
	// ChecksRead says Checks and ChecksPending are an answer rather than a missing field: an empty
	// Checks is both "no CI" and "could not read". MergeableRead is the same for Mergeable.
	ChecksRead    bool
	Checks        string // "success", "failure", "pending" or "" (no checks)
	ChecksPending bool
	// ChecksHeld says every pending check awaits a maintainer's approval. Only meaningful with
	// ChecksRead.
	ChecksHeld    bool
	MergeableRead bool
	Mergeable     string // "MERGEABLE", "CONFLICTING" or "UNKNOWN"
}

// NoteRead keeps a detail read beside the snapshot of PR number in repo, for Display to
// show over it, and reports whether it kept one. An older or equal-time read than the one held
// replaces nothing, and a PR no entry holds is not kept: the chip asks for the keys it shows.
//
// Nothing here touches an entry. The snapshot feeds notices (ready, CI result, merged, conflict
// episodes), whose versions rest on fields a detail read cannot supply (ClosedAt, the check digest,
// failing-check names, review decision, the Bitbucket conflict memo), and its send time orders
// full reads against each other: a partial read stored as the snapshot would pass old CI and review
// with a new verdict, version a notice wrongly, or make a full read sent earlier look stale.
func (c *Cache) NoteRead(repo string, number int, r Read) bool {
	if number <= 0 || r.At.IsZero() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, _ := c.newestLocked(repo, number, time.Time{}); cur == nil {
		return false
	}
	now := time.Now()
	for k, o := range c.panel {
		if now.Sub(o.At) > forgetAfter {
			delete(c.panel, k)
		}
	}
	k := panelKey{strings.ToLower(repo), number}
	if have, ok := c.panel[k]; ok && !r.At.After(have.At) {
		return false
	}
	if c.panel == nil {
		c.panel = map[panelKey]Read{}
	}
	c.panel[k] = r
	return true
}

type panelKey struct {
	repo   string
	number int
}

// Display is what the session list's chip shows for prs (a Lookup's answer): a PR whose snapshot
// was read before the panel's read is shown with that read's state, draft, title, CI mark and
// conflict. Notices must use Lookup / Fetch as they are, which never carry it. prs is not changed.
//
// CI and conflict are shown only when both heads are known and the same (a result for another
// commit would colour the wrong chip). Mergeable and ReviewDecision stay the snapshot's, so Ready()
// on a displayed copy is no more than the snapshot's own verdict with the displayed state.
func (c *Cache) Display(prs map[Key]*PR) map[Key]*PR {
	out := make(map[Key]*PR, len(prs))
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, pr := range prs {
		out[k] = pr
		if pr == nil {
			continue
		}
		o, ok := c.panel[panelKey{strings.ToLower(k.Repo), pr.Number}]
		if !ok || !o.At.After(pr.ObservedAt) {
			continue
		}
		cp := *pr
		switch o.State {
		case "open", "merged", "closed":
			cp.State = o.State
		}
		if cp.State == "merged" && pr.State != "merged" {
			// The panel names no commit for the state it read, and the snapshot's can be an older one.
			cp.Head = ""
		}
		cp.Draft = o.Draft && cp.State == "open"
		if o.Title != "" {
			cp.Title = o.Title
		}
		if cp.State == "open" && cp.Head != "" && o.Head != "" && sameHead(cp.Head, o.Head) {
			if o.ChecksRead {
				cp.Checks, cp.ChecksPending = o.Checks, o.ChecksPending || o.Checks == "pending"
				cp.AwaitingApproval = o.ChecksHeld && cp.Checks == "pending"
			}
			if o.MergeableRead {
				switch o.Mergeable {
				case "CONFLICTING":
					cp.Conflict = true
				case "MERGEABLE":
					cp.Conflict = false
				}
			}
		}
		out[k] = &cp
	}
	return out
}

// HeldRead says whether the panel's newer read of pr's head found every pending check held for a
// maintainer's approval, and when that read was sent. Display shows the same answer on the chip;
// this one is for what is recorded (a link's facts), which must not take the rest of a panel read
// (see NoteRead) but has no other source for this one fact: the list read cannot tell a held
// workflow from a running check. Like Display it does not ask the snapshot's checks to be pending:
// a held workflow makes no check run, so a fork's PR reads as no checks, or as the green of its
// other checks, until the panel says otherwise. A snapshot newer than the read settles it.
func (c *Cache) HeldRead(repo string, pr *PR) (time.Time, bool) {
	if pr == nil || pr.State != "open" || pr.Head == "" {
		return time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	o, ok := c.panel[panelKey{strings.ToLower(repo), pr.Number}]
	if !ok || !o.At.After(pr.ObservedAt) || !o.ChecksRead || !o.ChecksHeld || o.Checks != "pending" || o.Head == "" || !sameHead(pr.Head, o.Head) {
		return time.Time{}, false
	}
	return o.At, true
}

// sameHead compares commit IDs where either side may be abbreviated (Bitbucket reports a prefix).
func sameHead(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
