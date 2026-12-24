package sessionx

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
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
	f.on = false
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
	// The member's merge notification is the one the session list sends whatever the switch says;
	// recorded here first, the list would see no change and never send it.
	if len(f.sent) != 0 || len(told) != 1 || told[0] != prMergedNotice {
		t.Fatalf("sent %v told %v: no notice is injected, and the member hears the merge once", f.sent, told)
	}
	f.asked = nil
	f.ticks(40)
	if len(f.asked) != 0 {
		t.Errorf("asked %v about a merged PR: merged is final", f.asked)
	}
}

// The switch only governs notices: with it off, as it is by default, a held PR merged on the
// provider still reaches the link, so a board card leaves In review.
func TestPRObservationWithTheSwitchOffRecordsAMerge(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	f.session("a", prLink(1, session.LinkCreated, ""))
	f.pr(1, "h1").State = "merged"
	f.ticks(3)
	if got := linkState(t, "a", 1); got != "merged" {
		t.Fatalf("link %q after 3 ticks with the switch off, want merged", got)
	}
	if len(f.sent) != 0 || len(f.member) != 0 || len(f.started) != 0 {
		t.Fatalf("sent %v member %v started %v: observing tells nobody", f.sent, f.member, f.started)
	}
}

// More open links than the cap are read in turn, the cap holds every tick, and a link whose read
// never answers does not keep the others from being read.
func TestPRObservationRotatesThroughMoreLinksThanTheCap(t *testing.T) {
	for _, notify := range []bool{false, true} {
		t.Run(map[bool]string{false: "observing", true: "notices on"}[notify], func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.on = notify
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

// One link whose read keeps failing holds the whole cache in backoff after each refresh. A held
// cache's links take no turn, so the other links still get theirs: with the turns counted on
// every ask, the newest five (#6 to #10, the first turn) and #1 to #5 alternate, the backoff
// ends on a turn of the newest five each time, and #1 to #5 are never read.
func TestPRObservationAHeldAskIsNotATurn(t *testing.T) {
	for _, notify := range []bool{false, true} {
		t.Run(map[bool]string{false: "observing", true: "notices on"}[notify], func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.on = notify
			c := f.async()
			c.failing, c.backoff = map[branchpr.Key]bool{{Repo: "o/r", Number: 10}: true}, 5*time.Minute
			var links []session.WorkItemLink
			for n := 1; n <= 10; n++ {
				links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(n)+"Z"))
				pr := f.pr(n, "h"+itoa(n))
				if n <= 5 {
					pr.State = "merged"
				}
			}
			f.session("a", links...)
			f.ticks(20)
			f.askedNumbers(1, 10) // the cap still holds
			for n := 1; n <= 5; n++ {
				if got := linkState(t, "a", n); got != "merged" {
					t.Errorf("#%d recorded %q after 20 ticks, want merged", n, got)
				}
			}
		})
	}
}

// With the switch off the branch PR the list keeps warm is not asked: the list records its state,
// and the tick asks only the held links by number. Turned on, the tick asks it too.
func TestPRObservationAsksNoBranchKeyWithTheSwitchOff(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	f.session("a", prLink(1, session.LinkCreated, ""))
	f.pr(1, "h1")
	bk := branchpr.Key{Repo: "o/r", Branch: "feature/x"}
	f.prs[bk] = &branchpr.PR{Number: 9, State: "open", URL: "https://github.com/o/r/pull/9", Head: "h9"}
	rememberBranchAsk("a", "github", "github", bk)
	counts := func() (number, branch int) {
		for _, keys := range f.asked {
			for _, k := range keys {
				if k == bk {
					branch++
				} else if k.Number == 1 {
					number++
				}
			}
		}
		return
	}
	f.ticks(2)
	if number, branch := counts(); number == 0 || branch != 0 {
		t.Fatalf("asked #1 %d times and the branch %d times with the switch off, want #1 only", number, branch)
	}
	f.asked, f.on = nil, true
	f.ticks(1)
	if _, branch := counts(); branch == 0 {
		t.Fatalf("asked %v with the switch on, want the branch key too", f.asked)
	}
}

