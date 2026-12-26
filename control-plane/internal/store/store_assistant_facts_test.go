package store

import (
	"context"
	"strings"
	"testing"
	"time"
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

func TestFactReadsOfMemosAndRuns(t *testing.T) {
	for name, st := range ssmStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			ok := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			var ids []string
			for _, n := range []string{"a", "b"} {
				ident, _ := st.UpsertIdentity(ctx, n+"@example.com", n+"-example-com", "")
				mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
				ok(err)
				ids = append(ids, mem.ID)
			}
			stale := time.Now().UTC().Add(-2 * MemoSendStaleAfter).Format(time.RFC3339)
			for _, m := range []Memo{
				{ID: "held", State: MemoStateHeld}, {ID: "unconfirmed", State: MemoStateUnconfirmed}, {ID: "pending", State: MemoStatePending}, {ID: "note"},
				{ID: "stale", State: MemoStatePending}, {ID: "staleheld", State: MemoStateHeld}, {ID: "kept", State: MemoStatePending}, {ID: "sending", State: MemoStatePending},
				{ID: "other", State: MemoStateHeld, MembershipID: ids[1]},
			} {
				if m.MembershipID == "" {
					m.MembershipID = ids[0]
				}
				m.Kind, m.CreatedAt = "text", stale
				ok(st.MemoTx(ctx, m.MembershipID, func(tx MemoTxOps) error { return tx.InsertMemo(m) }))
			}
			for id, tok := range map[string][2]string{"stale": {"t", stale}, "staleheld": {"t", stale}, "kept": {MemoSendKeepPrefix + "t", stale}, "sending": {"t", NowTS()}} {
				_, err := st.db.ExecContext(ctx, `UPDATE memo SET send_token=?, send_started_at=? WHERE id=?`, tok[0], tok[1], id)
				ok(err)
			}
			read := func() string {
				t.Helper()
				ms, err := st.ListMemosAwaiting(ctx, ids[0], "2020-01-01T00:00:00Z")
				ok(err)
				var out []string
				for _, m := range ms {
					out = append(out, m.ID+"="+m.State)
				}
				return strings.Join(out, " ")
			}
			const want = "held=held stale=unconfirmed staleheld=unconfirmed unconfirmed=unconfirmed"
			if got := read(); got != want {
				t.Errorf("awaiting = %s, want %s", got, want)
			}
			// The same once a transaction has taken the reservations back.
			ok(st.MemoTx(ctx, ids[0], func(MemoTxOps) error { return nil }))
			if got := read(); got != want {
				t.Errorf("after the sweep = %s, want %s", got, want)
			}

			at := func(m int) string { return time.Date(2026, 12, 1, 9, m, 0, 0, time.UTC).Format(time.RFC3339) }
			for _, c := range []struct {
				id, mid, last string
				runs          []string // minute 0 is the last run, 1 later
			}{
				{"fine", ids[0], "fired", []string{"fired"}},
				{"corrected", ids[0], "fired", []string{"error:not executed"}},
				{"failed", ids[0], "error:x", []string{"error:x"}},
				{"lost", ids[0], "fired", []string{"fired", ScheduleStatusGateLost}},
				{"gateerror", ids[0], "fired", []string{"fired", "error:gate:x"}},
				{"others", ids[1], "fired", []string{"error:not executed"}},
			} {
				ok(st.CreateSchedule(ctx, Schedule{ID: c.id, MembershipID: c.mid, TenantID: tn.ID, SpecKind: "cron", Spec: "0 9 * * *", Enabled: true,
					LastRun: at(0), LastStatus: c.last, CreatedAt: at(0), UpdatedAt: at(0)}))
				_, err := st.db.ExecContext(ctx, `UPDATE schedule SET last_run=?, last_status=? WHERE id=?`, at(0), c.last, c.id)
				ok(err)
				for i, r := range c.runs {
					ok(st.AppendScheduleRun(ctx, ScheduleRun{ID: c.id + r, ScheduleID: c.id, MembershipID: c.mid, FiredAt: at(i), Status: r}, 50))
				}
			}
			// The fire that followed a lost one in the same second is what counts.
			ok(st.AppendScheduleRun(ctx, ScheduleRun{ID: "samesecond", ScheduleID: "fine", MembershipID: ids[0], FiredAt: at(0), Status: ScheduleStatusGateLost}, 50))
			runs, err := st.ListLostScheduleRuns(ctx, ids[0])
			ok(err)
			var got []string
			for _, r := range runs {
				got = append(got, r.ScheduleID+"="+r.Status)
			}
			if g := strings.Join(got, " "); g != "corrected=error:not executed lost="+ScheduleStatusGateLost {
				t.Errorf("lost runs = %s", g)
			}
		})
	}
}
