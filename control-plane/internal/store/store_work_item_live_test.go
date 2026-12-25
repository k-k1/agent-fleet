package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

type liveFixture struct {
	t       *testing.T
	st      *SQL
	mid     string
	dialect string // "sqlite" or "postgres"
}

const livePR = "acme/web#7"

func (f liveFixture) row(id, query, kind, key string, readAt time.Time) WorkItem {
	return WorkItem{ID: id, MembershipID: f.mid, QueryID: query, Provider: "github", Kind: kind,
		Key: key, Title: "listed", State: "open", Checks: `{"state":"pending","total":19,"failed":0,"pending":11}`,
		Mergeable: "unknown", FetchedAt: "2026-11-29T07:00:00Z", ReadAt: readAt}
}

func (f liveFixture) replace(query string, rows ...WorkItem) {
	f.t.Helper()
	if err := f.st.ReplaceWorkItems(context.Background(), f.mid, []string{query}, rows); err != nil {
		f.t.Fatal(err)
	}
}

func (f liveFixture) live(title string, at time.Time) int64 {
	f.t.Helper()
	n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
		WorkItemLive{Title: title, State: "open", Checks: `{"state":"pending","total":19,"failed":0,"pending":8}`, Mergeable: "clean"}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f liveFixture) byQuery() map[string]WorkItem {
	f.t.Helper()
	items, err := f.st.ListWorkItems(context.Background(), f.mid)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]WorkItem{}
	for _, it := range items {
		out[it.QueryID+" "+it.Key] = it
	}
	return out
}

func eachLiveFixture(t *testing.T, fn func(t *testing.T, f liveFixture)) {
	for name, st := range ssmStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			ident, _ := st.UpsertIdentity(ctx, "a@example.com", "a-example-com", "")
			mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			fn(t, liveFixture{t: t, st: st, mid: mem.ID, dialect: name})
		})
	}
}

var t0 = time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)

// #5501: a pull request panel's live read updates every cached row of that pull request, the
// later of two live reads wins whatever order they land in, and a list refresh whose provider read
// began before the live read keeps the live columns, on SQLite and (when AF_TEST_DATABASE_URL is
// set) Postgres.
func TestWorkItemLiveRead(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		f.replace("q1", f.row("a", "q1", "pr", livePR, t0), f.row("b", "q1", "issue", "acme/web#8", t0))
		f.replace("q2", f.row("c", "q2", "pr", livePR, t0))

		tLive := t0.Add(time.Minute)
		if n := f.live("live", tLive); n != 2 {
			t.Fatalf("live write changed %d rows, want both rows of the pull request", n)
		}
		got := f.byQuery()
		for _, k := range []string{"q1 " + livePR, "q2 " + livePR} {
			if w := got[k]; w.Title != "live" || w.Mergeable != "clean" || w.ObservedAt != LiveTS(tLive) {
				t.Errorf("%s after the live write = %+v", k, w)
			}
		}
		if w := got["q1 acme/web#8"]; w.Title != "listed" || w.ObservedAt != LiveTS(t0) {
			t.Errorf("another item was written: %+v", w)
		}
		if n := f.live("older", tLive.Add(-time.Nanosecond)); n != 0 {
			t.Fatalf("an older live read changed %d rows", n)
		}
		if n, _ := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", "acme/web#9", WorkItemLive{Title: "x"}, tLive.Add(time.Second)); n != 0 {
			t.Fatalf("a live read of an uncached key changed %d rows", n)
		}

		// A refresh that asked the provider before the live read keeps the live columns and stamp.
		f.replace("q1", f.row("d", "q1", "pr", livePR, tLive.Add(-time.Second)))
		if w := f.byQuery()["q1 "+livePR]; w.Title != "live" || w.Mergeable != "clean" || w.ObservedAt != LiveTS(tLive) {
			t.Errorf("an older refresh put its read back: %+v", w)
		}
		// One that asked after it replaces them and stamps its own time.
		tList := tLive.Add(time.Second)
		f.replace("q2", f.row("e", "q2", "pr", livePR, tList))
		if w := f.byQuery()["q2 "+livePR]; w.Title != "listed" || w.Mergeable != "unknown" || w.ObservedAt != LiveTS(tList) {
			t.Errorf("a newer refresh did not replace the live read: %+v", w)
		}
		// A live read that began before that refresh, answering late, changes nothing on its row.
		f.live("late", tLive.Add(time.Millisecond))
		if w := f.byQuery()["q2 "+livePR]; w.Title != "listed" {
			t.Errorf("a late live read overwrote a newer refresh: %+v", w)
		}
	})
}

// A refresh batch older than one already committed does not put its pull request columns back,
// and a row without ReadAt is stored as listed even next to rows with one.
func TestWorkItemObservedOrder(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		newer := f.row("n", "q1", "pr", livePR, t0.Add(2*time.Minute))
		newer.Title = "newer refresh"
		f.replace("q1", newer)
		f.replace("q2", f.row("o", "q2", "pr", livePR, t0.Add(time.Minute)))
		if w := f.byQuery()["q2 "+livePR]; w.Title != "newer refresh" || w.ObservedAt != LiveTS(t0.Add(2*time.Minute)) {
			t.Errorf("an older batch put its read back over a newer refresh: %+v", w)
		}

		// The repository's spelling changed between the cached row and the refresh: the newer read
		// still carries over (keys compared without case, as the live write matches them).
		renamed := f.row("r", "q4", "pr", "Acme/Web#7", t0.Add(time.Minute))
		f.replace("q4", renamed)
		if w := f.byQuery()["q4 Acme/Web#7"]; w.Title != "newer refresh" {
			t.Errorf("a case-only rename lost the newer read: %+v", w)
		}

		f.replace("q3", f.row("z", "q3", "pr", livePR, time.Time{}), f.row("y", "q3", "pr", "acme/web#1", t0))
		if w := f.byQuery()["q3 "+livePR]; w.Title != "listed" || w.ObservedAt != "" {
			t.Errorf("a row without ReadAt took a newer read: %+v", w)
		}

	})
}