// A backoff on one provider does not keep the other provider's links from their turn: the
// held Bitbucket links, strongest and newest, wait without taking the places, and the GitHub
// link is read before the backoff ends. Once it ends, the Bitbucket links are asked.
func TestPRObservationAHoldingProviderLeavesTheTurnToTheOther(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	var links []session.WorkItemLink
	for n := 1; n <= 5; n++ {
		links = append(links, session.WorkItemLink{Provider: "bitbucket", Key: "w/r#" + itoa(n), Role: session.LinkCreated,
			At: "2026-11-02T00:00:" + pad2(n) + "Z", State: "open", URL: "https://bitbucket.org/w/r/pull-requests/" + itoa(n)})
		f.prs[branchpr.Key{Repo: "w/r", Number: n}] = &branchpr.PR{Number: n, State: "open", Head: "h"}
	}
	links = append(links, prLink(9, session.LinkCreated, "2026-11-01T00:00:00Z"))
	f.pr(9, "h9").State = "merged"
	f.session("a", links...)
	until := f.now.Add(4 * time.Minute)
	bbAsks := 0
	prFeedbackHolding = func(provider string, now time.Time) bool { return provider == "bitbucket" && now.Before(until) }
	ghLookup := prFeedbackLookup
	var bbKept []branchpr.Key
	prFeedbackPeekAsked = func(provider string, keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR {
		if provider == "bitbucket" {
			bbKept = append(bbKept, keys...)
		}
		return nil
	}
	prFeedbackBBLookup = func(keys []branchpr.Key, now time.Time) (map[branchpr.Key]*branchpr.PR, bool) {
		bbAsks++
		if now.Before(until) {
			return nil, true
		}
		return ghLookup(keys, now)
	}
	f.ticks(2)
	if got := linkState(t, "a", 9); got != "merged" {
		t.Fatalf("GitHub link %q after 2 ticks of a Bitbucket backoff, want merged", got)
	}
	if bbAsks != 0 {
		t.Fatalf("Bitbucket asked %d times while holding", bbAsks)
	}
	// Each tick counts the waiting links' cache entries as asked, so a long backoff keeps them.
	if len(bbKept) != 10 {
		t.Fatalf("PeekAsked got %v over 2 ticks, want the 5 Bitbucket keys each tick", bbKept)
	}
	f.ticks(4)
	if bbAsks == 0 {
		t.Fatal("Bitbucket never asked after its backoff ended")
	}
}

// An ask that found a refresh already in flight is not a turn either: the link it skipped is
// first again on the next tick, not after a full round.
func TestPRObservationAnAskSkippedByARefreshInFlightIsNotATurn(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	c := f.async()
	var links []session.WorkItemLink
	for n := 1; n <= 6; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(n)+"Z"))
		f.pr(n, "h"+itoa(n))
	}
	f.prs[branchpr.Key{Repo: "o/r", Number: 1}].State = "merged" // the oldest: outside the first turn
	f.session("a", links...)
	f.tick() // #2 to #6
	c.skip = 1
	f.tick() // #1 first, but the refresh is in flight
	f.ticks(2)
	if got := linkState(t, "a", 1); got != "merged" {
		t.Fatalf("#1 recorded %q, want merged: the skipped ask should have come back on the next tick", got)
	}
}

