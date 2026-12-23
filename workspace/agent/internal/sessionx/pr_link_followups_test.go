package sessionx

import (
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// outbox records the PR notifications the held links' watch puts, under their once keys.
func outbox(t *testing.T) *[]notice.Event {
	t.Helper()
	sent, once := &[]notice.Event{}, map[string]bool{}
	old := putPRNotice
	putPRNotice = func(key string, e notice.Event) error {
		if !once[key] {
			once[key] = true
			*sent = append(*sent, e)
		}
		return nil
	}
	prNoticesSent.Clear()
	t.Cleanup(func() { putPRNotice = old; prNoticesSent.Clear() })
	return sent
}

// One merge is one notification, addressed to the session prWatched.owner picks, whichever
// holder's link saw the change and whichever is listed first.
func TestPRMergeNoticeNamesTheOwnerOfTheHeldPR(t *testing.T) {
	const older, newer = "2026-11-01T00:00:01Z", "2026-11-01T00:00:02Z"
	for _, c := range []struct {
		name            string
		first, second   session.WorkItemLink
		archiveFirst    bool
		closedAt, owner string
	}{
		{name: "a live holder over an archived one", first: prLink(1, session.LinkCreated, newer),
			second: prLink(1, session.LinkWorking, older), archiveFirst: true, owner: "b"},
		{name: "the stronger role", first: prLink(1, session.LinkWorking, newer),
			second: prLink(1, session.LinkCreated, older), owner: "b"},
		{name: "the newest link", first: prLink(1, session.LinkCreated, older),
			second: prLink(1, session.LinkCreated, newer), owner: "b"},
		// The owner's link has no state and was made after the merge, so it sees nothing new.
		{name: "seen by another holder's link only", first: prLink(1, session.LinkWorking, older),
			second: func() session.WorkItemLink {
				l := prLink(1, session.LinkCreated, "2026-11-04T08:30:00Z")
				l.State = ""
				return l
			}(), closedAt: "2026-11-04T08:00:00Z", owner: "b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.on = false
			sent := outbox(t)
			f.session("a", c.first)
			f.session("b", c.second)
			if c.archiveFirst {
				m, _ := session.ReadMeta("a")
				markArchived(&m)
				session.WriteMeta(m)
			}
			pr := f.pr(1, "h1")
			pr.State, pr.ClosedAt, pr.ObservedAt = "merged", c.closedAt, f.now
			if pr.ClosedAt == "" {
				pr.ClosedAt = "2026-11-04T08:00:00Z"
			}
			f.ticks(3)
			if len(*sent) != 1 || (*sent)[0].Kind != prMergedNotice || (*sent)[0].SessionName != c.owner {
				t.Fatalf("sent %+v, want one pr-merged naming %s", *sent, c.owner)
			}
		})
	}
}

// A holder that is gone, or that unlinked the PR since the tick collected it, is not named: the
// next in order is, and the holder whose link saw the change after that.
func TestPRMergeNoticeSkipsAHolderThatNoLongerHoldsThePR(t *testing.T) {
	newFeedbackFixture(t)
	session.WriteMeta(session.Meta{Name: "unlinked", Kind: session.KindClaude, Unlinked: []string{"o/r#1"}})
	session.WriteMeta(session.Meta{Name: "next", Kind: session.KindClaude})
	fallback := session.Meta{Name: "saw", Kind: session.KindClaude}
	gone := prHolder{name: "gone", role: session.LinkStarted}
	unlinked := prHolder{name: "unlinked", role: session.LinkStarted}
	next := prHolder{name: "next", role: session.LinkCreated}
	saw := prHolder{name: "saw", role: session.LinkWorking}
	for _, c := range []struct {
		name    string
		holders []prHolder
		want    string
	}{
		{"the next holder", []prHolder{saw, next, unlinked, gone}, "next"},
		{"the holder that saw it", []prHolder{saw, unlinked, gone}, "saw"},
	} {
		w := &prWatched{provider: "github", linkKey: "o/r#1", holders: c.holders}
		if got := w.noticeSession(fallback).Name; got != c.want {
			t.Errorf("%s: names %q, want %q", c.name, got, c.want)
		}
	}
}

// A link recorded closed before close times were takes the time from its next read and tells
// nothing: an old close is not news after an upgrade.
func TestPRClosedLinkWithoutACloseTimeRecordsItUntold(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	sent := outbox(t)
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	pr := f.pr(1, "h1")
	pr.State, pr.ClosedAt, pr.ObservedAt = "closed", "2026-11-04T08:00:00Z", f.now.Add(time.Hour)
	f.ticks(int(prClosedRecheck/time.Minute) + 2)
	m, _ := session.ReadMeta("a")
	if got, _ := heldLink(session.LinksOf(m), "github", "o/r#1"); got.Facts == nil || got.Facts.ClosedAt != pr.ClosedAt {
		t.Fatalf("link %+v, want the close time recorded", got)
	}
	if len(*sent) != 0 {
		t.Fatalf("sent %+v, want nothing for a close recorded before", *sent)
	}
}

