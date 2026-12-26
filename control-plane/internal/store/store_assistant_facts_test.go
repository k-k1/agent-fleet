package store

import (
	"context"
	"testing"
)

func TestAssistantFactLedgerIsCompareAndSet(t *testing.T) {
	for name, st := range ssmStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			ident, _ := st.UpsertIdentity(ctx, "a@example.com", "a-example-com", "")
			mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			save := func(id, body string, rev int64, want bool) {
				t.Helper()
				if ok, err := st.SaveAssistantFactLedger(ctx, id, body, rev); err != nil || ok != want {
					t.Fatalf("save %q at %d = %v, %v, want %v", body, rev, ok, err, want)
				}
			}
			read := func(wantBody string, wantRev int64) {
				t.Helper()
				if b, rev, err := st.AssistantFactLedger(ctx, mem.ID); err != nil || b != wantBody || rev != wantRev {
					t.Fatalf("ledger = %q at %d, %v, want %q at %d", b, rev, err, wantBody, wantRev)
				}
			}
			read("", 0)
			save(mem.ID, "a", 0, true)
			save(mem.ID, "b", 0, false) // the first writer of two that found none
			read("a", 1)
			save(mem.ID, "c", 1, true)
			save(mem.ID, "d", 1, false)
			read("c", 2)

			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			read("", 0)
			save(mem.ID, "late", 0, false)
			read("", 0)
		})
	}
}
