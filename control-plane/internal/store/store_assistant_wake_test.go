package store

import (
	"context"
	"testing"
)

// A change is written over the version it read, and a date is taken once.
func TestAssistantWakeIsCompareAndSet(t *testing.T) {
	for name, st := range ssmStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			ident, _ := st.UpsertIdentity(ctx, "a@example.com", "a-example-com", "")
			mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			w := AssistantWake{MembershipID: mem.ID, Wake: true, Hour: 8, Zone: "UTC", Version: 1,
				NextRun: "2027-01-02T08:00:00Z", NextDay: "2027-01-02"}
			want := func(what string, got bool, err error, ok bool) {
				t.Helper()
				if err != nil || got != ok {
					t.Fatalf("%s = %v, %v, want %v", what, got, err, ok)
				}
			}
			save := func(w AssistantWake, from int64, ok bool) {
				t.Helper()
				got, err := st.SaveAssistantWake(ctx, w, from)
				want("save", got, err, ok)
			}
			// commit takes the date of w's booking, if the row still is what it was read as.
			commit := func(w AssistantWake, ok bool) {
				t.Helper()
				got, err := st.CommitAssistantStart(ctx, w.MembershipID, func(row AssistantWake) (string, string, bool) {
					return "2027-01-03T08:00:00Z", "2027-01-03", row.Version == w.Version && row.NextRun == w.NextRun && row.NextDay > row.LastDay
				})
				want("commit", got, err, ok)
			}
			due := func(at string, n int) {
				t.Helper()
				got, err := st.DueAssistantWakes(ctx, at)
				if err != nil || len(got) != n {
					t.Fatalf("due at %s = %+v, %v, want %d", at, got, err, n)
				}
			}
			save(w, 0, true)
			save(w, 0, false)
			due("2027-01-02T07:59:59Z", 0)
			due("2027-01-02T08:00:00Z", 1)
			commit(w, true)
			commit(w, false)
			// A change books the taken date again: it is still not taken twice.
			again := w
			again.Version = 2
			save(again, 1, true)
			save(again, 1, false)
			commit(again, false)
			if err := st.RebookAssistantWake(ctx, again, "2027-01-04T08:00:00Z", "2027-01-04"); err != nil {
				t.Fatal(err)
			}
			got, ok, err := st.AssistantWakeOf(ctx, mem.ID)
			if err != nil || !ok || got.LastDay != "2027-01-02" || got.NextDay != "2027-01-04" || got.Version != 2 {
				t.Fatalf("row = %+v, %v, %v", got, ok, err)
			}
			got.Paused, got.Version = true, 3
			save(got, 2, true)
			due("2027-01-05T00:00:00Z", 0)
			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			commit(w, false)
			if _, ok, _ := st.AssistantWakeOf(ctx, mem.ID); ok {
				t.Error("the row outlived its membership")
			}
			save(w, 0, false)
		})
	}
}