// A session recreated, forked or moved from a PR launch before the PR's first read is told of a
// merge made since the original launch, and of none made before it.
func TestPRMergeNoticeReachesASuccessorOfTheLaunch(t *testing.T) {
	const launched, succeeded = "2026-11-04T07:00:00Z", "2026-11-04T08:30:00Z"
	src := session.Meta{Name: "src", Kind: session.KindClaude, CreatedAt: launched,
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#1", Kind: session.ItemKindPR}}
	successors := map[string]func() session.Meta{
		"carried": func() session.Meta {
			m := session.Meta{}
			session.CarryWorkItems(&m, src)
			return m
		},
		// A recreate of a recreate keeps the first launch's time, not its parent's.
		"carried twice": func() session.Meta {
			first, m := session.Meta{CreatedAt: "2026-11-04T08:10:00Z"}, session.Meta{}
			session.CarryWorkItems(&first, src)
			session.CarryWorkItems(&m, first)
			return m
		},
		"moved": func() session.Meta {
			req := moveCreateReq(src, moveRecord{Target: "next", Kind: session.KindClaude})
			m := session.Meta{WorkItem: req.WorkItem}
			applyCreateLinks(&m, &req)
			return m
		},
	}
	for name, make := range successors {
		for _, c := range []struct {
			when, closedAt string
			told           bool
		}{
			{when: "after the launch", closedAt: "2026-11-04T08:00:00Z", told: true},
			{when: "before the launch", closedAt: "2026-11-04T06:00:00Z"},
		} {
			t.Run(name+", merged "+c.when, func(t *testing.T) {
				f := newFeedbackFixture(t)
				f.on = false
				sent := outbox(t)
				m := make()
				m.Name, m.Kind, m.CreatedAt, m.Dir = "next", session.KindClaude, succeeded, t.TempDir()
				session.WriteMeta(m)
				pr := f.pr(1, "h1")
				// Read before the successor was made: such a read still counts, being after the launch.
				pr.State, pr.ClosedAt, pr.ObservedAt = "merged", c.closedAt, time.Date(2026, 11, 4, 8, 20, 0, 0, time.UTC)
				f.ticks(3)
				if got := linkState(t, "next", 1); got != "merged" {
					t.Fatalf("link state %q, want merged", got)
				}
				if c.told && (len(*sent) != 1 || (*sent)[0].SessionName != "next") {
					t.Fatalf("sent %+v, want one pr-merged for the successor", *sent)
				}
				if !c.told && len(*sent) != 0 {
					t.Fatalf("sent %+v: a merge before the launch is history", *sent)
				}
			})
		}
	}
}

// A successor still waits out an answer read before the original launch.
func TestPRSuccessorTakesNoReadFromBeforeTheLaunch(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	sent := outbox(t)
	session.WriteMeta(session.Meta{Name: "next", Kind: session.KindClaude, Dir: t.TempDir(),
		CreatedAt: "2026-11-04T08:30:00Z", WorkItemSince: "2026-11-04T07:00:00Z",
		WorkItem: &session.WorkItemRef{Provider: "github", Key: "o/r#1", Kind: session.ItemKindPR}})
	pr := f.pr(1, "h1")
	pr.State, pr.ClosedAt, pr.ObservedAt = "merged", "2026-11-04T06:00:00Z", time.Date(2026, 11, 4, 6, 30, 0, 0, time.UTC)
	f.ticks(3)
	if got := linkState(t, "next", 1); got != "" || len(*sent) != 0 {
		t.Fatalf("link %q, sent %+v: an answer from before the launch is not the link's first state", got, *sent)
	}
}

// A PR reopened and closed or merged again between two reads by number is told again: the link
// still reads closed, and only the close time says it is another close.
func TestPRSecondCloseBetweenTwoReadsIsTold(t *testing.T) {
	for _, c := range []struct{ state, kind string }{{"closed", prClosedNotice}, {"merged", prMergedNotice}} {
		t.Run(c.state, func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.on = false
			sent := outbox(t)
			f.session("a", prLink(1, session.LinkCreated, ""))
			pr := f.pr(1, "h1")
			pr.State, pr.ClosedAt, pr.ObservedAt = "closed", "2026-11-04T08:00:00Z", f.now
			f.tick()
			if len(*sent) != 1 || (*sent)[0].Kind != prClosedNotice {
				t.Fatalf("sent %+v, want the first close", *sent)
			}
			rest := int(prClosedRecheck/time.Minute) + 2
			pr.ObservedAt = f.now.Add(time.Hour)
			f.ticks(rest)
			if len(*sent) != 1 {
				t.Fatalf("sent %+v: the same close read again is not news", *sent)
			}
			pr.State, pr.ClosedAt, pr.ObservedAt = c.state, "2026-11-04T09:10:00Z", f.now.Add(2*time.Hour)
			f.ticks(rest)
			if len(*sent) != 2 || (*sent)[1].Kind != c.kind {
				t.Fatalf("sent %+v, want the second close told as %s", *sent, c.kind)
			}
			m, _ := session.ReadMeta("a")
			if l, _ := heldLink(session.LinksOf(m), "github", "o/r#1"); l.State != c.state || l.Facts == nil || l.Facts.ClosedAt != pr.ClosedAt {
				t.Fatalf("link %+v, want the second close recorded", l)
			}
		})
	}
}

