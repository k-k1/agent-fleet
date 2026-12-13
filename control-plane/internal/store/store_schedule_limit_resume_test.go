package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBookLimitResumeSerializesResends(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, pg bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		other := st
		if !pg {
			// Each SQLite store has just one connection. Use another store to test the file lock.
			var path string
			if err := st.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
				t.Fatal(err)
			}
			var err error
			other, err = OpenSQLite(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
		}
		at := time.Now().UTC().Add(time.Hour)
		first := limitResumeTestSchedule("first", at)
		second := limitResumeTestSchedule("second", at.Add(40*time.Second))
		ordinary := first
		ordinary.ID, ordinary.Prompt = "ordinary", "ordinary schedule"
		if err := st.CreateSchedule(ctx, ordinary); err != nil {
			t.Fatal(err)
		}

		type result struct {
			booking Schedule
			created bool
			err     error
		}
		matches := func(row Schedule) bool { return row.Prompt == first.Prompt }
		read, release := make(chan struct{}), make(chan struct{})
		firstResult, secondResult := make(chan result, 1), make(chan result, 1)
		go func() {
			booking, created, err := st.BookLimitResume(ctx, first, func(row Schedule) bool {
				close(read)
				<-release
				return matches(row)
			})
			firstResult <- result{booking, created, err}
		}()
		select {
		case <-read:
		case got := <-firstResult:
			t.Fatalf("first booking failed before reading the candidate: %+v", got)
		case <-ctx.Done():
			close(release)
			t.Fatal(ctx.Err())
		}
		// Start the resend while the first writer has read the candidates but has yet to insert.
		go func() {
			booking, created, err := other.BookLimitResume(ctx, second, matches)
			secondResult <- result{booking, created, err}
		}()
		select {
		case got := <-secondResult:
			close(release)
			<-firstResult
			t.Fatalf("resend finished before the first booking could commit: %+v", got)
		case <-time.After(100 * time.Millisecond):
			close(release)
		}
		a, b := <-firstResult, <-secondResult
		if a.err != nil || !a.created || a.booking.ID != first.ID {
			t.Fatalf("initial booking: %+v", a)
		}
		if b.err != nil || b.created || b.booking.ID != first.ID || b.booking.NextRun != second.NextRun {
			t.Fatalf("resend did not move the first booking: %+v", b)
		}
		rows, err := st.ListSchedules(ctx, first.MembershipID)
		if err != nil || len(rows) != 2 {
			t.Fatalf("want the ordinary schedule and one booking: rows=%+v err=%v", rows, err)
		}
		got, ok, err := st.GetSchedule(ctx, first.ID)
		if err != nil || !ok || got.Spec != second.Spec || got.NextRun != second.NextRun || got.Generation != 1 || got.ManagedKind != ScheduleKindLimitResume {
			t.Fatalf("resend slot was not committed: row=%+v exists=%v err=%v", got, ok, err)
		}
	})
}

func TestLimitResumeKindForLegacyWrites(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		sc := limitResumeTestSchedule("legacy", time.Now().UTC().Add(time.Hour))
		// The previous writer omits managed_kind even when the new schema is already live.
		if _, err := st.db.ExecContext(ctx, `INSERT INTO schedule
			(id, membership_id, tenant_id, spec_kind, spec, created_at, updated_at, next_run, enabled, approval_pending)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, 1)`, sc.ID, sc.MembershipID, sc.TenantID, sc.SpecKind, sc.Spec, sc.CreatedAt, sc.UpdatedAt, sc.NextRun); err != nil {
			t.Fatal(err)
		}
		got, ok, err := st.GetSchedule(ctx, sc.ID)
		if err != nil || !ok || got.ManagedKind != ScheduleKindLegacy || !got.ApprovalPending {
			t.Fatalf("older insert: row=%+v exists=%v err=%v", got, ok, err)
		}
		ordinary := sc
		ordinary.ID, ordinary.ManagedKind, ordinary.ApprovalPending = "ordinary-held", "", true
		if err := st.CreateSchedule(ctx, ordinary); err != nil {
			t.Fatal(err)
		}
		held, err := st.ListHeldLegacyOnceSchedules(ctx)
		if err != nil || len(held) != 1 || held[0].ID != got.ID {
			t.Fatalf("reconciliation candidates: rows=%+v err=%v", held, err)
		}
		if released, err := st.ReleaseHeldLimitResume(ctx, got.ID, got.MembershipID, got.Generation, sc.NextRun, NowTS()); err != nil || !released {
			t.Fatalf("release: released=%v err=%v", released, err)
		}
		got, ok, err = st.GetSchedule(ctx, sc.ID)
		if err != nil || !ok || got.ManagedKind != ScheduleKindLimitResume || got.ApprovalPending || got.NextRun != sc.NextRun {
			t.Fatalf("released row: row=%+v exists=%v err=%v", got, ok, err)
		}
	})
}

func TestBookLimitResumeReclaimsHeldVersion(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		at := time.Now().UTC().Add(time.Hour)
		held := limitResumeTestSchedule("held", at)
		held.ManagedKind, held.ApprovalPending = ScheduleKindLegacy, true
		if err := st.CreateSchedule(ctx, held); err != nil {
			t.Fatal(err)
		}
		retry := limitResumeTestSchedule("retry", at.Add(time.Minute))
		got, created, err := st.BookLimitResume(ctx, retry, func(s Schedule) bool { return s.ID == held.ID })
		if err != nil || created || got.ID != held.ID || got.ManagedKind != ScheduleKindLimitResume ||
			got.ApprovalPending || got.NextRun != retry.NextRun || got.Generation != held.Generation+1 {
			t.Fatalf("retry did not release the held row: row=%+v created=%v err=%v", got, created, err)
		}
		if applied, err := st.ReleaseHeldLimitResume(ctx, held.ID, held.MembershipID, held.Generation, held.NextRun, NowTS()); err != nil || applied {
			t.Fatalf("reconciling the stale version overwrote the retry: applied=%v err=%v", applied, err)
		}
	})
}

func TestMoveLimitResumeTimeRefusesSpentBooking(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		at := time.Now().UTC().Add(time.Hour)
		old := limitResumeTestSchedule("spent", at)
		if err := st.CreateSchedule(ctx, old); err != nil {
			t.Fatal(err)
		}
		now := NowTS()
		if ok, err := st.RecordScheduleFire(ctx, old.ID, old.Arm(), now, "fired", "", false, now); err != nil || !ok {
			t.Fatalf("record fire: updated=%v err=%v", ok, err)
		}
		next := at.Add(time.Minute).Format(time.RFC3339)
		if _, err := moveLimitResumeTime(ctx, st.db, old, next, next, now); !errors.Is(err, ErrLimitResumeDue) {
			t.Fatalf("move from a stale read: %v", err)
		}
		got, ok, err := st.GetSchedule(ctx, old.ID)
		if err != nil || !ok || got.Enabled || got.NextRun != "" {
			t.Fatalf("the spent row came back: row=%+v exists=%v err=%v", got, ok, err)
		}
	})
}

func limitResumeTestSchedule(id string, at time.Time) Schedule {
	slot, now := at.Format(time.RFC3339), NowTS()
	return Schedule{ID: id, MembershipID: "m1", TenantID: "default",
		SpecKind: "once", Spec: slot, NextRun: slot, Enabled: true, CreatedAt: now, UpdatedAt: now,
		SessionMode: "reuse", ReuseTarget: "session", Prompt: "usage-limit resume"}
}