// A closed link due for its recheck while its cache holds takes the merge the cache already has
// (a refresh that answered it and failed another key, which started the backoff).
func TestPRObservationAClosedLinkTakesAMergeTheHoldingCacheHas(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	c := f.async()
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	f.pr(1, "h1").State = "closed"
	f.tick() // first sight: the link rests for prClosedRecheck
	f.now = f.now.Add(prClosedRecheck)
	merged := *f.prs[branchpr.Key{Repo: "o/r", Number: 1}]
	merged.State, merged.ObservedAt = "merged", f.now
	c.have[branchpr.Key{Repo: "o/r", Number: 1}] = &merged
	c.holdUntil = f.now.Add(5 * time.Minute)
	f.asked = nil
	f.tick()
	if got := linkState(t, "a", 1); got != "merged" {
		t.Fatalf("link %q, want merged from the holding cache's answer", got)
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked %v while the cache holds", f.asked)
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
	f.on = false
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
	f2.on = false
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

// asyncCache makes the fixture's lookup behave as branchpr's: Lookup answers what an earlier
// refresh stored, and starts a refresh of what it was asked that lands after the call, stamped with
// the time it was sent, and handed to the PR's number entry too when a branch read it; Peek
// answers what is stored. skip > 0 drops that many refreshes, as one already in flight makes
// Lookup do, and reports the ask held. A refresh that asks a failing key stores no answer for it
// and holds the cache for backoff, as branchpr's backoff after a partial failure holds the whole
// cache; the answer lands a second after the ask. wipe drops every answer, as a removed
// connection does.
type asyncCache struct {
	f         *feedbackFixture
	have      map[branchpr.Key]*branchpr.PR
	skip      int
	calls     int
	failing   map[branchpr.Key]bool
	backoff   time.Duration
	holdUntil time.Time
}

func (f *feedbackFixture) async() *asyncCache {
	c := &asyncCache{f: f, have: map[branchpr.Key]*branchpr.PR{}}
	lookup := func(keys []branchpr.Key, now time.Time) (map[branchpr.Key]*branchpr.PR, bool) {
		f.asked = append(f.asked, keys)
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if pr := c.have[k]; pr != nil {
				out[k] = pr
			}
		}
		c.calls++
		if now.Before(c.holdUntil) {
			return out, true
		}
		if c.skip > 0 {
			c.skip--
			return out, true
		}
		for _, k := range keys {
			if c.failing[k] {
				c.holdUntil = now.Add(time.Second + c.backoff)
				continue
			}
			if pr := f.prs[k]; pr != nil {
				cp := *pr
				cp.ObservedAt = now
				c.have[k] = &cp
				if nk := (branchpr.Key{Repo: k.Repo, Number: pr.Number}); k.Branch != "" && c.have[nk] != nil {
					c.have[nk] = &cp
				}
			} else {
				delete(c.have, k) // the provider no longer answers it
			}
		}
		return out, false
	}
	peek := func(keys []branchpr.Key) map[branchpr.Key]*branchpr.PR {
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if pr := c.have[k]; pr != nil {
				out[k] = pr
			}
		}
		return out
	}
	prFeedbackLookup, prFeedbackBBLookup = lookup, lookup
	prFeedbackPeek, prFeedbackBBPeek = peek, peek
	prFeedbackPeekAsked = func(_ string, keys []branchpr.Key, _ time.Time) map[branchpr.Key]*branchpr.PR { return peek(keys) }
	prFeedbackHolding = func(_ string, now time.Time) bool { return now.Before(c.holdUntil) }
	return c
}

func (c *asyncCache) wipe() { clear(c.have) }

// A PR two sessions hold is owned by the stronger holder even on the tick its first answer arrives
// through the weaker holder's ask alone.
func TestPRFeedbackOwnerDoesNotDependOnWhoseTurnAsked(t *testing.T) {
	f := newFeedbackFixture(t)
	f.async()
	var links []session.WorkItemLink
	for n := 1; n <= 6; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(7-n)+"Z"))
		f.pr(n, "h"+itoa(n))
	}
	f.session("a", links...) // #5 is the fifth newest: a asks it on the first tick, not the second
	f.session("b", prLink(5, session.LinkWorking, ""))
	collectPRFeedback(session.ListMetas(), f.now, true) // nothing cached yet: every answer is missing
	for _, w := range collectPRFeedback(session.ListMetas(), f.now.Add(time.Minute), true) {
		if linkNumber(w.linkKey) != 5 {
			continue
		}
		if o := w.owner(); o.name != "a" {
			t.Fatalf("owner %q (holders %+v), want a, the creator", o.name, w.holders)
		}
		return
	}
	t.Fatal("#5 not watched on the tick its first answer arrived")
}

