package assistfacts

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// prFresh is how old an observation may be and still count as seen now. The PR cache re-reads an
// open pull request every two minutes and rewrites unchanged facts on the link after
// session.PRFactsRefresh.
const prFresh = session.PRFactsRefresh + 5*time.Minute

type pull struct {
	provider, item, title, url string
	state                      string
	facts                      *session.PRFacts
	at                         time.Time
	sessions                   []SessionRef
	// reads is how the reads after the one held stand.
	reads sessionx.PRLinkRead
}

func pullKey(id string) string { return "pr:" + id }

// pullRequestFacts answers the open pull requests that need a hand, or that have nothing left to
// wait for. They are read off the sessions' links, where the Agent records each read.
func (v *view) pullRequestFacts(whole bool) ([]Fact, Source) {
	src := Source{Name: SourcePullRequests, Read: whole, ObservedAt: v.at}
	var order []string
	pulls := map[string]*pull{}
	for _, s := range v.rows {
		if gone(s) {
			continue
		}
		if s.PRUnread {
			src.Gaps = append(src.Gaps, Gap{Key: "branch:" + s.Name, Reason: GapUnmeasured, Subject: s.Display})
		}
		for _, l := range s.Links {
			// Only what the session works on: one that watches or reviews a pull request does not
			// make it the member's to repair.
			switch l.Role {
			case session.LinkStarted, session.LinkCreated, session.LinkWorking:
			default:
				continue
			}
			id, placed := sessionx.PRLinkID(l)
			if id == "" {
				continue
			}
			key := pullKey(id)
			if !placed {
				// Taken for the same as another link, one server's merge would hide the other's failure.
				src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: l.Key})
				continue
			}
			p := pulls[key]
			if p == nil {
				p = &pull{provider: l.Provider, item: l.Key}
				pulls[key] = p
				order = append(order, key)
			}
			p.take(l, v.r.LinkReads(s, l, v.now))
			p.sessions = append(p.sessions, ref(s))
			if p.title == "" && s.PR != nil && s.PR.URL != "" && s.PR.URL == l.URL {
				p.title = s.PR.Title
			}
		}
	}
	var out []Fact
	for _, key := range order {
		p := pulls[key]
		seenAt := ""
		if !p.at.IsZero() {
			seenAt = p.at.UTC().Format(time.RFC3339Nano)
		}
		if p.state == "merged" || p.state == "closed" {
			// Another session's link can still say "open" when this one is gone.
			out = append(out, Fact{Key: key, Item: p.item, source: SourcePullRequests, mark: mark{At: seenAt}})
			continue
		}
		if p.facts == nil {
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: p.item})
			continue
		}
		fresh := p.reads != sessionx.PRLinkFailing && v.now.Sub(p.at) <= prFresh
		why := p.reasons()
		unknown := p.unknown(fresh, why)
		switch {
		case !fresh:
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapStale, Subject: p.item})
		case len(unknown) > 0:
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnreadable, Subject: p.item})
		}
		f := Fact{Key: key, Kind: KindPullRequest, Reasons: why, Title: p.title, Sessions: p.sessions, Provider: p.provider,
			Item: p.item, URL: p.url, ObservedAt: stamp(p.at), Seen: SeenLast, source: SourcePullRequests,
			mark: mark{State: join(why), Detail: p.facts.Head, At: seenAt}, unknown: unknown}
		if fresh {
			f.Seen = SeenNow
			if whole { // a session that could not be read can be in another copy, or busy in this one
				f.Work = v.workOn(p)
			}
		}
		out = append(out, f)
	}
	return out, src
}

// workOn answers the one working copy with p's branch checked out. It is nil when there are several,
// or when a session there is busy or waits for the member: the work is under way then.
func (v *view) workOn(p *pull) *Work {
	var w *Work
	dir := ""
	for _, s := range v.rows {
		if gone(s) || s.Dir == "" || s.PR == nil || p.url == "" || s.PR.URL != p.url ||
			!slices.ContainsFunc(p.sessions, func(r SessionRef) bool { return r.Name == s.Name }) {
			continue
		}
		if w == nil {
			dir = s.Dir
			w = &Work{Session: s.Name, Folder: filepath.Base(s.Dir), Branch: cmp.Or(s.CurrentBranch, s.Branch)}
		} else if s.Dir != dir {
			return nil
		}
	}
	if w == nil {
		return nil
	}
	for _, s := range v.rows {
		if gone(s) || s.Dir != dir || !s.Alive {
			continue
		}
		if busy(s) {
			return nil
		}
		w.Beside++
	}
	return w
}

// take merges one link into p. Several sessions can hold the same pull request, each with the read
// it saw: the newest wins, except that merged is final. reads is how those
// after l's stand: of links that hold one read, a way that works settles it, and one not tried yet
// says nothing against one that fails.
func (p *pull) take(l session.WorkItemLink, reads sessionx.PRLinkRead) {
	if p.title == "" {
		p.title = l.Title
	}
	if p.url == "" {
		p.url = l.URL
	}
	if p.state == "merged" {
		return
	}
	var at time.Time
	if l.Facts != nil {
		at, _ = time.Parse(time.RFC3339, l.Facts.ObservedAt)
	}
	if l.State == "merged" || p.state == "" || (l.State != "" && at.After(p.at)) {
		p.state = l.State
	}
	if l.Facts != nil && (p.facts == nil || at.After(p.at)) {
		p.facts, p.at, p.reads = l.Facts, at, reads
	} else if l.Facts != nil && at.Equal(p.at) {
		p.reads = max(p.reads, reads)
	}
}

// reasons are what the read behind p found. A part it could not read keeps an earlier value on the
// link, which can be of another commit, so nothing is told from it.
func (p *pull) reasons() (why []string) {
	if p.facts.Checks == "failure" && !p.unread(session.PRUnreadChecks) {
		why = append(why, "checks_failed")
	}
	if p.facts.Conflict && !p.unread(session.PRUnreadConflict) {
		why = append(why, "conflict")
	}
	if p.facts.ChangesRequested && !p.unread(session.PRUnreadReviews) {
		why = append(why, "changes_requested")
	}
	// "ready" is the checks and reviews being done. Whether this member may merge is not known.
	if len(why) == 0 && p.facts.Unread == "" && p.facts.Ready && p.state == "open" {
		why = append(why, "ready")
	}
	return why
}

func (p *pull) unread(part string) bool { return slices.Contains(split(p.facts.Unread), part) }

// unknown are the reasons the read behind p could not judge. "ready" needs all parts, but one of
// them is enough to deny it.
func (p *pull) unknown(fresh bool, why []string) (reasons []string) {
	for _, r := range []struct{ part, reason string }{{session.PRUnreadChecks, "checks_failed"},
		{session.PRUnreadConflict, "conflict"}, {session.PRUnreadReviews, "changes_requested"}} {
		if !fresh || p.unread(r.part) {
			reasons = append(reasons, r.reason)
		}
	}
	denied := len(why) > 0 || p.state != "open" || (p.facts.Checks != "success" && !p.unread(session.PRUnreadChecks))
	if !fresh || (len(reasons) > 0 && !denied) {
		reasons = append(reasons, "ready")
	}
	return reasons
}

func join(s []string) string { return strings.Join(s, ",") }