// A live write that arrives while a refresh is between its read of the newer rows and its delete
// waits for the refresh and then lands on the new rows. Without the membership lock, Postgres
// (READ COMMITTED) commits it in that gap and the refresh deletes it and re-inserts the older read.
func TestWorkItemLiveWriteDuringRefresh(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		f.replace("q1", f.row("a", "q1", "pr", livePR, t0))
		done := make(chan liveResult, 1)
		replaceWorkItemsTestHook = func(tx *sqlTx) {
			replaceWorkItemsTestHook = nil
			go func() {
				n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
					WorkItemLive{Title: "live", State: "open", Mergeable: "clean"}, t0.Add(2*time.Minute))
				done <- liveResult{n, err}
			}()
			f.waitForTheLiveWrite(tx, done)
		}
		t.Cleanup(func() { replaceWorkItemsTestHook = nil })
		f.replace("q1", f.row("b", "q1", "pr", livePR, t0.Add(time.Minute)))
		var r liveResult
		select {
		case r = <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the live write never finished")
		}
		if r.err != nil || r.n != 1 {
			t.Fatalf("live write: %d rows, err %v; want the refreshed row", r.n, r.err)
		}
		if w := f.byQuery()["q1 "+livePR]; w.Title != "live" || w.Mergeable != "clean" {
			t.Errorf("the live write was lost to the refresh: %+v", w)
		}
	})
}

type liveResult struct {
	n   int64
	err error
}