// A link with no state whose only answers were sent before it was made waits for a read of its own,
// and says so once: without the line it looks as if the cache never answered.
func TestPRFeedbackLogsAFirstReadWaitingOnAnswersFromBeforeTheLink(t *testing.T) {
	f := newFeedbackFixture(t)
	linked := f.now.Add(-time.Minute)
	pr := f.pr(1, "h1")
	l := prLink(1, session.LinkWorking, linked.Format(time.RFC3339))
	l.State = ""
	f.session("a", l)
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })
	const line = "only holds answers from before the link was made"
	pr.ObservedAt = linked.Add(time.Second) // a read of the link's own
	collectPRFeedback(session.ListMetas(), f.now, true)
	if strings.Contains(buf.String(), line) {
		t.Fatalf("logged for an answer sent after the link: %q", buf.String())
	}
	pr.ObservedAt = linked.Add(-time.Minute)
	for range 3 {
		collectPRFeedback(session.ListMetas(), f.now, true)
	}
	if n := strings.Count(buf.String(), line); n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, buf.String())
	}
	// The link removed and made anew between two sweeps is a link of its own.
	l.At = linked.Add(30 * time.Second).Format(time.RFC3339)
	f.session("a", l)
	pr.ObservedAt = linked.Add(-time.Minute)
	collectPRFeedback(session.ListMetas(), f.now, true)
	if n := strings.Count(buf.String(), line); n != 2 {
		t.Fatalf("a re-made link logged %d times in all, want 2: %q", n, buf.String())
	}
}

// A PR the cache stops answering leaves the watch, and a notice it still owed goes with it, as
// before: a remembered answer stands in only for a PR nobody asked this tick.
func TestPRFeedbackDropsAPRTheCacheNoLongerAnswers(t *testing.T) {
	f := newFeedbackFixture(t)
	f.async()
	f.session("a", prLink(1, session.LinkCreated, ""))
	failing(f.pr(1, "h1"), "unit")
	f.ready["a"] = false
	f.ticks(3)
	delete(f.prs, branchpr.Key{Repo: "o/r", Number: 1}) // the connection was removed
	f.ticks(3)
	f.ready["a"] = true
	f.ticks(3)
	if len(f.sent) != 0 {
		t.Fatalf("sent %v: a CI failure of a PR the cache dropped was told", f.sent)
	}
}

// The closed recheck counts only once an answer read after it fell due has arrived: a refresh
// that was not started, or has not landed yet, keeps the link in the rotation.
func TestPRObservationClosedRecheckWaitsForAFreshAnswer(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	c := f.async()
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	pr := f.pr(1, "h1")
	pr.State = "closed"
	f.ticks(int(prClosedRecheck / time.Minute))
	if len(f.asked) != 0 {
		t.Fatalf("asked %v before the recheck was due", f.asked)
	}
	pr.State = "open" // reopened while the link rested
	c.skip = 1        // the first recheck's refresh is not started
	f.ticks(3)
	if got := linkState(t, "a", 1); got != "open" {
		t.Fatalf("link state %q after %d asks, want the reopen recorded within 3 ticks", got, len(f.asked))
	}
}

// ownerOf is who owns PR #n of what one collect sees, and the state it was seen in.
func ownerOf(t *testing.T, now time.Time, n int) (owner, state string) {
	t.Helper()
	for _, w := range collectPRFeedback(session.ListMetas(), now, true) {
		if linkNumber(w.linkKey) == n {
			return w.owner().name, w.pr.State
		}
	}
	return "", ""
}

