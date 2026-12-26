package assistfacts

import (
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
	// head is the commit of the newest row read. That read counts only when it is no older than the
	// facts: one that a session left on an older branch read must not lend them its commit.
	head      string
	headAt    time.Time
	mergeable string
	sessions  []SessionRef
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
			id := sessionx.PRLinkID(l)
			if id == "" {
				continue
			}
			key := pullKey(id)
			p := pulls[key]
			if p == nil {
				p = &pull{provider: l.Provider, item: l.Key}
				pulls[key] = p
				order = append(order, key)
			}
			p.take(l)
			p.sessions = append(p.sessions, ref(s))
			if s.PR != nil && s.PR.URL != "" && s.PR.URL == l.URL {
				if p.title == "" {
					p.title = s.PR.Title
				}
				if s.PR.ObservedAt.After(p.headAt) {
					p.head, p.headAt, p.mergeable = s.PR.Head, s.PR.ObservedAt, s.PR.Mergeable
				}
			}
		}
	}
	var out []Fact
	for _, key := range order {
		p := pulls[key]
		if p.state == "merged" || p.state == "closed" {
			continue
		}
		if p.facts == nil {
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnmeasured, Subject: p.item})
			continue
		}
		fresh := v.now.Sub(p.at) <= prFresh
		if p.headAt.Before(p.at) {
			p.head, p.mergeable = "", ""
		}
		// The provider still computes it, or the read failed: a conflict or "ready" can be missing.
		unsure := !fresh || p.mergeable == "UNKNOWN"
		why := p.reasons()
		if len(why) == 0 {
			switch {
			case !fresh:
				src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapStale, Subject: p.item})
			case unsure:
				src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapUnreadable, Subject: p.item})
			}
			continue
		}
		f := Fact{Key: key, Kind: KindPullRequest, Reasons: why, Title: p.title, Sessions: p.sessions, Provider: p.provider,
			Item: p.item, URL: p.url, ObservedAt: stamp(p.at), Seen: SeenLast, source: SourcePullRequests,
			mark: mark{State: join(why), Detail: p.head}, unsure: unsure}
		if fresh {
			f.Seen = SeenNow
		}
		out = append(out, f)
	}
	return out, src
}

// take merges one link into p. Several sessions can hold the same pull request, each with the read
// it saw: the newest wins, except that merged is final.
func (p *pull) take(l session.WorkItemLink) {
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
		p.facts, p.at = l.Facts, at
	}
}

func (p *pull) reasons() (why []string) {
	if p.facts.Checks == "failure" {
		why = append(why, "checks_failed")
	}
	if p.facts.Conflict {
		why = append(why, "conflict")
	}
	if p.facts.ChangesRequested {
		why = append(why, "changes_requested")
	}
	// "ready" is the checks and reviews being done. Whether this member may merge is not known.
	if len(why) == 0 && p.facts.Ready && p.state == "open" {
		why = append(why, "ready")
	}
	return why
}

func join(s []string) string { return strings.Join(s, ",") }