// waitForTheLiveWrite returns once the concurrent live write is either blocked behind the refresh
// or finished (which, without the lock, is the failure the test catches). On Postgres it watches
// for a backend the refresh's transaction blocks, so a slow host cannot let the write start only after the
// refresh and pass without the lock; SQLite's single connection serialises the write on the pool,
// which cannot be observed, so a pause stands in.
func (f liveFixture) waitForTheLiveWrite(tx *sqlTx, done <-chan liveResult) {
	f.t.Helper()
	if f.dialect != "postgres" {
		time.Sleep(300 * time.Millisecond)
		return
	}
	// Only a backend the refresh's own transaction blocks counts: another test's lock wait in the
	// same database must not stand in for this write.
	var refresh int
	if err := tx.QueryRowContext(context.Background(), `SELECT pg_backend_pid()`).Scan(&refresh); err != nil {
		f.t.Errorf("pg_backend_pid: %v", err)
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(done) > 0 {
			return
		}
		var waiting int
		if err := f.st.db.QueryRowContext(context.Background(),
			`SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))`, refresh).Scan(&waiting); err != nil {
			f.t.Errorf("pg_stat_activity: %v", err)
			return
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Error("the live write neither blocked nor finished")
}

// LiveTS must sort as time does: RFC3339Nano would not (it trims trailing zeros).
func TestLiveTSSortsAsTime(t *testing.T) {
	a := time.Date(2026, 11, 29, 7, 0, 5, 100_000_000, time.UTC)
	b := a.Add(20 * time.Millisecond)
	if !(LiveTS(a) < LiveTS(b)) {
		t.Fatalf("%s !< %s", LiveTS(a), LiveTS(b))
	}
	if LiveTS(a.In(time.FixedZone("JST", 9*3600))) != LiveTS(a) {
		t.Fatal("LiveTS depends on the zone")
	}
}

// #5513: a work item writer that waits while DeleteMembership runs finds the membership gone when
// the delete commits and writes nothing, in particular no generation row for the deleted
// membership. Before the writers locked the membership row they waited on the generation row the
// delete removed, then inserted it again.
func TestWorkItemWriterAfterDeleteMembership(t *testing.T) {
	writers := map[string]func(f liveFixture) liveResult{
		"live": func(f liveFixture) liveResult {
			n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "live", State: "open"}, t0.Add(time.Hour))
			return liveResult{n, err}
		},
		"refresh": func(f liveFixture) liveResult {
			return liveResult{0, f.st.ReplaceWorkItems(context.Background(), f.mid, []string{"q1"},
				[]WorkItem{f.row("z", "q1", "pr", livePR, t0.Add(time.Hour))})}
		},
		"refresh-at": func(f liveFixture) liveResult {
			return liveResult{0, f.st.ReplaceWorkItemsAt(context.Background(), f.mid, []string{"q1"},
				[]WorkItem{f.row("z", "q1", "pr", livePR, t0.Add(time.Hour))}, 0)}
		},
		"bump": func(f liveFixture) liveResult {
			return liveResult{0, f.st.BumpWorkItemCommentGen(context.Background(), f.mid)}
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			eachLiveFixture(t, func(t *testing.T, f liveFixture) {
				ctx := context.Background()
				f.replace("q1", f.row("a", "q1", "pr", livePR, t0))
				if err := f.st.BumpWorkItemCommentGen(ctx, f.mid); err != nil {
					t.Fatal(err)
				}
				del, err := f.st.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer del.Rollback()
				if err := f.st.deleteMembershipTx(ctx, del, f.mid); err != nil {
					t.Fatal(err)
				}
				done := make(chan liveResult, 1)
				go func() { done <- write(f) }()
				f.waitForTheLiveWrite(del, done)
				if err := del.Commit(); err != nil {
					t.Fatal(err)
				}
				select {
				case r := <-done:
					if r.err != nil || r.n != 0 {
						t.Fatalf("writer after the delete: %d rows, err %v; want nothing written", r.n, r.err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the writer never finished")
				}
				for _, tbl := range []string{"work_item_comment_gen", "work_item_cache"} {
					var n int
					if err := f.st.db.QueryRowContext(ctx,
						`SELECT COUNT(*) FROM `+tbl+` WHERE membership_id=?`, f.mid).Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n != 0 {
						t.Errorf("%s has %d row(s) for the deleted membership", tbl, n)
					}
				}
			})
		})
	}
}

// #5511: a list refresh that began earlier than the one a query holds is skipped for that query
// even when it commits later, in both ways the old code lost: it put back a row the newer result
// dropped, and it deleted a row the newer result added to a query the older one found empty. The
// skipped query keeps its stamp, and the batch's other queries are still replaced.
func TestWorkItemOlderBatchCommittingLater(t *testing.T) {
	cases := map[string]struct {
		newer, older []string // item keys each batch found in q1
		want         []string
	}{
		"newer dropped a row": {newer: []string{"acme/web#2"}, older: []string{"acme/web#1", "acme/web#2"}, want: []string{"acme/web#2"}},
		"newer added a row":   {newer: []string{"acme/web#1"}, older: nil, want: []string{"acme/web#1"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			eachLiveFixture(t, func(t *testing.T, f liveFixture) {
				ctx := context.Background()
				for _, id := range []string{"q1", "q2"} {
					if err := f.st.CreateWorkItemQuery(ctx, WorkItemQuery{ID: id, MembershipID: f.mid, Provider: "github", Enabled: true, CreatedAt: NowTS()}); err != nil {
						t.Fatal(err)
					}
				}
				batch := func(at time.Time, q1 []string, total int) []string {
					var items []WorkItem
					for i, k := range q1 {
						items = append(items, f.row(fmt.Sprintf("%s-%d", at.Format("150405"), i), "q1", "issue", k, at))
					}
					items = append(items, f.row("o"+at.Format("150405"), "q2", "issue", "acme/web#9", at))
					fetch := map[string]WorkItemFetch{}
					for _, id := range []string{"q1", "q2"} {
						fetch[id] = WorkItemFetch{FetchedAt: LiveTS(at), MatchTotal: total}
					}
					got, err := f.st.ReplaceWorkItemBatch(ctx, f.mid, []string{"q1", "q2"}, items, WorkItemBatch{At: at, Fetch: fetch}, nil)
					if err != nil {
						t.Fatal(err)
					}
					return got
				}
				older, newer := t0, t0.Add(time.Minute)
				if got := batch(newer, c.newer, 7); len(got) != 2 {
					t.Fatalf("the first batch replaced %v", got)
				}
				// The older batch lands second, as when its provider read was slow.
				if got := batch(older, c.older, 3); len(got) != 0 {
					t.Fatalf("the older batch replaced %v, want nothing", got)
				}
				var keys []string
				for _, w := range f.byQuery() {
					if w.QueryID == "q1" {
						keys = append(keys, w.Key)
					}
				}
				sort.Strings(keys)
				if strings.Join(keys, ",") != strings.Join(c.want, ",") {
					t.Errorf("q1 holds %v after the older batch, want %v", keys, c.want)
				}
				if r := f.queryRecord("q1"); r != (queryRecord{LiveTS(newer), LiveTS(newer), LiveTS(newer), "", 7}) {
					t.Errorf("q1 record = %+v after the older batch, want the newer batch's", r)
				}
				// A later batch replaces again.
				if got := batch(newer.Add(time.Minute), nil, 5); len(got) != 2 {
					t.Errorf("a newer batch replaced %v", got)
				}
			})
		})
	}
}

type queryRecord struct {
	batchAt, attemptAt, fetchedAt, lastError string
	matchTotal                               int
}

func (f liveFixture) queryRecord(id string) queryRecord {
	f.t.Helper()
	var r queryRecord
	if err := f.st.db.QueryRowContext(context.Background(),
		`SELECT batch_at, attempt_at, fetched_at, last_error, match_total FROM work_item_query WHERE id=?`, id).
		Scan(&r.batchAt, &r.attemptAt, &r.fetchedAt, &r.lastError, &r.matchTotal); err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f liveFixture) addQueries(ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		if err := f.st.CreateWorkItemQuery(context.Background(), WorkItemQuery{ID: id, MembershipID: f.mid, Provider: "github", Enabled: true, CreatedAt: NowTS()}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// #5511 review: the fetch record follows the same order as the rows. A failure of a refresh that
// began earlier than the one a query holds changes neither the record nor the posting capability;
// a failure that began later does; and an older success after a newer failure keeps the newer
// failure shown. In one batch the skipped query is left alone while the others are written.
func TestWorkItemFetchRecordOrder(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		ctx := context.Background()
		f.addQueries("q1", "q2")
		older, newer := t0, t0.Add(time.Minute)
		withRows := func(at time.Time, ids ...string) {
			t.Helper()
			var items []WorkItem
			fetch := map[string]WorkItemFetch{}
			for _, id := range ids {
				w := f.row(id+at.Format("150405"), id, "issue", "acme/web#"+id, at)
				w.CanComment = true
				items = append(items, w)
				fetch[id] = WorkItemFetch{FetchedAt: LiveTS(at), MatchTotal: 9}
			}
			if _, err := f.st.ReplaceWorkItemBatch(ctx, f.mid, ids, items, WorkItemBatch{At: at, Fetch: fetch}, nil); err != nil {
				t.Fatal(err)
			}
		}
		canComment := func(q string) bool {
			for _, w := range f.byQuery() {
				if w.QueryID == q {
					return w.CanComment
				}
			}
			return false
		}
		withRows(newer, "q1", "q2")

		// An older failure arriving after the newer success changes nothing.
		fail := []WorkItemFetchFailure{{QueryID: "q1", FetchedAt: "old", Message: "boom", WithdrawCanComment: true}}
		if err := f.st.RecordWorkItemFetchFailures(ctx, f.mid, older, fail); err != nil {
			t.Fatal(err)
		}
		if r := f.queryRecord("q1"); r.lastError != "" || r.fetchedAt != LiveTS(newer) || r.matchTotal != 9 || !canComment("q1") {
			t.Errorf("an older failure touched q1: %+v, canComment=%v", r, canComment("q1"))
		}

		// A newer failure is recorded and withdraws the capability, only on the query that failed.
		if err := f.st.RecordWorkItemFetchFailures(ctx, f.mid, newer.Add(time.Minute), fail); err != nil {
			t.Fatal(err)
		}
		if r := f.queryRecord("q1"); r.lastError != "boom" || r.attemptAt != LiveTS(newer.Add(time.Minute)) || canComment("q1") || !canComment("q2") {
			t.Errorf("a newer failure: %+v, canComment q1=%v q2=%v", r, canComment("q1"), canComment("q2"))
		}

		// An older success that commits after that failure replaces the rows but not the record.
		withRows(newer.Add(30*time.Second), "q1")
		if r := f.queryRecord("q1"); r.lastError != "boom" || r.attemptAt != LiveTS(newer.Add(time.Minute)) || r.batchAt != LiveTS(newer.Add(30*time.Second)) {
			t.Errorf("an older success overwrote the newer failure: %+v", r)
		}
		// Its rows are adopted, but without the posting capability the newer failure withdrew.
		if canComment("q1") {
			t.Errorf("an older success brought back the capability a newer failure withdrew")
		}

		// An unreachable Agent (no FetchedAt) advances the attempt and error, not the fetch stamp.
		f.addQueries("q4")
		withRows(newer.Add(4*time.Minute), "q4")
		if err := f.st.RecordWorkItemFetchFailures(ctx, f.mid, newer.Add(5*time.Minute),
			[]WorkItemFetchFailure{{QueryID: "q4", Message: "unreachable"}}); err != nil {
			t.Fatal(err)
		}
		if r := f.queryRecord("q4"); r.lastError != "unreachable" || r.attemptAt != LiveTS(newer.Add(5*time.Minute)) || r.fetchedAt != LiveTS(newer.Add(4*time.Minute)) || !canComment("q4") {
			t.Errorf("an unreachable failure: %+v, canComment=%v", r, canComment("q4"))
		}

		// One batch: q1 is skipped (a newer success is stored), q2 is written.
		f.addQueries("q3")
		withRows(newer.Add(3*time.Minute), "q1")
		before := f.queryRecord("q1")
		mixed := []WorkItemFetchFailure{
			{QueryID: "q1", FetchedAt: "x", Message: "late", WithdrawCanComment: true},
			{QueryID: "q3", FetchedAt: "x", Message: "late", WithdrawCanComment: true},
		}
		if err := f.st.RecordWorkItemFetchFailures(ctx, f.mid, newer.Add(2*time.Minute), mixed); err != nil {
			t.Fatal(err)
		}
		if after := f.queryRecord("q1"); after != before || !canComment("q1") {
			t.Errorf("the skipped q1 changed: %+v -> %+v", before, after)
		}
		if r := f.queryRecord("q3"); r.lastError != "late" {
			t.Errorf("q3 was not written: %+v", r)
		}
	})
}

// #5514: CI and mergeability are ordered by their own stamp and the head they were read for, not by
// the row's observed_at, so a live read that could not confirm them never makes a kept value look
// newer than a refresh that read it.
func TestWorkItemCIStampAndHead(t *testing.T) {
	const ciA = `{"state":"success","total":3,"failed":0,"pending":0}`
	const ciB = `{"state":"pending","total":4,"failed":0,"pending":2}`
	listed := func(f liveFixture, id string, at time.Time, head, checks, mergeable string) WorkItem {
		w := f.row(id, "q1", "pr", livePR, at)
		w.Checks, w.Mergeable, w.CIHead = checks, mergeable, head
		return w
	}
	partial := func(f liveFixture, at time.Time, head string) int64 {
		f.t.Helper()
		n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
			WorkItemLive{Title: "live", State: "open", KeepChecks: true, KeepMergeable: true, Head: head}, at)
		if err != nil {
			f.t.Fatal(err)
		}
		return n
	}
	tLive := t0.Add(time.Minute)

	t.Run("a kept CI of the same head keeps its own stamp and loses to an earlier-started refresh", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			f.replace("q1", listed(f, "a", t0, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ciA, "clean"))
			if n := partial(f, tLive, "AAAAAAAAAAAA"); n != 1 {
				t.Fatalf("partial live write changed %d rows", n)
			}
			w := f.byQuery()["q1 "+livePR]
			if w.Title != "live" || w.Checks != ciA || w.ChecksAt != LiveTS(t0) || w.ChecksHead != "aaaaaaaaaaaa" || w.ObservedAt != LiveTS(tLive) {
				t.Fatalf("kept CI was re-stamped or lost: %+v", w)
			}
			// A refresh that started between the two reads has a CI the kept one must not outrank.
			f.replace("q1", listed(f, "b", t0.Add(30*time.Second), "aaaaaaaaaaaa", ciB, "clean"))
			w = f.byQuery()["q1 "+livePR]
			if w.Title != "live" || w.Checks != ciB || w.ChecksAt != LiveTS(t0.Add(30*time.Second)) {
				t.Fatalf("the kept CI outranked a refresh that read it: %+v", w)
			}
		})
	})

	t.Run("a kept CI of another head is cleared and does not erase an earlier refresh's value for the new head", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			f.replace("q1", listed(f, "a", t0, "aaaaaaaaaaaa", ciA, "clean"))
			partial(f, tLive, "bbbbbbbbbbbb") // head moved to B; the read could not tell B's CI
			w := f.byQuery()["q1 "+livePR]
			if w.Checks != "" || w.ChecksHead != "bbbbbbbbbbbb" || w.Mergeable != "" {
				t.Fatalf("head A's CI still stands for head B: %+v", w)
			}
			// The refresh began before the live read and read B's CI: committing right after it,
			// it keeps its value instead of taking the cleared one.
			f.replace("q1", listed(f, "b", t0.Add(30*time.Second), "bbbbbbbbbbbb", ciB, "unknown"))
			w = f.byQuery()["q1 "+livePR]
			if w.Title != "live" || w.Checks != ciB || w.ChecksHead != "bbbbbbbbbbbb" || w.Mergeable != "unknown" {
				t.Fatalf("a cleared value erased the new head's CI: %+v", w)
			}
		})
	})

	t.Run("an unknown head keeps the value", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			f.replace("q1", listed(f, "a", t0, "", ciA, "clean"))
			partial(f, tLive, "bbbbbbbbbbbb")
			if w := f.byQuery()["q1 "+livePR]; w.Checks != ciA || w.Mergeable != "clean" {
				t.Fatalf("a row without a head lost its CI: %+v", w)
			}
			f.replace("q1", listed(f, "b", t0.Add(2*time.Minute), "cccccccccccc", ciB, "clean"))
			partial(f, tLive.Add(5*time.Minute), "")
			if w := f.byQuery()["q1 "+livePR]; w.Checks != ciB {
				t.Fatalf("a live read without a head lost the CI: %+v", w)
			}
		})
	})

	t.Run("a complete live read orders CI by its own stamp", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			f.replace("q1", listed(f, "a", t0.Add(2*time.Minute), "aaaaaaaaaaaa", ciA, "clean"))
			// Newer than nothing on the title, but older than the stored CI: only the CI is refused.
			n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "live", State: "open", Checks: ciB, Mergeable: "conflict", Head: "aaaaaaaaaaaa"}, tLive)
			if err != nil || n != 0 {
				t.Fatalf("an older live read changed %d rows (err %v)", n, err)
			}
			n, err = f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "live", State: "open", Checks: ciB, Mergeable: "conflict", Head: "aaaaaaaaaaaa"}, tLive.Add(2*time.Minute))
			w := f.byQuery()["q1 "+livePR]
			if err != nil || n != 1 || w.Checks != ciB || w.Mergeable != "conflict" || w.ChecksAt != LiveTS(tLive.Add(2*time.Minute)) {
				t.Fatalf("a complete newer live read was not written: n=%d err=%v %+v", n, err, w)
			}
		})
	})
}