// The answer is shared by every spelling of a PR's key, and by an answer that came through a
// session's branch.
func TestPRFeedbackOwnerSharesAnswersAcrossKeySpellingsAndBranches(t *testing.T) {
	for _, via := range []string{"spelling", "branch"} {
		t.Run(via, func(t *testing.T) {
			f := newFeedbackFixture(t)
			f.async()
			var links []session.WorkItemLink
			for n := 1; n <= 6; n++ {
				l := prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(7-n)+"Z")
				if n == 5 {
					l.Key = "O/R#5"
				}
				links = append(links, l)
				f.pr(n, "h"+itoa(n))
			}
			f.session("a", links...) // a asks #5 on the first tick only
			if via == "spelling" {
				f.session("b", prLink(5, session.LinkWorking, ""))
			} else {
				f.session("b")
				bk := branchpr.Key{Repo: "o/r", Branch: "feature/x"}
				f.prs[bk] = f.prs[branchpr.Key{Repo: "o/r", Number: 5}]
				rememberBranchAsk("b", "github", "github", bk)
			}
			ownerOf(t, f.now, 5)
			if o, _ := ownerOf(t, f.now.Add(time.Minute), 5); o != "a" {
				t.Fatalf("owner %q, want a, the creator", o)
			}
		})
	}
}

// News of a reopen another holder's recheck brought counts for every holder of the closed PR, so
// the stronger one still owns it.
func TestPRFeedbackReopenSeenByOneHolderReachesTheOthers(t *testing.T) {
	f := newFeedbackFixture(t)
	f.async()
	closed := func(role string) session.WorkItemLink {
		l := prLink(5, role, "")
		l.State = "closed"
		return l
	}
	f.session("b", closed(session.LinkWorking))
	pr := f.pr(5, "h5")
	pr.State = "closed"
	ownerOf(t, f.now, 5) // b's first sight
	f.session("a", closed(session.LinkCreated))
	ownerOf(t, f.now.Add(5*time.Minute), 5) // a's first sight: a's recheck falls due 5 minutes after b's
	pr.State = "open"
	for m := 30; m < 35; m++ {
		if o, state := ownerOf(t, f.now.Add(time.Duration(m)*time.Minute), 5); state == "open" {
			if o != "a" {
				t.Fatalf("owner %q at minute %d, want a: the reopen b's recheck saw holds for a too", o, m)
			}
			return
		}
	}
	t.Fatal("the reopen was never seen")
}

// A recheck that saw the PR reopened keeps the link due until that is recorded on it: a write
// that did not happen (collect alone writes nothing) costs a tick, not another rest.
func TestPRObservationReopenStaysDueUntilRecorded(t *testing.T) {
	f := newFeedbackFixture(t)
	f.async()
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	pr := f.pr(1, "h1")
	pr.State = "closed"
	collectPRFeedback(session.ListMetas(), f.now, true)
	pr.State = "open"
	at := f.now.Add(prClosedRecheck)
	for range 3 { // cold cache, then the answer
		collectPRFeedback(session.ListMetas(), at, true)
		at = at.Add(time.Minute)
	}
	f.asked = nil
	collectPRFeedback(session.ListMetas(), at, true)
	if len(f.asked) != 1 {
		t.Fatalf("asked %v, want the reopened link still asked while it reads closed", f.asked)
	}
}

// A closed PR the provider no longer shows is not asked at every turn: a recheck that gets no
// answer gives up after prClosedPatience and rests.
func TestPRObservationClosedRecheckWithoutAnswerRests(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	f.async()
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l) // no PR in the cache: the provider answers "no PR" every time
	f.ticks(120)
	limit := 2 * int((prClosedPatience+time.Minute)/time.Minute)
	if len(f.asked) == 0 || len(f.asked) > limit {
		t.Fatalf("asked %d times in 2 hours, want some and at most %d", len(f.asked), limit)
	}
}

