package sessionx

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func (f *forgeNoticeFixture) wantCloses(step string, n int) {
	f.t.Helper()
	got := 0
	for _, ev := range notice.List() {
		if ev.Kind == prClosedNotice {
			got++
		}
	}
	if got != n {
		f.t.Fatalf("%s: %d close notices, want %d", step, got, n)
	}
}

// A close whose write was lost with the process, followed by one nothing read open: the second is
// told, whether its time is in the read that shows it first or comes later.
func TestAForgeCloseAfterALostOneNothingReadOpenIsTold(t *testing.T) {
	const first = "2026-12-01T00:00:00Z"
	for name, answered := range map[string]string{"previous close's time": first, "no time": "", "no time, first close": ""} {
		for _, then := range []string{"its time at once", "its time later"} {
			t.Run(name+", "+then, func(t *testing.T) {
				bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
					f.hold("a", "open")
					f.row("a", f.pr("open", ""))
					closes := 1
					if name != "no time, first close" {
						f.row("a", f.pr("closed", first))
						f.row("a", f.pr("open", ""))
						closes = 2
					}
					unwritableRecords(t, func() { f.row("a", f.pr("closed", answered)) })
					f.wantCloses("lost close", closes)
					f.restart()
					later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
					if then == "its time later" {
						f.row("a", f.pr("closed", answered))
						f.wantCloses("read without its time", closes)
						f.restart() // what held the close back has to come off disk
					}
					f.row("a", f.pr("closed", later))
					f.watched("a", f.pr("closed", later))
					f.row("a", f.pr("closed", later))
					f.wantCloses("the later close", closes+1)
				})
			})
		}
	}
}

// A link that holds a later close's time, which nothing read open, does not give it to the record
// as the time of the close the record has, which would lose the later one.
func TestAForgeRecallTakesTheCloseTimeOfTheRecordedClose(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, c := range []string{"two links", "a stale read beside the later close"} {
		t.Run(c, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.hold("b", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr("closed", ""))
				// The links read their times after the record was last written.
				past := time.Now().Add(-time.Minute)
				subject := prSubject(f.provider, f.key, f.pr("closed", first))
				if err := os.Chtimes(prCloseIDs.Path(prCloseIDKey(subject)), past, past); err != nil {
					t.Fatal(err)
				}
				link := func(name, closedAt string) {
					UpdateSessionMeta(name, func(m *session.Meta) bool {
						m.Links[0].State = "closed"
						m.Links[0].Facts = &session.PRFacts{ClosedAt: closedAt,
							ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
						return true
					})
				}
				link("b", second)
				if c == "two links" {
					link("a", first)
					f.restart()
					f.poll(prRowsOf(f.pr("closed", second), "a", "b"))
				} else {
					f.restart()
					older, newer := f.pr("closed", first), f.pr("closed", second)
					f.poll(append(prRowsOf(newer, "b"), prRowsOf(older, "a")...))
				}
				f.wantCloses("both closes", 2)
			})
		})
	}
}

// Only the feedback tick reads the reopen, so the engine's cursor never sees it. The next close is
// still told, with a time or without one.
func TestAForgeCloseAfterAReopenOnlyTheTickReadIsToldWithoutTimes(t *testing.T) {
	for _, second := range []string{"no time", "a time"} {
		t.Run(second, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				closedAt := ""
				if second == "a time" {
					closedAt = "2026-12-01T00:00:00Z"
				}
				f.hold("a", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr("closed", ""))
				f.watched("a", f.pr("open", ""))
				f.row("a", f.pr("closed", closedAt))
				f.row("a", f.pr("closed", closedAt))
				f.wantCloses("second close", 2)
				f.restart()
				f.row("a", f.pr("closed", closedAt))
				f.wantCloses("after a restart", 2)
			})
		})
	}
}

// A teller that does not go through the engine reads a close first after a restart. It takes the
// version the engine's cursor holds, so a close the record lost is not told again.
func TestAForgeDirectTellerTakesTheLostVersionFromTheCursor(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for name, answered := range map[string]string{"previous close's time": first, "no time": "", "no time, first close": ""} {
		t.Run(name, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.hold("b", "open") // no row reads b: its link stays open for the direct teller
				f.row("a", f.pr("open", ""))
				closes := 1
				if name != "no time, first close" {
					f.row("a", f.pr("closed", first))
					f.row("a", f.pr("open", ""))
					closes = 2
				}
				unwritableRecords(t, func() { f.row("a", f.pr("closed", answered)) })
				f.wantCloses("lost close", closes)
				f.restart()
				f.watched("b", f.pr("closed", second))
				f.wantCloses("the direct teller", closes)
				f.row("a", f.pr("closed", second))
				f.wantCloses("then the list", closes)
				if m, _ := session.ReadMeta("b"); m.Links[0].State != "closed" {
					t.Fatalf("setup: b's link = %+v, want the direct teller to have recorded it", m.Links[0])
				}
			})
		})
	}
}

