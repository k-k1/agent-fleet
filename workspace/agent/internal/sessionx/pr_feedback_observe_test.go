package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func linkState(t *testing.T, name string, n int) string {
	t.Helper()
	m, _ := session.ReadMeta(name)
	l, _ := heldLink(session.LinksOf(m), "github", "o/r#"+itoa(n))
	return l.State
}

// askedNumbers counts how often each PR number was asked by number since the last reset, and
// fails when one Lookup asked more than prFeedbackMaxLinks numbers in [lo, hi].
func (f *feedbackFixture) askedNumbers(lo, hi int) map[int]int {
	f.t.Helper()
	got := map[int]int{}
	for _, call := range f.asked {
		inRange := 0
		for _, k := range call {
			if k.Number >= lo && k.Number <= hi {
				got[k.Number]++
				inRange++
			}
		}
		if inRange > prFeedbackMaxLinks {
			f.t.Fatalf("one tick asked %d links of one session (%v), the cap is %d", inRange, call, prFeedbackMaxLinks)
		}
	}
	return got
}

func TestPRObservationWithNoticesOffRecordsAMergeAndTellsTheSessionNothing(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on, f.observe = false, true
	var told []string
	old := putPRNotice
	putPRNotice = func(key string, e notice.Event) error { told = append(told, e.Kind); return nil }
	t.Cleanup(func() { putPRNotice = old; prNoticesSent.Clear() })
	f.session("a", prLink(1, session.LinkCreated, ""))
	pr := f.pr(1, "h1")
	failing(pr, "unit")
	pr.ObservedAt = f.now
	f.ticks(3)
	if len(f.asked) == 0 {
		t.Fatal("asked nothing: the held link is observed with notices off")
	}
	if len(f.sent) != 0 || len(f.member) != 0 {
		t.Fatalf("sent %v member %v: with notices off nothing is told about CI", f.sent, f.member)
	}
	if w, tm, ok := f.e.Wakers("a"); ok && (w != 0 || tm != 0) {
		t.Fatalf("wakers = %d, %d: no built-in is made with notices off", w, tm)
	}
	m, _ := session.ReadMeta("a")
	if l, _ := heldLink(session.LinksOf(m), "github", "o/r#1"); l.Facts == nil || l.Facts.Checks != "failure" {
		t.Fatalf("link = %+v, want the observed facts recorded", l)
	}
	pr.State, pr.ClosedAt, pr.ObservedAt = "merged", "2026-11-04T09:30:00Z", f.now
	f.tick()
	if got := linkState(t, "a", 1); got != "merged" {
		t.Fatalf("link state = %q, want merged", got)
	}
	if len(f.sent) != 0 {
		t.Fatalf("sent %v: no notice is injected with notices off", f.sent)
	}
	f.asked = nil
	f.ticks(40)
	if len(f.asked) != 0 {
		t.Errorf("asked %v about a merged PR: merged is final", f.asked)
	}
}

func TestPRObservationOffWithNoticesOffAsksNothing(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	f.session("a", prLink(1, session.LinkCreated, ""))
	f.pr(1, "h1").State = "merged"
	f.ticks(3)
	if len(f.asked) != 0 || linkState(t, "a", 1) != "open" {
		t.Fatalf("asked %v, link %q: with both off nothing is read", f.asked, linkState(t, "a", 1))
	}
}

// More open links than the cap are read in turn, the cap holds every tick, and a link whose read
// never answers does not keep the others from being read.
func TestPRObservationRotatesThroughMoreLinksThanTheCap(t *testing.T) {
	for _, notify := range []bool{false, true} {
		t.Run(map[bool]string{false: "observing", true: "notices on"}[notify], func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.on, f.observe = notify, true
			var links []session.WorkItemLink
			for n := 1; n <= 12; n++ {
				links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(n)+"Z"))
				if n != 12 { // #12, the newest, never answers
					f.pr(n, "h"+itoa(n)).State = "merged"
				}
			}
			f.session("a", links...)
			var others []session.WorkItemLink
			for n := 101; n <= 107; n++ {
				others = append(others, prLink(n, session.LinkWorking, ""))
				f.pr(n, "h")
			}
			f.session("b", others...)
			// Asked once each within ceil(12/5) ticks, answered from the cache on the ask, recorded.
			f.ticks(3)
			asked := f.askedNumbers(1, 12)
			for n := 1; n <= 12; n++ {
				if asked[n] == 0 {
					t.Errorf("#%d not asked within 3 ticks (asked %v)", n, asked)
				}
			}
			for n := 1; n <= 11; n++ {
				if got := linkState(t, "a", n); got != "merged" {
					t.Errorf("#%d recorded %q, want merged", n, got)
				}
			}
			if asked := f.askedNumbers(101, 107); len(asked) != 7 {
				t.Errorf("session b's links asked %v, want all 7 within 2 ticks", asked)
			}
			// The merged ones leave; the one that never answers is asked on, one tick at a time.
			f.asked = nil
			f.ticks(4)
			if asked := f.askedNumbers(1, 12); len(asked) != 1 || asked[12] != 4 {
				t.Errorf("asked %v, want #12 alone, each tick", asked)
			}
		})
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

// A closed link is history at first sight, re-read after prClosedRecheck, and a reopen makes it
// an open link that is read every tick again.
func TestPRObservationRechecksAClosedLinkSlowly(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on, f.observe = false, true
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	pr := f.pr(1, "h1")
	pr.State = "closed"
	f.ticks(int(prClosedRecheck/time.Minute) - 1)
	if len(f.asked) != 0 {
		t.Fatalf("asked %v before the recheck was due", f.asked)
	}
	pr.State, pr.ObservedAt = "open", f.now
	f.ticks(2)
	if len(f.asked) != 1 {
		t.Fatalf("asked %v, want one recheck", f.asked)
	}
	if got := linkState(t, "a", 1); got != "open" {
		t.Fatalf("link state %q, want the reopen recorded", got)
	}
	f.asked = nil
	f.ticks(3)
	if len(f.asked) != 3 {
		t.Errorf("asked %v, want the reopened PR read every tick", f.asked)
	}
	// An archived session's closed link is not rechecked.
	f2 := newFeedbackFixture(t)
	f2.on, f2.observe = false, true
	session.WriteMeta(session.Meta{Name: "z", Kind: session.KindClaude, Dir: t.TempDir(), Archived: true, Links: []session.WorkItemLink{l}})
	f2.pr(1, "h1")
	f2.ticks(int(prClosedRecheck/time.Minute) * 2)
	if len(f2.asked) != 0 {
		t.Errorf("asked %v for an archived session's closed link", f2.asked)
	}
}

// With notices on and more links than the cap, a PR left out of a tick's asks keeps its
// built-ins: a CI failure owed to a busy owner is still told once it is ready.
func TestPRFeedbackRotationKeepsWhatABuiltinOwes(t *testing.T) {
	f := newFeedbackFixture(t)
	var links []session.WorkItemLink
	for n := 1; n <= 7; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(n)+"Z"))
		f.pr(n, "h"+itoa(n))
	}
	f.session("a", links...)
	failing(f.prs[branchpr.Key{Repo: "o/r", Number: 1}], "unit") // the oldest: asked on the second tick
	f.ready["a"] = false
	f.ticks(6)
	if len(f.sent) != 0 {
		t.Fatalf("sent %v to a busy owner", f.sent)
	}
	f.ready["a"] = true
	f.ticks(3)
	if len(f.sent) != 1 {
		t.Fatalf("sent %v, want #1's CI failure told once", f.sent)
	}
}