// #5514 review: the head order is kept apart from the value stamps. A read that saw an older head
// than one seen after it stores no CI, and a cleared value and a confirmed empty one are different.
func TestWorkItemCIHeadOrder(t *testing.T) {
	const ciA = `{"state":"success","total":3,"failed":0,"pending":0}`
	const ciB = `{"state":"pending","total":4,"failed":0,"pending":2}`
	const red = `{"state":"failure","total":1,"failed":1,"pending":0}`
	const hA, hB = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	t1, t2 := t0.Add(time.Minute), t0.Add(2*time.Minute)
	seed := func(f liveFixture, head, checks string) {
		w := f.row("s", "q1", "pr", livePR, t0)
		w.Checks, w.CIHead = checks, head
		f.replace("q1", w)
	}
	live := func(f liveFixture, at time.Time, head, checks string, keep bool) {
		f.t.Helper()
		if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
			WorkItemLive{Title: "live", State: "open", Checks: checks, Mergeable: "clean", KeepChecks: keep, KeepMergeable: keep, Head: head}, at); err != nil {
			f.t.Fatal(err)
		}
	}
	refresh := func(f liveFixture, at time.Time, head, checks string) {
		w := f.row("r"+head+checks[:5], "q1", "pr", livePR, at)
		w.Checks, w.CIHead = checks, head
		f.replace("q1", w)
	}
	checks := func(f liveFixture) string { return f.byQuery()["q1 "+livePR].Checks }

	t.Run("a complete read of an older head arriving after a partial read of a newer one", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			seed(f, "", ciA) // unknown head: a migrated row or an older Agent
			live(f, t2, hB, "", true)
			live(f, t1, hA, ciB, false)
			if got := checks(f); got != ciA {
				t.Fatalf("a read of head A stored its CI after head B was seen: %q", got)
			}
		})
	})
	t.Run("a head that went away and came back", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			seed(f, hA, ciA)
			live(f, t2, hA, "", true) // partial read back on A: keeps the value, stamp stays t0
			live(f, t1, hB, ciB, false)
			if got := checks(f); got != ciA {
				t.Fatalf("the read of head B arrived after A was seen again and still stored: %q", got)
			}
		})
	})
	t.Run("a refresh that read an older head loses to a later partial read of a newer one", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			seed(f, "", ciA)
			live(f, t2, hB, "", true)
			refresh(f, t1, hA, ciB)
			w := f.byQuery()["q1 "+livePR]
			if w.Checks != ciA || w.HeadSeen != hB {
				t.Fatalf("the refresh stored CI of head A over what was seen at head B: %+v", w)
			}
		})
	})
	t.Run("the same head, either order of arrival", func(t *testing.T) {
		for name, order := range map[string]func(f liveFixture){
			"partial first":  func(f liveFixture) { live(f, t2, hB, "", true); live(f, t1, hB, ciB, false) },
			"complete first": func(f liveFixture) { live(f, t1, hB, ciB, false); live(f, t2, hB, "", true) },
		} {
			t.Run(name, func(t *testing.T) {
				eachLiveFixture(t, func(t *testing.T, f liveFixture) {
					seed(f, hA, ciA)
					order(f)
					if got := checks(f); got != ciB {
						t.Fatalf("checks = %q, want the complete read of head B", got)
					}
				})
			})
		}
	})
	t.Run("a confirmed empty read is a value, not a clear", func(t *testing.T) {
		for name, order := range map[string]func(f liveFixture){
			"live then refresh": func(f liveFixture) { live(f, t2, hB, "", false); refresh(f, t1, hB, red) },
			"refresh then live": func(f liveFixture) { refresh(f, t1, hB, red); live(f, t2, hB, "", false) },
		} {
			t.Run(name, func(t *testing.T) {
				eachLiveFixture(t, func(t *testing.T, f liveFixture) {
					seed(f, hA, ciA)
					order(f)
					if got := checks(f); got != "" {
						t.Fatalf("checks = %q, want the later confirmed empty read to stand", got)
					}
				})
			})
		}
	})
}