// Two closes read by one poll's rows are both told, the older from its row's read.
func TestAForgePollTellsBothClosesItsRowsRead(t *testing.T) {
	const zeroth, first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z", "2026-12-01T02:00:00Z"
	for _, c := range []struct {
		name          string
		before        bool // a close told before the reopen
		older         string
		linkedBetween bool // a's link was made after the older close
		want          int
	}{
		{name: "both new", older: first, want: 2},
		{name: "after an earlier close", before: true, older: first, want: 3},
		{name: "the older one told before", before: true, older: zeroth, want: 2},
		{name: "the older one before the link", older: first, linkedBetween: true, want: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.hold("b", "open")
				f.row("a", f.pr("open", ""))
				if c.before {
					f.row("a", f.pr("closed", zeroth))
					f.row("a", f.pr("open", ""))
				}
				if c.linkedBetween {
					UpdateSessionMeta("a", func(m *session.Meta) bool {
						m.Links[0].At = "2026-12-01T01:30:00Z"
						return true
					})
				}
				older, newer := f.pr("closed", c.older), f.pr("closed", second)
				rows := append(prRowsOf(newer, "b"), prRowsOf(older, "a")...)
				f.poll(rows)
				f.poll(rows)
				f.wantCloses("the poll", c.want)
				// The same after a restart, rows the other way round.
				f.restart()
				slices.Reverse(rows)
				f.poll(rows)
				f.wantCloses("after a restart", c.want)
			})
		})
	}
}

// A merge and the close before it, read by one poll, are each told as what they were.
func TestAForgePollTellsAMergeAfterAClose(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.hold("b", "open")
		f.row("a", f.pr("open", ""))
		older, newer := f.pr("closed", "2026-12-01T01:00:00Z"), f.pr("merged", "2026-12-01T02:00:00Z")
		f.poll(append(prRowsOf(newer, "b"), prRowsOf(older, "a")...))
		var kinds []string
		for _, ev := range notice.List() {
			kinds = append(kinds, ev.Kind)
		}
		slices.Sort(kinds)
		if !slices.Equal(kinds, []string{prClosedNotice, prMergedNotice}) {
			t.Fatalf("notices %v, want the close and the merge", kinds)
		}
	})
}

// Bitbucket names no close time, so the mark of the reopen is all that tells a second close whose
// reopen only the tick read. A later update to the closed PR is no news.
func TestABitbucketCloseAfterAReopenOnlyTheTickReadIsTold(t *testing.T) {
	f, _, restart, _ := brokenWatchFixture(t)
	const url = "https://bitbucket.org/w/r/pull-requests/7"
	session.WriteMeta(session.Meta{Name: "a", Dir: "/wt/a", Kind: session.KindClaude, Links: []session.WorkItemLink{
		{Provider: "bitbucket", Key: "w/r#7", Role: session.LinkWorking, State: "open", URL: url}}})
	read := func(state, updated string) *branchpr.PR {
		return &branchpr.PR{Number: 7, State: state, URL: url, ClosedAt: updated, Head: "h1", ObservedAt: time.Now()}
	}
	row := func(state, updated string) { f.poll(prRowsOf(read(state, updated), "a")) }
	want := func(step string, n int) {
		t.Helper()
		got := 0
		for _, sent := range *f.sent {
			if sent.ev.Kind == prClosedNotice {
				got++
			}
		}
		if got != n {
			t.Fatalf("%s: %d close notices, want %d", step, got, n)
		}
	}
	row("open", "")
	row("closed", "2026-12-01T00:00:00Z")
	row("closed", "2026-12-01T00:30:00Z")
	want("one close", 1)
	recordWatchedLinkStates([]*prWatched{{provider: "bitbucket", linkKey: "w/r#7", pr: read("open", ""),
		holders: []prHolder{{name: "a", role: session.LinkWorking}}}}, time.Now())
	row("closed", "2026-12-01T01:00:00Z")
	want("second close", 2)
	restart()
	row("closed", "2026-12-01T02:00:00Z")
	want("a later update", 2)
}
