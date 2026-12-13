package store

import (
	"context"
	"errors"
	"reflect"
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
			}, nil)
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
			booking, created, err := other.BookLimitResume(ctx, second, matches, nil)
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
		exact, created, err := st.BookLimitResume(ctx, second, matches, nil)
		if err != nil || created || !reflect.DeepEqual(exact, got) {
			t.Fatalf("exact resend changed the booking: row=%+v created=%v err=%v", exact, created, err)
		}
	})
}

func TestBookLimitResumeAfterCandidateChanges(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, pg bool) {
		if !pg {
			t.Skip("the SQLite booking transaction already excludes concurrent writes")
		}
		for _, tc := range []struct {
			name       string
			retryIn    time.Duration
			memberEdit bool
			fallback   bool
		}{
			{name: "exact retry after fire"},
			{name: "exact retry after fire with fallback", fallback: true},
			{name: "exact retry after edit", memberEdit: true},
			{name: "move after edit with fallback", retryIn: time.Minute, memberEdit: true, fallback: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				at := time.Now().UTC().Add(time.Hour)
				first := limitResumeTestSchedule(NewID(), at)
				retry := limitResumeTestSchedule(NewID(), at.Add(tc.retryIn))
				other := limitResumeTestSchedule(NewID(), at)
				outside := limitResumeTestSchedule(NewID(), at.Add(10*time.Minute))
				// All cases share one database. Isolate the request's candidate list by target.
				first.ReuseTarget, other.ReuseTarget, outside.ReuseTarget, retry.ReuseTarget = first.ID, first.ID, first.ID, first.ID
				first.CreatedAt = at.Add(-time.Hour).Format(time.RFC3339)
				other.CreatedAt = at.Add(-59 * time.Minute).Format(time.RFC3339)
				rows := []Schedule{first, outside}
				if tc.fallback {
					rows = append(rows, other)
				}
				for _, row := range rows {
					if err := st.CreateSchedule(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
				var wantFirst Schedule
				booking, created, err := st.BookLimitResume(ctx, retry, func(row Schedule) bool {
					slot, err := time.Parse(time.RFC3339, row.Spec)
					if err != nil || slot.Sub(at.Add(tc.retryIn)).Abs() >= 5*time.Minute || row.Prompt != first.Prompt {
						return false
					}
					if row.ID == first.ID {
						// Write on another Postgres connection after the transaction reads its candidates.
						if tc.memberEdit {
							edited := row
							edited.Prompt = "member edit"
							if err := st.UpdateSchedule(ctx, edited, row.Arm()); err != nil {
								t.Fatal(err)
							}
						} else if ok, err := st.RecordScheduleFire(ctx, row.ID, row.Arm(), NowTS(), "fired", "", false, NowTS()); err != nil || !ok {
							t.Fatalf("spend first candidate: updated=%v err=%v", ok, err)
						}
						var ok bool
						wantFirst, ok, err = st.GetSchedule(ctx, row.ID)
						if err != nil || !ok {
							t.Fatalf("read the changed candidate: exists=%v err=%v", ok, err)
						}
					}
					return true
				}, nil)
				if tc.fallback {
					if err != nil || created || booking.ID != other.ID || booking.NextRun != retry.NextRun {
						t.Fatalf("want the second candidate: row=%+v created=%v err=%v", booking, created, err)
					}
					persisted, ok, err := st.GetSchedule(ctx, other.ID)
					if err != nil || !ok || !reflect.DeepEqual(persisted, booking) {
						t.Fatalf("second candidate not committed: row=%+v exists=%v err=%v", persisted, ok, err)
					}
				} else if !errors.Is(err, ErrLimitResumeDue) || created {
					t.Fatalf("want a conflict: row=%+v created=%v err=%v", booking, created, err)
				}
				got, ok, err := st.GetSchedule(ctx, first.ID)
				if err != nil || !ok || !reflect.DeepEqual(got, wantFirst) {
					t.Fatalf("retry overwrote the first candidate: row=%+v exists=%v err=%v", got, ok, err)
				}
				if _, ok, err := st.GetSchedule(ctx, retry.ID); err != nil || ok {
					t.Fatalf("retry inserted a new booking: exists=%v err=%v", ok, err)
				}
			})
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
		got, created, err := st.BookLimitResume(ctx, retry, func(s Schedule) bool { return s.ID == held.ID }, nil)
		if err != nil || created || got.ID != held.ID || got.ManagedKind != ScheduleKindLimitResume ||
			got.ApprovalPending || got.NextRun != retry.NextRun || got.Generation != held.Generation+1 {
			t.Fatalf("retry did not release the held row: row=%+v created=%v err=%v", got, created, err)
		}
		if applied, err := st.ReleaseHeldLimitResume(ctx, held.ID, held.MembershipID, held.Generation, held.NextRun, NowTS()); err != nil || applied {
			t.Fatalf("reconciling the stale version overwrote the retry: applied=%v err=%v", applied, err)
		}
	})
}

func TestRecoverLimitResumesRollsBackSelection(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		slot := time.Now().UTC().Add(time.Hour)
		winner := limitResumeTestSchedule("winner", slot)
		winner.ManagedKind, winner.ApprovalPending = ScheduleKindLegacy, true
		duplicate := winner
		duplicate.ID = "duplicate"
		for _, row := range []Schedule{winner, duplicate} {
			if err := st.CreateSchedule(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		recover := func(stale bool) (int, int, error) {
			return st.RecoverLimitResumes(ctx, winner.MembershipID, winner.ReuseTarget, NowTS(), func(rows []Schedule) LimitResumeRecovery {
				var decision LimitResumeRecovery
				for _, row := range rows {
					if row.ID == winner.ID {
						decision.Release = append(decision.Release, row)
					} else {
						if stale {
							row.Generation++
						}
						decision.Delete = append(decision.Delete, row)
					}
				}
				return decision
			})
		}
		if released, removed, err := recover(true); released != 0 || removed != 0 || !errors.Is(err, ErrScheduleChanged) {
			t.Fatalf("stale selection: released=%d removed=%d err=%v", released, removed, err)
		}
		row, ok, err := st.GetSchedule(ctx, winner.ID)
		if err != nil || !ok || !row.ApprovalPending || row.Generation != winner.Generation {
			t.Fatalf("failed selection changed the winner: %+v, %v, %v", row, ok, err)
		}
		if released, removed, err := recover(false); released != 1 || removed != 1 || err != nil {
			t.Fatalf("selection: released=%d removed=%d err=%v", released, removed, err)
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
