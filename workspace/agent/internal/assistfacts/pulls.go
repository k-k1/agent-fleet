package assistfacts

import (
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// prFresh is how old an observation may be and still count as seen now. The PR cache re-reads an
// open pull request every two minutes and rewrites unchanged facts on the link after
// session.PRFactsRefresh.
const prFresh = session.PRFactsRefresh + 5*time.Minute

type pull struct {
	provider, item, title, url, head string
	state                            string
	facts                            *session.PRFacts
	at                               time.Time
	sessions                         []SessionRef
}

func pullKey(provider, item string) string { return "pr:" + provider + ":" + strings.ToLower(item) }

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
		for _, l := range s.Links {
			// Only what the session works on: one that watches or reviews a pull request does not
			// make it the member's to repair.
			switch l.Role {
			case session.LinkStarted, session.LinkCreated, session.LinkWorking:
			default:
				continue
			}
			if l.Kind != session.ItemKindPR && l.State == "" && l.Facts == nil {
				continue
			}
			key := pullKey(l.Provider, l.Key)
			p := pulls[key]
			if p == nil {
				p = &pull{provider: l.Provider, item: l.Key}
				pulls[key] = p
				order = append(order, key)
			}
			p.take(l)
			p.sessions = append(p.sessions, ref(s))
			if s.PR != nil && s.PR.URL != "" && s.PR.URL == l.URL {
				p.head = s.PR.Head
				if p.title == "" {
					p.title = s.PR.Title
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
		why := p.reasons()
		if len(why) == 0 {
			continue
		}
		f := Fact{Key: key, Kind: KindPullRequest, Reasons: why, Title: p.title, Sessions: p.sessions, Provider: p.provider,
			Item: p.item, URL: p.url, ObservedAt: stamp(p.at), Seen: SeenLast, source: SourcePullRequests,
			mark: mark{State: join(why), Detail: p.head}}
		if v.now.Sub(p.at) <= prFresh {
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
