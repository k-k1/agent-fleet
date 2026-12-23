package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// unreachedLayouts are the two ways a stopped member escapes the look-up made before a pass's
// first page, with n such members ahead of a running one in a list of memoAnswerListPages pages of
// one row.
type unreachedLayout struct {
	name    string
	members int
	stale   bool // the record still says running
}

func unreachedLayouts(pages int) []unreachedLayout {
	return []unreachedLayout{
		{"record still running", 2*pages + 1, true},
		{"past the look-up's bound", 3*pages + 1, false},
	}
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
	for _, layout := range unreachedLayouts(memoAnswerListPages) {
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
				for ; ticks < 8 && e.delivery(da.ID).AnswerClass == ""; ticks++ {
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
	for _, layout := range unreachedLayouts(memoPRSnapshotListPages) {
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
				for ; ticks < 8 && e.delivery(da.ID).PRState == ""; ticks++ {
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

// The place is reached on every other tick, and the head between, whatever the head reads: a new
// row ahead of the unreached stopped members on every tick does not keep a walk at the head (#5088).
func TestMemoPRSnapshotRotationGoesOnWhileTheHeadGivesReads(t *testing.T) {
	saved := memoPRSnapshotsListed
	memoPRSnapshotsListed = 1
	t.Cleanup(func() { memoPRSnapshotsListed = saved })
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		now := time.Now()
		agent, q, da, _ := e.prChain("clean", now.Add(-time.Minute))
		agent.setPRs(true, func(memoPRSnapshotRequest) (int, any) { return http.StatusOK, prAnswer("merged") })
		c := e.queueAgentFor("c", "running")
		c.setPRs(true, func(memoPRSnapshotRequest) (int, any) { return http.StatusOK, prAnswer("open") })
		fresh := e.otherMemberChains(q, "c", 1, now.Add(-time.Minute), "")[0]
		views, stopped := e.stoppedMembers(q, memoPRSnapshotListPages+1, 1, now.Add(-time.Minute), "")
		e.recordRunning()
		// The stopped rows were read while their members ran; a's was tried after them.
		for _, id := range stopped {
			e.setPRTried(id, store.DeliveryTS(now.Add(-2*time.Hour)))
		}
		e.setPRTried(da.ID, store.DeliveryTS(now.Add(-time.Hour)))
		r := e.runner()
		for tick := 0; tick < 4 && e.delivery(da.ID).PRState == ""; tick++ {
			e.setPRTried(fresh, "") // one more row never tried
			r.collectPRSnapshots(context.Background(), views(), now)
		}
		if got := e.delivery(da.ID); got.PRState != store.PRStateMerged {
			t.Fatalf("the row behind the unreached members: %+v", got)
		}
	})
}

// cutRuntime runs cut on its State call.
type cutRuntime struct {
	stubRuntime
	cut func()
}

func (c cutRuntime) State(ctx context.Context) string {
	c.cut()
	return c.stubRuntime.State(ctx)
}

func (e *deliveryEnv) wrapRuntimeOf(member string, cut func()) {
	e.mgr.mu.Lock()
	defer e.mgr.mu.Unlock()
	c := e.mgr.rts[e.members[member]]
	c.rt = cutRuntime{stubRuntime: c.rt.(stubRuntime), cut: cut}
	e.mgr.rts[e.members[member]] = c
}

// The budget runs out on the last row of a short page, behind an unreached member that used it up:
// the walk has not reached the end, and the next tick starts past the member and reads the row.
func TestMemoRowCutByTheBudgetIsWalkedAgain(t *testing.T) {
	for _, pass := range []string{"PR snapshot", "answer"} {
		t.Run(pass, func(t *testing.T) {
			eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
				now := time.Now()
				var agent *fakeQueueAgent
				var q string
				var da store.MemoDelivery
				prState := ""
				if pass == "answer" {
					agent, q, da, _ = e.noPRChain(now.Add(-time.Minute))
					agent.setAnswer("q-a", transcriptReply("idle", true, "Done: behind the slow one"))
					prState = store.PRStateNone
				} else {
					agent, q, da, _ = e.prChain("clean", now.Add(-time.Minute))
					agent.setPRs(true, func(memoPRSnapshotRequest) (int, any) { return http.StatusOK, prAnswer("merged") })
				}
				e.stoppedMembers(q, 1, 1, now.Add(-time.Minute), prState)
				e.recordRunning()
				slow := false // the stopped member was walked in this tick
				var cancel context.CancelFunc
				e.wrapRuntimeOf("stopped0", func() { slow = true })
				e.wrapRuntimeOf("a", func() {
					if slow {
						cancel()
					}
				})
				r := e.runner()
				decided := func() bool {
					got := e.delivery(da.ID)
					return got.PRState == store.PRStateMerged || got.AnswerClass == store.AnswerDone
				}
				for tick := 0; tick < 2 && !decided(); tick++ {
					var ctx context.Context
					ctx, cancel = context.WithCancel(context.Background())
					slow = false
					if pass == "answer" {
						r.collectAnswers(ctx, map[string]*memoMemberView{}, now)
					} else {
						r.collectPRSnapshots(ctx, map[string]*memoMemberView{}, now)
					}
					cancel()
					if tick == 0 && decided() {
						t.Fatal("the row was read in the tick whose budget was to run out")
					}
				}
				if !decided() {
					t.Fatalf("the row behind the slow member: %+v", e.delivery(da.ID))
				}
			})
		})
	}
}

// With no row left unstamped before it, a row whose view the budget cut off is stamped as before:
// a silent Agent behind a new row on every tick must still move to the back of the list.
func TestMemoAnswerCutRowBehindAReadOneIsStamped(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		now := time.Now()
		_, q, da, _ := e.noPRChain(now.Add(-time.Minute))
		c := e.queueAgentFor("c", "running")
		c.setAnswer("q-c", namedReply("q-c", "Done: read first"))
		first := e.otherMemberChains(q, "c", 1, now.Add(-time.Minute), store.PRStateNone)[0] // older than a's
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		e.wrapRuntimeOf("a", cancel)
		e.runner().collectAnswers(ctx, map[string]*memoMemberView{}, now)
		if got := e.delivery(first); got.AnswerClass != store.AnswerDone {
			t.Fatalf("the row ahead was not read, so the test proves nothing: %+v", got)
		}
		if got := e.delivery(da.ID); got.AnswerTriedAt == "" {
			t.Fatal("the row the budget cut off was left unstamped")
		}
	})
}