// Close, reopen, close: each close rests a full prClosedRecheck from when it was recorded.
func TestPRObservationEachCloseRestsFromItsOwnStart(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	l := prLink(1, session.LinkCreated, "")
	l.State = "closed"
	f.session("a", l)
	pr := f.pr(1, "h1")
	pr.State, pr.ObservedAt = "open", f.now // reopened before the first sight
	f.ticks(int(prClosedRecheck/time.Minute) + 1)
	if got := linkState(t, "a", 1); got != "open" {
		t.Fatalf("link %q, want the reopen recorded at the first recheck", got)
	}
	f.ticks(int(prClosedRecheck / time.Minute)) // open for a while: read every tick
	pr.State, pr.ObservedAt = "closed", f.now
	f.tick()
	if got := linkState(t, "a", 1); got != "closed" {
		t.Fatalf("link %q, want closed recorded", got)
	}
	f.asked = nil
	f.ticks(int(prClosedRecheck/time.Minute) - 2)
	if len(f.asked) != 0 {
		t.Fatalf("asked %d times within the rest after the second close", len(f.asked))
	}
	f.ticks(3)
	if len(f.asked) == 0 {
		t.Fatal("not rechecked after the rest")
	}
}

// A held PR outside this tick's asks follows what other reads of it keep current: a success that
// only another session's branch read brought clears the CI failure still owed to its owner.
func TestPRFeedbackPRLeftOutOfTheTurnFollowsOtherReads(t *testing.T) {
	f := newFeedbackFixture(t)
	f.async()
	dir := t.TempDir()
	var links []session.WorkItemLink
	for n := 1; n <= 50; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(51-n)+"Z"))
		f.pr(n, "h"+itoa(n))
	}
	session.WriteMeta(session.Meta{Name: "a", Kind: session.KindClaude, Dir: dir, Links: links})
	f.alive["a"] = true
	// b is a's child on a's copy, on #5's branch: it watches, so it never owns #5.
	session.WriteMeta(session.Meta{Name: "b", Kind: session.KindClaude, Dir: dir, OriginSession: "a"})
	f.alive["b"], f.ready["b"] = true, true
	bk := branchpr.Key{Repo: "o/r", Branch: "feature/x"}
	pr := f.prs[branchpr.Key{Repo: "o/r", Number: 5}]
	f.prs[bk] = pr
	rememberBranchAsk("b", "github", "github", bk)
	failing(pr, "unit")
	f.ticks(11) // a asks #5 on ticks 0 and 10 (50 links, 5 a tick): observed failing while a is busy
	pr.Checks, pr.FailingChecks = "success", nil
	f.ready["a"] = true
	f.ticks(6) // only b's branch asks #5 now
	if len(f.sent) != 0 {
		t.Fatalf("sent %v: a failure the PR no longer has was told", f.sent)
	}
}

// A removed connection drops a held PR at once, even one outside this tick's asks.
func TestPRFeedbackDropsAPRLeftOutOfTheTurnWhenTheCacheIsWiped(t *testing.T) {
	f := newFeedbackFixture(t)
	c := f.async()
	var links []session.WorkItemLink
	for n := 1; n <= 50; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(51-n)+"Z"))
		f.pr(n, "h"+itoa(n))
	}
	f.session("a", links...)
	failing(f.prs[branchpr.Key{Repo: "o/r", Number: 5}], "unit")
	f.ready["a"] = false
	f.ticks(11) // a asks #5 on ticks 0 and 10: observed failing while a is busy
	c.wipe()
	clear(f.prs)
	f.ready["a"] = true
	f.ticks(6) // #5 is not asked again before tick 20
	if len(f.sent) != 0 {
		t.Fatalf("sent %v: a CI failure of a PR the cache dropped was told", f.sent)
	}
}

