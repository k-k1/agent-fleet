package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// unreachedLayouts are the two ways a stopped member escapes the look-up made before a pass's
// first page, with n such members ahead of a running one in a list of memoAnswerListPages pages of
// one row.
var unreachedLayouts = []struct {
	name    string
	members int
	stale   bool // the record still says running
}{
	{"record still running", 2*memoAnswerListPages + 1, true},
	{"past the look-up's bound", 3*memoAnswerListPages + 1, false},
}

func (e *deliveryEnv) recordRunning() {
	e.t.Helper()
	if _, err := e.st.DB().ExecContext(context.Background(), `UPDATE workspace SET state='running' WHERE state='stopped'`); err != nil {
		e.t.Fatal(err)
	}
}

// Stopped members the look-up does not leave out fill every page of a tick. The next ticks go on
// from where it stopped, so the running member's row behind them is read, and the place is dropped
// once the list ends (#5088).
func TestMemoAnswerUnreachedStoppedMembersArePassed(t *testing.T) {
	saved := memoAnswersListed
	memoAnswersListed = 1
	t.Cleanup(func() { memoAnswersListed = saved })
	for _, layout := range unreachedLayouts {
		t.Run(layout.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				agent, q, da, _ := e.noPRChain(now.Add(-time.Minute))
				agent.setAnswer("q-a", transcriptReply("idle", true, "Done: behind the unreached"))
				views, stopped := e.stoppedMembers(q, layout.members, 1, now.Add(-time.Minute), store.PRStateNone)
				if layout.stale {
					e.recordRunning()
				}
				r := e.runner()
				ticks := 0
				for ; ticks < 5 && e.delivery(da.ID).AnswerClass == ""; ticks++ {
					r.collectAnswers(context.Background(), views(), now)
				}
				if got := e.delivery(da.ID); got.AnswerClass != store.AnswerDone {
					t.Fatalf("the running member's row after %d ticks: %q %q", ticks, got.AnswerHead, got.AnswerClass)
				}
				if ticks < 2 {
					t.Fatalf("read in tick %d, so the members did not fill the pages", ticks)
				}
				if r.answerPlace.after != nil {
					t.Fatal("the place was kept past the end of the list")
				}
				for _, id := range stopped {
					if got := e.delivery(id); got.AnswerTriedAt != "" || got.AnswerClass != "" {
						t.Fatalf("a stopped workspace's row was stamped or read: %+v", got)
					}
				}
			})
		})
	}
}

func TestMemoPRSnapshotUnreachedStoppedMembersArePassed(t *testing.T) {
	saved := memoPRSnapshotsListed
	memoPRSnapshotsListed = 1
	t.Cleanup(func() { memoPRSnapshotsListed = saved })
	for _, layout := range unreachedLayouts {
		t.Run(layout.name, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				agent, q, da, _ := e.prChain("clean", now.Add(-time.Minute))
				agent.setPRs(true, func(memoPRSnapshotRequest) (int, any) { return http.StatusOK, prAnswer("merged") })
				views, stopped := e.stoppedMembers(q, layout.members, 1, now.Add(-time.Minute), "")
				if layout.stale {
					e.recordRunning()
				}
				r := e.runner()
				ticks := 0
				for ; ticks < 5 && e.delivery(da.ID).PRState == ""; ticks++ {
					r.collectPRSnapshots(context.Background(), views(), now)
				}
				if got := e.delivery(da.ID); got.PRState != store.PRStateMerged {
					t.Fatalf("the running member's snapshot after %d ticks: %+v", ticks, got)
				}
				if ticks < 2 {
					t.Fatalf("read in tick %d, so the members did not fill the pages", ticks)
				}
				if r.prPlace.after != nil {
					t.Fatal("the place was kept past the end of the list")
				}
				for _, id := range stopped {
					if got := e.delivery(id); got.PRTriedAt != "" || got.PRState != "" {
						t.Fatalf("a stopped workspace's snapshot was stamped or read: %+v", got)
					}
				}
			})
		})
	}
}

func TestMemoResumeKeep(t *testing.T) {
	row := func(id, tried string) *store.MemoDelivery { return &store.MemoDelivery{ID: id, AnswerTriedAt: tried} }
	const began, stamp = "2026-01-01T00:00:00.000000Z", "2026-01-01T00:05:00.000000Z"
	mid := func() memoResume { return memoResume{after: row("p", ""), began: began} }
	for _, tc := range []struct {
		name  string
		from  memoResume
		walk  memoWalk
		reads int
		want  string // the row's id, "" for the head
	}{
		{"a blocked walk from the head leaves its place", memoResume{}, memoWalk{last: row("x", "")}, 0, "x"},
		{"a head that gives reads is where the next tick starts", memoResume{}, memoWalk{last: row("x", "")}, 1, ""},
		{"a walk to the end drops the place", mid(), memoWalk{last: row("x", ""), ended: true}, 0, ""},
		{"a walk past the place goes on, reads or not", mid(), memoWalk{last: row("x", "")}, 3, "x"},
		{"a walk that got nowhere keeps the place", mid(), memoWalk{}, 0, "p"},
		{"a row stamped before the walk left the head is not its end", mid(), memoWalk{last: row("x", "2025-12-31T23:00:00.000000Z")}, 0, "x"},
		{"a row stamped since the walk left the head ends it", mid(), memoWalk{last: row("x", began)}, 0, ""},
	} {
		p := tc.from
		p.keep(tc.walk, tc.reads, stamp, func(d store.MemoDelivery) string { return d.AnswerTriedAt })
		got := ""
		if p.after != nil {
			got = p.after.ID
		}
		if got != tc.want {
			t.Errorf("%s: place %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A row the budget ran out on is walked again, unless the walk got past nothing else.
func TestMemoWalkPast(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	var w memoWalk
	w.past(done, store.MemoDelivery{ID: "first"})
	w.past(done, store.MemoDelivery{ID: "cut"})
	if w.last == nil || w.last.ID != "first" {
		t.Fatalf("after two rows with no budget left: %+v", w.last)
	}
	w.past(context.Background(), store.MemoDelivery{ID: "handled"})
	if w.last.ID != "handled" {
		t.Fatalf("after a handled row: %+v", w.last)
	}
}