// Bitbucket's close time is not the close, and a link that recorded none says nothing of an earlier
// one: without both, a link that reads closed stays history.
func TestPRClosedAnew(t *testing.T) {
	link := func(state, closedAt string) session.WorkItemLink {
		return session.WorkItemLink{State: state, Facts: &session.PRFacts{ClosedAt: closedAt}}
	}
	const t1, t2 = "2026-11-04T08:00:00Z", "2026-11-04T09:00:00Z"
	for _, c := range []struct {
		name, provider, state, closedAt string
		link                            session.WorkItemLink
		want                            bool
	}{
		{"closed later", "github", "closed", t2, link("closed", t1), true},
		{"merged later", "github", "merged", t2, link("closed", t1), true},
		{"same close", "github", "closed", t1, link("closed", t1), false},
		{"an older read", "github", "closed", t1, link("closed", t2), false},
		{"reopened", "github", "open", t2, link("closed", t1), false},
		{"recorded merged", "github", "merged", t2, link("merged", t1), false},
		{"no close recorded", "github", "closed", t2, link("closed", ""), false},
		{"no facts", "github", "closed", t2, session.WorkItemLink{State: "closed"}, false},
		{"bitbucket", "bitbucket", "closed", t2, link("closed", t1), false},
		{"gitlab", "gitlab", "closed", t2, link("closed", t1), true},
		{"gitea", "gitea", "merged", t2, link("closed", t1), true},
	} {
		if got := prClosedAnew(c.provider, &branchpr.PR{State: c.state, ClosedAt: c.closedAt}, c.link); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPRLinkFactsRecordOnlyARealCloseTime(t *testing.T) {
	at := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ state, url, want string }{
		{"closed", "https://github.com/o/r/pull/1", "t1"},
		{"merged", "https://github.com/o/r/pull/1", "t1"},
		{"open", "https://github.com/o/r/pull/1", ""},
		{"closed", "https://bitbucket.org/w/r/pull-requests/1", ""},
		{"closed", "https://gl.example/w/r/-/merge_requests/1", "t1"},
		{"merged", "https://gt.example/w/r/pulls/1", "t1"},
	} {
		provider := map[string]string{"gl.example": "gitlab", "gt.example": "gitea"}[strings.Split(c.url, "/")[2]]
		f := prLinkFacts(&branchpr.PR{Number: 1, State: c.state, URL: c.url, Provider: provider, Repo: "w/r", ClosedAt: "t1", ObservedAt: at})
		if f == nil || f.ClosedAt != c.want {
			t.Errorf("%s %s: facts %+v, want closedAt %q", c.state, c.url, f, c.want)
		}
	}
}

// The list poll tells a second close of the branch's PR too, when its notice subscription is made
// anew on a link that already reads closed.
func TestAPRClosedAnewIsToldFromTheListPoll(t *testing.T) {
	f := newPRNoticeFixture(t)
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "closed",
			Facts: &session.PRFacts{ClosedAt: "2026-11-04T08:00:00Z", ObservedAt: "2026-11-04T08:05:00Z"}}}})
	pr := &branchpr.PR{Number: 7, State: "closed", URL: "https://github.com/o/r/pull/7", ClosedAt: "2026-11-04T09:00:00Z",
		ObservedAt: time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC)}
	f.poll(prRowsOf(pr, "a"))
	f.poll(prRowsOf(pr, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prClosedNotice {
		t.Fatalf("sent %+v, want one pr-closed", *f.sent)
	}
}

// While the watch state cannot be read the poll tells a second close itself, as it does a merge,
// and records it only once the notice is in the outbox.
func TestAPRClosedAnewWhileTheWatchStateCannotBeReadIsNotRecordedUntold(t *testing.T) {
	f, store, restart, _ := brokenWatchFixture(t)
	const first, second = "2026-11-04T08:00:00Z", "2026-11-04T09:00:00Z"
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt", Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#7", Role: "working", State: "closed",
			Facts: &session.PRFacts{ClosedAt: first, ObservedAt: "2026-11-04T08:05:00Z"}}}})
	pr := &branchpr.PR{Number: 7, State: "closed", URL: "https://github.com/o/r/pull/7", ClosedAt: second,
		ObservedAt: time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC)}
	recorded := func() string {
		m, _ := session.ReadMeta("a")
		return m.Links[0].Facts.ClosedAt
	}
	store.broken = true
	restart()
	ok := putPRNotice
	putPRNotice = func(string, notice.Event) error { return errTest{} }
	f.poll(prRowsOf(pr, "a"))
	if got := recorded(); got != first {
		t.Fatalf("recorded close %q, want the first kept while the notice is not queued", got)
	}
	putPRNotice = ok
	f.poll(prRowsOf(pr, "a"))
	if len(*f.sent) != 1 || (*f.sent)[0].ev.Kind != prClosedNotice || recorded() != second {
		t.Fatalf("sent %+v, recorded %q, want the second close told and recorded", *f.sent, recorded())
	}
}
