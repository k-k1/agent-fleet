package store

import (
	"context"
	"testing"
	"time"
)

type liveFixture struct {
	t   *testing.T
	st  interface{ WorkItemStore }
	mid string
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
			fn(t, liveFixture{t: t, st: st, mid: mem.ID})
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
// a row without ReadAt is stored as listed even next to rows with one, and KeepChecks leaves the
// stored checks.
func TestWorkItemObservedOrder(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		newer := f.row("n", "q1", "pr", livePR, t0.Add(2*time.Minute))
		newer.Title = "newer refresh"
		f.replace("q1", newer)
		f.replace("q2", f.row("o", "q2", "pr", livePR, t0.Add(time.Minute)))
		if w := f.byQuery()["q2 "+livePR]; w.Title != "newer refresh" || w.ObservedAt != LiveTS(t0.Add(2*time.Minute)) {
			t.Errorf("an older batch put its read back over a newer refresh: %+v", w)
		}

		f.replace("q3", f.row("z", "q3", "pr", livePR, time.Time{}), f.row("y", "q3", "pr", "acme/web#1", t0))
		if w := f.byQuery()["q3 "+livePR]; w.Title != "listed" || w.ObservedAt != "" {
			t.Errorf("a row without ReadAt took a newer read: %+v", w)
		}

		_, err := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
			WorkItemLive{Title: "kept checks", State: "open", Mergeable: "clean", KeepChecks: true}, t0.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if w := f.byQuery()["q1 "+livePR]; w.Title != "kept checks" || w.Checks != newer.Checks {
			t.Errorf("KeepChecks: %+v", w)
		}
	})
}

// A live write that arrives while a refresh is between its read of the newer rows and its delete
// waits for the refresh and then lands on the new rows. Without the membership lock, Postgres
// (READ COMMITTED) commits it in that gap and the refresh deletes it and re-inserts the older read.
func TestWorkItemLiveWriteDuringRefresh(t *testing.T) {
	eachLiveFixture(t, func(t *testing.T, f liveFixture) {
		f.replace("q1", f.row("a", "q1", "pr", livePR, t0))
		done := make(chan int64, 1)
		replaceWorkItemsTestHook = func() {
			replaceWorkItemsTestHook = nil
			go func() {
				n, _ := f.st.UpdateWorkItemsLive(context.Background(), f.mid, "github", livePR,
					WorkItemLive{Title: "live", State: "open", Mergeable: "clean"}, t0.Add(2*time.Minute))
				done <- n
			}()
			time.Sleep(300 * time.Millisecond) // long enough for an unblocked write to commit
		}
		t.Cleanup(func() { replaceWorkItemsTestHook = nil })
		f.replace("q1", f.row("b", "q1", "pr", livePR, t0.Add(time.Minute)))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the live write never finished")
		}
		if w := f.byQuery()["q1 "+livePR]; w.Title != "live" || w.Mergeable != "clean" {
			t.Errorf("the live write was lost to the refresh: %+v", w)
		}
	})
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
