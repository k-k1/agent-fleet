package store

import (
	"context"
	"testing"
	"time"
)

// #5501: a pull request panel's live read updates every cached row of that pull request, the
// later of two live reads wins whatever order they land in, and a list refresh whose provider read
// began before the live read keeps the live columns, on SQLite and (when AF_TEST_DATABASE_URL is
// set) Postgres.
func TestWorkItemLiveRead(t *testing.T) {
	for name, st := range ssmStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			ident, _ := st.UpsertIdentity(ctx, "a@example.com", "a-example-com", "")
			mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			const pr = "acme/web#7"
			row := func(id, query, kind, key string, readAt time.Time) WorkItem {
				return WorkItem{ID: id, MembershipID: mem.ID, QueryID: query, Provider: "github", Kind: kind,
					Key: key, Title: "listed", State: "open", Checks: `{"state":"pending","total":19,"failed":0,"pending":11}`,
					Mergeable: "unknown", FetchedAt: "2026-11-29T07:00:00Z", ReadAt: readAt}
			}
			byQuery := func() map[string]WorkItem {
				items, err := st.ListWorkItems(ctx, mem.ID)
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]WorkItem{}
				for _, it := range items {
					out[it.QueryID+" "+it.Key] = it
				}
				return out
			}
			t0 := time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)
			if err := st.ReplaceWorkItems(ctx, mem.ID, []string{"q1"}, []WorkItem{
				row("a", "q1", "pr", pr, t0), row("b", "q1", "issue", "acme/web#8", t0),
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.ReplaceWorkItems(ctx, mem.ID, []string{"q2"}, []WorkItem{row("c", "q2", "pr", pr, t0)}); err != nil {
				t.Fatal(err)
			}

			live := WorkItemLive{Title: "live", State: "open", Checks: `{"state":"pending","total":19,"failed":0,"pending":8}`, Mergeable: "clean"}
			tLive := t0.Add(time.Minute)
			n, err := st.UpdateWorkItemsLive(ctx, mem.ID, "github", pr, live, tLive)
			if err != nil || n != 2 {
				t.Fatalf("live write changed %d rows (err %v), want both rows of the pull request", n, err)
			}
			got := byQuery()
			for _, k := range []string{"q1 " + pr, "q2 " + pr} {
				if w := got[k]; w.Title != "live" || w.Mergeable != "clean" || w.Checks != live.Checks || w.LiveReadAt != LiveTS(tLive) {
					t.Errorf("%s after the live write = %+v", k, w)
				}
			}
			if w := got["q1 acme/web#8"]; w.Title != "listed" || w.LiveReadAt != "" {
				t.Errorf("another item was written: %+v", w)
			}

			// An earlier live read landing late changes nothing.
			if n, err := st.UpdateWorkItemsLive(ctx, mem.ID, "github", pr, WorkItemLive{Title: "older"}, tLive.Add(-time.Nanosecond)); err != nil || n != 0 {
				t.Fatalf("an older live read changed %d rows (err %v)", n, err)
			}
			// A key with no cached row adds none.
			if n, _ := st.UpdateWorkItemsLive(ctx, mem.ID, "github", "acme/web#9", live, tLive.Add(time.Second)); n != 0 {
				t.Fatalf("a live read of an uncached key changed %d rows", n)
			}

			// A refresh that asked the provider before the live read keeps the live columns, and
			// the stamp with them so the next refresh is judged against it too.
			if err := st.ReplaceWorkItems(ctx, mem.ID, []string{"q1"}, []WorkItem{
				row("d", "q1", "pr", pr, tLive.Add(-time.Second)),
			}); err != nil {
				t.Fatal(err)
			}
			if w := byQuery()["q1 "+pr]; w.Title != "live" || w.Mergeable != "clean" || w.LiveReadAt != LiveTS(tLive) {
				t.Errorf("an older refresh put its read back: %+v", w)
			}
			// One that asked after it replaces them and clears the stamp.
			if err := st.ReplaceWorkItems(ctx, mem.ID, []string{"q2"}, []WorkItem{
				row("e", "q2", "pr", pr, tLive.Add(time.Second)),
			}); err != nil {
				t.Fatal(err)
			}
			if w := byQuery()["q2 "+pr]; w.Title != "listed" || w.Mergeable != "unknown" || w.LiveReadAt != "" {
				t.Errorf("a newer refresh did not replace the live read: %+v", w)
			}
			// A row without ReadAt (no refresh time known) keeps nothing.
			if err := st.ReplaceWorkItems(ctx, mem.ID, []string{"q1"}, []WorkItem{
				row("f", "q1", "pr", pr, time.Time{}),
			}); err != nil {
				t.Fatal(err)
			}
			if w := byQuery()["q1 "+pr]; w.Title != "listed" || w.LiveReadAt != "" {
				t.Errorf("a row without ReadAt kept the live read: %+v", w)
			}
		})
	}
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