// #5514 review round 2: the head order and the CI choice are the pull request's, not one query
// row's, whichever row a query happens to hold or the SELECT returns first.
func TestWorkItemCIHeadOrderAcrossQueries(t *testing.T) {
	const redA = `{"state":"failure","total":1,"failed":1,"pending":0}`
	const greenB = `{"state":"success","total":3,"failed":0,"pending":0}`
	const hA, hB = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	t1, t2, t3 := t0.Add(time.Minute), t0.Add(2*time.Minute), t0.Add(3*time.Minute)
	listed := func(f liveFixture, id, query string, at time.Time, head, checks, mergeable string) WorkItem {
		w := f.row(id, query, "pr", livePR, at)
		w.Checks, w.Mergeable, w.CIHead = checks, mergeable, head
		return w
	}

	t.Run("a late live read of an older head writes no query's rows", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			f.replace("q1", listed(f, "a", "q1", t0, hA, redA, "conflict"))
			f.replace("q2", listed(f, "b", "q2", t2, hB, greenB, "clean"))
			if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "late", State: "open", Checks: `{"state":"pending","total":9,"failed":0,"pending":9}`, Mergeable: "unknown", Head: hA}, t1); err != nil {
				t.Fatal(err)
			}
			got := f.byQuery()
			if got["q1 "+livePR].Checks != redA || got["q2 "+livePR].Checks != greenB {
				t.Fatalf("a read of head A wrote after head B was seen: q1=%q q2=%q", got["q1 "+livePR].Checks, got["q2 "+livePR].Checks)
			}
		})
	})

	for _, via := range []string{"q1", "q2"} {
		t.Run("a stale refresh keeps each column of the newest head across rows, via "+via, func(t *testing.T) {
			eachLiveFixture(t, func(t *testing.T, f liveFixture) {
				f.replace("q1", listed(f, "a", "q1", t0, hA, redA, "conflict"))
				f.replace("q2", listed(f, "b", "q2", t2, hB, greenB, "clean"))
				// A partial read of head B: q1's A values are cleared, q2's B values kept.
				if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
					WorkItemLive{Title: "live", State: "open", KeepChecks: true, KeepMergeable: true, Head: hB}, t3); err != nil {
					t.Fatal(err)
				}
				// A refresh that read head A, started before all of it, commits last.
				f.replace(via, listed(f, "c", via, t1, hA, redA, "conflict"))
				got := f.byQuery()["q1 "+livePR]
				if via == "q2" {
					got = f.byQuery()["q2 "+livePR]
				}
				if got.Checks != greenB || got.Mergeable != "clean" {
					t.Fatalf("%s = checks %q mergeable %q, want head B's green / clean", via, got.Checks, got.Mergeable)
				}
			})
		})
	}
}