// Of two answers one sweep reads for the same PR, the newer read wins, whichever came first: a
// refresh can land between the branch Lookup and the number Peek.
func TestPRFeedbackSweepKeepsTheNewestReadOfAPR(t *testing.T) {
	f := newFeedbackFixture(t)
	t0 := f.now
	old := &branchpr.PR{Number: 5, State: "open", URL: "https://github.com/o/r/pull/5", Head: "h5", Checks: "failure", ObservedAt: t0}
	newer := *old
	newer.Checks, newer.ObservedAt = "success", t0.Add(time.Second)
	bk := branchpr.Key{Repo: "o/r", Branch: "feature/x"}
	nk := branchpr.Key{Repo: "o/r", Number: 5}
	prFeedbackLookup = func(keys []branchpr.Key, _ time.Time) (map[branchpr.Key]*branchpr.PR, bool) {
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if k == bk {
				out[k] = old // the branch's answer, read before the refresh landed
			}
		}
		return out, false
	}
	prFeedbackPeek = func(keys []branchpr.Key) map[branchpr.Key]*branchpr.PR {
		out := map[branchpr.Key]*branchpr.PR{}
		for _, k := range keys {
			if k == nk {
				out[k] = &newer
			}
		}
		return out
	}
	var links []session.WorkItemLink
	for n := 1; n <= 6; n++ {
		links = append(links, prLink(n, session.LinkCreated, "2026-11-01T00:00:"+pad2(7-n)+"Z"))
	}
	f.session("a", links...)
	f.session("b")
	rememberBranchAsk("b", "github", "github", bk)
	collectPRFeedback(session.ListMetas(), t0, true) // a asks #5 on this tick
	for _, w := range collectPRFeedback(session.ListMetas(), t0.Add(time.Minute), true) {
		if linkNumber(w.linkKey) == 5 {
			if w.pr.Checks != "success" {
				t.Fatalf("checks = %q, want the newer read's success", w.pr.Checks)
			}
			return
		}
	}
	t.Fatal("#5 not watched")
}

// A launch item carries no URL or state, so only its recorded kind says its key is a PR's and not
// an issue's (#5062). The launch PR is read by number from the start, and judged against the time
// the session was made.
func TestPRObservationReadsALaunchItemRecordedAsAPR(t *testing.T) {
	f := newFeedbackFixture(t)
	f.on = false
	var told []string
	old := putPRNotice
	putPRNotice = func(key string, e notice.Event) error { told = append(told, e.SessionName+" "+e.Kind); return nil }
	t.Cleanup(func() { putPRNotice = old; prNoticesSent.Clear() })
	created := f.now.Add(-time.Hour)
	launch := func(name string, n int, kind string) {
		session.WriteMeta(session.Meta{Name: name, Kind: session.KindClaude, Dir: t.TempDir(),
			CreatedAt: created.In(time.FixedZone("JST", 9*3600)).Format(time.RFC3339),
			WorkItem:  &session.WorkItemRef{Provider: "github", Key: "o/r#" + itoa(n), Kind: kind}})
	}
	launch("review", 1, session.ItemKindPR)
	launch("issue", 2, session.ItemKindIssue)
	launch("unknown", 3, "")
	launch("late", 4, session.ItemKindPR) // merged between the launch and the first read
	launch("done", 5, session.ItemKindPR) // merged before the launch
	for n := 1; n <= 5; n++ {
		f.pr(n, "h").ObservedAt = f.now
	}
	// An answer the cache held from before the launch is not the link's first state.
	f.prs[branchpr.Key{Repo: "o/r", Number: 1}].ObservedAt = created.Add(-time.Minute)
	for n, closed := range map[int]time.Time{4: created.Add(time.Minute), 5: created.Add(-time.Minute)} {
		pr := f.prs[branchpr.Key{Repo: "o/r", Number: n}]
		pr.State, pr.ClosedAt = "merged", closed.Format(time.RFC3339)
	}
	f.ticks(2)
	asked := f.askedNumbers(1, 5)
	if asked[1] == 0 || asked[2] != 0 || asked[3] != 0 {
		t.Fatalf("asked %v, want #1 by number and neither the issue nor the unknown item", asked)
	}
	if got := linkState(t, "review", 1); got != "" {
		t.Fatalf("link state = %q from a read sent before the launch", got)
	}
	f.prs[branchpr.Key{Repo: "o/r", Number: 1}].ObservedAt = f.now
	f.tick()
	if got := linkState(t, "review", 1); got != "open" {
		t.Fatalf("link state = %q, want open", got)
	}
	if got := linkState(t, "done", 5); got != "merged" {
		t.Fatalf("done: link state = %q, want merged", got)
	}
	if len(told) != 1 || told[0] != "late "+prMergedNotice {
		t.Fatalf("told %v, want only the merge that happened after its launch", told)
	}
}