// failedWaitedList fails the waited-for list and counts the history list's reads.
type failedWaitedList struct {
	store.Store
	history *int
}

func (s failedWaitedList) ListAnswersDue(ctx context.Context, since, before string, waited bool, after *store.MemoDelivery, except []string, member string, limit int) ([]store.MemoDelivery, error) {
	if waited {
		return nil, errors.New("list failed")
	}
	*s.history++
	return s.Store.ListAnswersDue(ctx, since, before, waited, after, except, member, limit)
}

// A failed list ends the answer pass: the history list is not read ahead of the waited-for one.
func TestMemoAnswerFailedListEndsThePass(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		now := time.Now()
		e.noPRChain(now.Add(-time.Minute))
		history := 0
		e.mgr.store = failedWaitedList{Store: e.mgr.store, history: &history}
		e.runner().collectAnswers(context.Background(), map[string]*memoMemberView{}, now)
		if history != 0 {
			t.Fatalf("the history list was read %d times after the waited-for one failed", history)
		}
	})
}

func (e *deliveryEnv) setPRTried(id, at string) {
	e.t.Helper()
	if _, err := e.st.DB().ExecContext(context.Background(), `UPDATE memo_delivery SET pr_tried_at=? WHERE id=?`, at, id); err != nil {
		e.t.Fatal(err)
	}
}

func TestMemoResumeKeep(t *testing.T) {
	row := func(id, tried string) *store.MemoDelivery { return &store.MemoDelivery{ID: id, AnswerTriedAt: tried} }
	const began, stamp = "2026-01-01T00:00:00.000000Z", "2026-01-01T00:05:00.000000Z"
	mid := func() memoResume { return memoResume{after: row("p", ""), began: began} }
	from := row("p", "")
	for _, tc := range []struct {
		name string
		p    memoResume
		walk memoWalk
		want string // the next walk's row, "" for the head
		kept string // the place, "" for no rotation
	}{
		{"a blocked walk from the head starts a rotation", memoResume{}, memoWalk{last: row("x", ""), skipped: true}, "x", "x"},
		{"a walk that left nothing behind starts none", memoResume{}, memoWalk{last: row("x", "")}, "", ""},
		{"a walk that got nowhere starts none", memoResume{}, memoWalk{skipped: true}, "", ""},
		{"a walk to the end drops the place", mid(), memoWalk{from: from, last: row("x", ""), ended: true}, "", ""},
		{"after a walk from the place comes the head's turn", mid(), memoWalk{from: from, last: row("x", "")}, "", "x"},
		{"after the head comes the place, which it did not move", mid(), memoWalk{last: row("x", ""), skipped: true}, "p", "p"},
		{"a walk from the place that got nowhere keeps it", mid(), memoWalk{from: from}, "", "p"},
		{"a row stamped before the rotation is not its end", mid(), memoWalk{from: from, last: row("x", "2025-12-31T23:00:00.000000Z")}, "", "x"},
		{"a row stamped since the rotation began ends it", mid(), memoWalk{from: from, last: row("x", began)}, "", ""},
	} {
		id := func(d *store.MemoDelivery) string {
			if d == nil {
				return ""
			}
			return d.ID
		}
		p := tc.p
		p.keep(tc.walk, stamp, func(d store.MemoDelivery) string { return d.AnswerTriedAt })
		if got := id(p.from()); got != tc.want {
			t.Errorf("%s: the next walk starts past %q, want %q", tc.name, got, tc.want)
		}
		if got := id(p.after); got != tc.kept {
			t.Errorf("%s: place %q, want %q", tc.name, got, tc.kept)
		}
	}
}

// A row the budget ran out on is walked again, unless the walk got past nothing else.
func TestMemoWalkPast(t *testing.T) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	var w memoWalk
	if !w.past(done, store.MemoDelivery{ID: "first"}) || w.past(done, store.MemoDelivery{ID: "cut"}) || w.last.ID != "first" {
		t.Fatalf("after two rows with no budget left: %+v", w.last)
	}
	if !w.past(context.Background(), store.MemoDelivery{ID: "handled"}) || w.last.ID != "handled" {
		t.Fatalf("after a handled row: %+v", w.last)
	}
}