// A value cleared to "not read" has no stamp, so a stale refresh choosing among a pull request's
// rows never prefers it to a value another row confirmed for the same head.
func TestWorkItemClearedValueLosesToAConfirmedOneOfAnotherQuery(t *testing.T) {
	const greenB = `{"state":"success","total":3,"failed":0,"pending":0}`
	const redA = `{"state":"failure","total":1,"failed":1,"pending":0}`
	const hA, hB = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	t1, t2, t3 := t0.Add(time.Minute), t0.Add(2*time.Minute), t0.Add(3*time.Minute)
	for _, via := range []string{"q1", "q2"} {
		t.Run("via "+via, func(t *testing.T) {
			eachLiveFixture(t, func(t *testing.T, f liveFixture) {
				row := func(id, q string, at time.Time, head, checks, mergeable string) WorkItem {
					w := f.row(id, q, "pr", livePR, at)
					w.Checks, w.Mergeable, w.CIHead = checks, mergeable, head
					return w
				}
				f.replace("q1", row("a", "q1", t0, hB, greenB, "clean"))
				f.replace("q2", row("b", "q2", t1, hA, redA, "conflict"))
				if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
					WorkItemLive{Title: "live", State: "open", KeepChecks: true, KeepMergeable: true, Head: hB}, t3); err != nil {
					t.Fatal(err)
				}
				f.replace(via, row("c", via, t2, hA, redA, "conflict"))
				// The refreshed query's row takes the value another row confirmed for head B.
				if w := f.byQuery()[via+" "+livePR]; w.Checks != greenB || w.Mergeable != "clean" {
					t.Fatalf("%s = checks %q mergeable %q, want head B's confirmed green / clean", via, w.Checks, w.Mergeable)
				}
			})
		})
	}
}

// #5503: a read that does not see labels (the watch source's) keeps the stored ones.
func TestWorkItemLiveKeepLabels(t *testing.T) {
	for keep, want := range map[bool]string{true: "needs-live-run", false: ""} {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			w := f.row("a", "q1", "pr", livePR, t0)
			w.Labels, w.LabelColors = "needs-live-run", `{"needs-live-run":"fbca04"}`
			f.replace("q1", w)
			if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "watched", State: "open", KeepLabels: keep, KeepChecks: true, KeepMergeable: true}, t0.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if got := f.byQuery()["q1 "+livePR]; got.Title != "watched" || got.Labels != want {
				t.Fatalf("keep=%v: row = %+v, want title watched, labels %q", keep, got, want)
			}
		})
	}
}