// launchOnPR is a session launched from the row of o/r#n an hour before f.now, as the meta holds it:
// no URL and no state.
func (f *feedbackFixture) launchOnPR(name string, n int) {
	f.t.Helper()
	session.WriteMeta(session.Meta{Name: name, Kind: session.KindClaude, Dir: f.t.TempDir(),
		CreatedAt: f.now.Add(-time.Hour).Format(time.RFC3339),
		WorkItem:  &session.WorkItemRef{Provider: "github", Key: "o/r#" + itoa(n), Kind: session.ItemKindPR}})
	f.alive[name], f.ready[name] = true, true
}

// A launch PR's CI failure reaches its session with the member's switch on, before the session is
// on the branch; off, the same read only records.
func TestPRFeedbackTellsALaunchPRsFailureOnlyWithTheSwitchOn(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newFeedbackFixture(t)
		f.on = on
		f.launchOnPR("a", 1)
		pr := f.pr(1, "h1")
		failing(pr, "unit")
		pr.ObservedAt = f.now
		f.ticks(3)
		m, _ := session.ReadMeta("a")
		if m.WorkItemState != "open" || m.WorkItemFacts == nil || m.WorkItemFacts.Checks != "failure" {
			t.Fatalf("on=%v: state %q facts %+v, want the read recorded", on, m.WorkItemState, m.WorkItemFacts)
		}
		if told := len(f.sent) == 1 && strings.HasPrefix(f.sent[0], "a|") && strings.Contains(f.sent[0], "CI failed"); told != on || (!on && len(f.sent) != 0) {
			t.Fatalf("on=%v: sent %v", on, f.sent)
		}
	}
}

// A session launched in a copy already on the PR's branch: the branch cache's answer from before
// the launch is no more the link's first state than the read by number's, for the list poll or for
// the watch. Taken, the merge and the failed check it predates would be told to the new session.
func TestALaunchPRTakesNoBranchReadFromBeforeItsLaunch(t *testing.T) {
	f := newFeedbackFixture(t)
	var told []string
	old := putPRNotice
	putPRNotice = func(key string, e notice.Event) error { told = append(told, e.Kind); return nil }
	oe := prNoticesEngine
	prNoticesEngine = func() *watch.Engine { return f.e }
	t.Cleanup(func() { putPRNotice, prNoticesEngine = old, oe; prNoticesSent.Clear() })
	f.launchOnPR("a", 1)
	bk := branchpr.Key{Repo: "o/r", Branch: "feature/x"}
	early := &branchpr.PR{Number: 1, State: "open", URL: "https://github.com/o/r/pull/1", Head: "h1",
		NodeID: "PR_1", ObservedAt: f.now.Add(-2 * time.Hour)}
	failing(early, "unit")
	f.prs[bk] = early
	rememberBranchAsk("a", "github", "github", bk)
	poll := func(pr *branchpr.PR) {
		m, _ := session.ReadMeta("a")
		recordBranchPRs([]session.Session{{Name: "a", Kind: m.Kind, Dir: m.Dir, PR: pr, Links: session.LinksOf(m)}}, f.now)
	}
	poll(early)
	f.ticks(3)
	if got := linkState(t, "a", 1); got != "" || len(f.sent) != 0 {
		t.Fatalf("state %q sent %v from a read sent before the launch", got, f.sent)
	}
	merged := *early
	merged.State, merged.ClosedAt, merged.ObservedAt = "merged", f.now.Add(-90*time.Minute).Format(time.RFC3339), f.now
	f.prs[bk] = &merged
	poll(&merged)
	f.e.Tick(context.Background())
	if got := linkState(t, "a", 1); got != "merged" || len(told) != 0 {
		t.Fatalf("state %q told %v, want the merge from before the launch recorded as history", got, told)
	}
}