// #5503 review: labels are ordered by their own stamp. A read that does not see them (the watch
// source's) advances the title and state and leaves the labels, so a refresh or panel read that
// did see them lands whichever arrives last.
func TestWorkItemLabelsAreOrderedApartFromTheTitle(t *testing.T) {
	t1, t2 := t0.Add(time.Minute), t0.Add(2*time.Minute)
	watch := func(f liveFixture) {
		if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
			WorkItemLive{Title: "watched", State: "open", KeepLabels: true, KeepChecks: true, KeepMergeable: true}, t2); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(f liveFixture) {
		w := f.row("a", "q1", "pr", livePR, t0)
		w.Labels = "old"
		f.replace("q1", w)
	}
	t.Run("a refresh that read newer labels arrives after the watch", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			seed(f)
			watch(f)
			w := f.row("b", "q1", "pr", livePR, t1)
			w.Labels, w.Title = "new", "listed by refresh"
			f.replace("q1", w)
			got := f.byQuery()["q1 "+livePR]
			if got.Labels != "new" || got.Title != "watched" {
				t.Fatalf("row = %+v, want the refresh's labels and the newer watch title", got)
			}
		})
	})
	t.Run("a panel read that saw labels arrives after the watch", func(t *testing.T) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			seed(f)
			watch(f)
			if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
				WorkItemLive{Title: "panel", State: "open", Labels: "panel-label", KeepChecks: true, KeepMergeable: true}, t1); err != nil {
				t.Fatal(err)
			}
			got := f.byQuery()["q1 "+livePR]
			if got.Labels != "panel-label" || got.Title != "watched" {
				t.Fatalf("row = %+v, want the panel's labels and the newer watch title", got)
			}
		})
	})
}

// #6297: a list refresh keeps a later live read of a forge's item, issue or merge request, but only
// one of the same page: the host's previous connection can have left another server's item under
// the same key, read a moment before the first refresh of the new one lands.
func TestWorkItemForgeCarryOverIsPerPage(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		for _, it := range []struct{ kind, key, path string }{
			{"pr", "git.example/acme/web!7", "/acme/web/-/merge_requests/7"},
			{"issue", "git.example/acme/web#7", "/acme/web/-/issues/7"},
		} {
			row := func(id, base string, at time.Time) WorkItem {
				w := f.row(it.kind+id, "q1", it.kind, it.key, at)
				w.Provider, w.URL, w.Checks, w.Mergeable = "gitlab", base+it.path, "", ""
				return w
			}
			const old, cur = "https://git.example/old", "https://git.example/new"
			live := func(base string) {
				n, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "gitlab", it.key, WorkItemLive{
					URL: base + it.path, Title: "live", State: "done", Labels: "bug", KeepChecks: true, KeepMergeable: true}, t0.Add(2*time.Minute))
				if err != nil || n != 1 {
					t.Fatalf("%s: live write = %d rows, %v", it.kind, n, err)
				}
			}
			f.replace("q1", row("a", old, t0))
			live(old)
			f.replace("q1", row("b", cur, t0.Add(time.Minute)))
			if w := f.byQuery()["q1 "+it.key]; w.Title != "listed" || w.State != "open" || w.Labels != "" {
				t.Errorf("%s: another server's live read was carried over: %+v", it.kind, w)
			}
			live(cur)
			f.replace("q1", row("c", cur, t0.Add(time.Minute)))
			if w := f.byQuery()["q1 "+it.key]; w.Title != "live" || w.State != "done" || w.Labels != "bug" {
				t.Errorf("%s: the later live read was lost to the refresh: %+v", it.kind, w)
			}
		}
	})
}

// #6464: a panel's CI counts what the list refresh and the watch do not look up, so a later read of
// theirs that counts less of the same head leaves it in place.
func TestWorkItemPanelChecksOutliveAShorterRead(t *testing.T) {
	const (
		held    = `{"state":"pending","total":2,"failed":0,"pending":1,"awaitingApproval":1}`
		kept    = `{"state":"pending","total":2,"failed":0,"pending":1,"awaitingApproval":1,"panel":true}`
		redHeld = `{"state":"failure","total":3,"failed":1,"pending":1,"awaitingApproval":1}`
		green   = `{"state":"success","total":1,"failed":0,"pending":0}`
		green2  = `{"state":"success","total":2,"failed":0,"pending":0}`
		red     = `{"state":"failure","total":1,"failed":1,"pending":0}`
		hA, hB  = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	)
	t1, t2, t3, t4 := t0.Add(time.Minute), t0.Add(2*time.Minute), t0.Add(3*time.Minute), t0.Add(4*time.Minute)
	refresh := func(f liveFixture, query string, at time.Time, head, checks string) {
		w := f.row(query+at.Format("150405")+head, query, "pr", livePR, at)
		w.Checks, w.CIHead = checks, head
		f.replace(query, w)
	}
	write := func(f liveFixture, at time.Time, live WorkItemLive) {
		f.t.Helper()
		live.Title = "live"
		if live.State == "" {
			live.State = "open"
		}
		live.KeepMergeable = true
		if _, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR, live, at); err != nil {
			f.t.Fatal(err)
		}
	}
	panel := func(f liveFixture, at time.Time, checks string) {
		write(f, at, WorkItemLive{Checks: checks, Head: hA, PanelChecks: true})
	}
	watch := func(f liveFixture, at time.Time, head, checks string) {
		write(f, at, WorkItemLive{Checks: checks, Head: head})
	}
	row := func(f liveFixture, query string) WorkItem { return f.byQuery()[query+" "+livePR] }
	want := func(t *testing.T, f liveFixture, query, checks string) {
		t.Helper()
		if got := row(f, query).Checks; got != checks {
			t.Fatalf("%s checks = %q, want %q", query, got, checks)
		}
	}
	// seeded lists the pull request once and lets the panel read it at t1.
	seeded := func(t *testing.T, fn func(t *testing.T, f liveFixture)) {
		eachLiveFixture(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q1", t0, hA, green)
			panel(f, t1, held)
			want(t, f, "q1", kept)
			fn(t, f)
		})
	}

	t.Run("a shorter refresh keeps it, with the panel's stamp, again and again", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			for _, at := range []time.Time{t2, t3} {
				refresh(f, "q1", at, hA, green)
				want(t, f, "q1", kept)
				if w := row(f, "q1"); w.ChecksAt != LiveTS(t1) || w.ChecksHead != hA || w.ObservedAt != LiveTS(at) {
					t.Fatalf("row = %+v", w)
				}
			}
		})
	})
	t.Run("a shorter watch read keeps it", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			watch(f, t2, hA, green)
			watch(f, t3, hA, "")
			want(t, f, "q1", kept)
			if w := row(f, "q1"); w.ChecksAt != LiveTS(t1) || w.ObservedAt != LiveTS(t3) {
				t.Fatalf("row = %+v", w)
			}
		})
	})
	t.Run("a refresh that read nothing on the same head keeps it", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q1", t2, hA, "")
			want(t, f, "q1", kept)
		})
	})
	t.Run("a query listing the pull request for the first time takes it", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, hA, green)
			want(t, f, "q2", kept)
		})
	})
	t.Run("as many entries replace it, and the list's line is not kept", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q1", t2, hA, green2)
			want(t, f, "q1", green2)
			refresh(f, "q1", t3, hA, green)
			want(t, f, "q1", green)
		})
	})
	t.Run("a superseded panel line left in another query is not brought back", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, hA, green)
			refresh(f, "q1", t3, hA, green2)
			refresh(f, "q1", t4, hA, green)
			want(t, f, "q1", green)
		})
	})
	t.Run("a watch read over a superseded panel line is written", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, hA, green)
			refresh(f, "q1", t3, hA, green2)
			watch(f, t4, hA, green)
			want(t, f, "q1", green)
			want(t, f, "q2", green)
		})
	})
	t.Run("a new head commit drops it", func(t *testing.T) {
		for name, read := range map[string]func(f liveFixture){
			"refresh": func(f liveFixture) { refresh(f, "q1", t2, hB, green) },
			"watch":   func(f liveFixture) { watch(f, t2, hB, green) },
		} {
			t.Run(name, func(t *testing.T) {
				seeded(t, func(t *testing.T, f liveFixture) {
					read(f)
					want(t, f, "q1", green)
				})
			})
		}
	})
	t.Run("an unknown head drops it", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q1", t2, "", green)
			want(t, f, "q1", green)
		})
	})
	t.Run("a failure the panel did not see is written", func(t *testing.T) {
		for name, read := range map[string]func(f liveFixture){
			"refresh": func(f liveFixture) { refresh(f, "q1", t2, hA, red) },
			"watch":   func(f liveFixture) { watch(f, t2, hA, red) },
		} {
			t.Run(name, func(t *testing.T) {
				seeded(t, func(t *testing.T, f liveFixture) {
					read(f)
					want(t, f, "q1", red)
				})
			})
		}
	})
	t.Run("the panel's own failure outlives a shorter read", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			panel(f, t2, redHeld)
			stored := row(f, "q1").Checks
			for i, checks := range []string{green, red} {
				refresh(f, "q1", t3.Add(time.Duration(i)*time.Second), hA, checks)
				want(t, f, "q1", stored)
			}
		})
	})
	t.Run("the panel's next read replaces it with less", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			panel(f, t2, green)
			want(t, f, "q1", `{"state":"success","total":1,"failed":0,"pending":0,"panel":true}`)
		})
	})
	t.Run("a row without the head's line takes the panel's from a shorter watch read", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, "", green) // a list read whose head could not be told
			watch(f, t3, hA, green)
			want(t, f, "q2", kept)
			refresh(f, "q1", t4, hA, green)
			want(t, f, "q1", kept)
		})
	})
	t.Run("a watch read that could not refresh CI spreads nothing", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, "", green)
			write(f, t3, WorkItemLive{Head: hA, KeepChecks: true})
			want(t, f, "q2", green)
		})
	})
	t.Run("more failures than the panel saw are written", func(t *testing.T) {
		const red2 = `{"state":"failure","total":2,"failed":2,"pending":0}`
		for name, read := range map[string]func(f liveFixture){
			"refresh": func(f liveFixture) { refresh(f, "q1", t3, hA, red2) },
			"watch":   func(f liveFixture) { watch(f, t3, hA, red2) },
		} {
			t.Run(name, func(t *testing.T) {
				seeded(t, func(t *testing.T, f liveFixture) {
					panel(f, t2, redHeld)
					read(f)
					want(t, f, "q1", red2)
				})
			})
		}
	})
	t.Run("a watch read of an unknown head drops it", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			watch(f, t2, "", green)
			want(t, f, "q1", green)
		})
	})
	t.Run("a refresh that started before a later read leaves that read", func(t *testing.T) {
		for name, tc := range map[string]struct {
			later func(f liveFixture)
			want  string
		}{
			"of the same head": {func(f liveFixture) { watch(f, t3, hA, red) }, red},
			"of a new head":    {func(f liveFixture) { watch(f, t3, hB, green2) }, green2},
			"of the panel": {func(f liveFixture) { panel(f, t3, green2) },
				`{"state":"success","total":2,"failed":0,"pending":0,"panel":true}`},
		} {
			t.Run(name, func(t *testing.T) {
				seeded(t, func(t *testing.T, f liveFixture) {
					tc.later(f)
					refresh(f, "q1", t2, hA, green)
					want(t, f, "q1", tc.want)
				})
			})
		}
	})
	t.Run("a panel read of the merged pull request clears every row", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			refresh(f, "q2", t2, "", green)
			write(f, t3, WorkItemLive{State: "done", Head: hA})
			want(t, f, "q1", "")
			want(t, f, "q2", "")
		})
	})
	t.Run("a merged pull request keeps no CI", func(t *testing.T) {
		seeded(t, func(t *testing.T, f liveFixture) {
			w := f.row("done", "q1", "pr", livePR, t2)
			w.State, w.Checks, w.CIHead = "done", "", hA
			f.replace("q1", w)
			want(t, f, "q1", "")
		})
	})
}
