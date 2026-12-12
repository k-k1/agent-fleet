package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCreateWakeScheduleConcurrentLimit(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, pg bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		owner := newRevokeFixture(t, st)
		now := NowTS()
		next := time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
		wake := Schedule{ID: "retry", MembershipID: owner.membership, TenantID: owner.tenant,
			SpecKind: "once", Spec: now, SessionMode: "wake", NextRun: now, Enabled: true}
		for _, attempt := range []struct{ id, status, nextRun string }{
			{id: "retry", status: "skipped_quota", nextRun: next},
			{id: "spent", status: "fired"},
		} {
			wake.ID = attempt.id
			if err := st.CreateSchedule(ctx, wake); err != nil {
				t.Fatal(err)
			}
			if ok, err := st.RecordWakeAttempt(ctx, wake, now, attempt.status, attempt.nextRun, nil); err != nil || !ok {
				t.Fatalf("record %s attempt: updated=%v err=%v", attempt.id, ok, err)
			}
		}
		ordinary, otherMember := wake, wake
		ordinary.ID, ordinary.SessionMode = "ordinary", "new"
		otherMember.ID, otherMember.MembershipID = "other-wake", "another-member"
		for _, sc := range []Schedule{ordinary, otherMember} {
			if err := st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
		}

		const limit = 2
		var gate *sqlTx
		var gatePID int
		if pg {
			var err error
			gate, err = st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback()
			if _, err := gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, "af:wake-schedule:"+owner.membership); err != nil {
				t.Fatal(err)
			}
			if err := gate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&gatePID); err != nil {
				t.Fatal(err)
			}
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, id := range []string{"wake-a", "wake-b"} {
			booking := wake
			booking.ID, booking.Spec, booking.NextRun = id, next, next
			go func() {
				<-start
				results <- st.CreateWakeSchedule(ctx, booking, limit)
			}()
		}
		close(start)
		if pg {
			// A fast insert could win the race even without the lock. Wait for both contenders.
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				var waiting int
				if err := st.db.QueryRowContext(ctx,
					`SELECT COUNT(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))`, gatePID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting == 2 {
					break
				}
				select {
				case err := <-results:
					t.Fatalf("registration bypassed the member's lock: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-tick.C:
				}
			}
			if err := gate.Commit(); err != nil {
				t.Fatal(err)
			}
		}
		first, second := <-results, <-results
		if first != nil {
			first, second = second, first
		}
		if first != nil || !errors.Is(second, ErrWakeScheduleLimit) {
			t.Fatalf("concurrent bookings returned %v and %v, want one success and one cap error", first, second)
		}
		rows, err := st.ListSchedules(ctx, owner.membership)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 4 {
			t.Fatalf("stored %d schedules, want the ordinary schedule, retry, spent booking and one new booking", len(rows))
		}
	})
}

func TestRecordWakeAttemptCommitsFailureNoticeWithDisarm(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		owner := newRevokeFixture(t, st)
		now := NowTS()
		wake := Schedule{ID: "wake", MembershipID: owner.membership, TenantID: owner.tenant,
			SpecKind: "once", Spec: now, SessionMode: "wake", NextRun: now, Enabled: true}
		if err := st.CreateSchedule(ctx, wake); err != nil {
			t.Fatal(err)
		}
		const kind = "watch-wake-failed"
		if err := st.InsertNotification(ctx, Notification{EventID: "older", Kind: kind, MembershipID: owner.membership, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		// Reject the new notice without making the schedule update fail.
		if _, err := st.db.ExecContext(ctx, `CREATE UNIQUE INDEX fail_wake_notice ON notification(kind)`); err != nil {
			t.Fatal(err)
		}
		var hooks int
		st.SetNotificationHook(func(n Notification) {
			hooks++
			readCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			row, ok, err := st.GetSchedule(readCtx, wake.ID)
			if err != nil || !ok || row.Enabled || n.MembershipID != owner.membership {
				t.Errorf("hook saw uncommitted or wrong-owner outcome: row=%+v notice=%+v err=%v", row, n, err)
			}
		})
		n := Notification{EventID: "failed", Kind: kind, CreatedAt: now}
		if advanced, err := st.RecordWakeAttempt(ctx, wake, now, "skipped_quota", "", &n); err == nil || advanced {
			t.Fatalf("failed notice advanced=%v err=%v", advanced, err)
		}
		if row, ok, err := st.GetSchedule(ctx, wake.ID); err != nil || !ok || !row.Enabled || row.NextRun != now || row.LastStatus != "" || hooks != 0 {
			t.Fatalf("write failure changed booking or sent a hook: row=%+v ok=%v hooks=%d err=%v", row, ok, hooks, err)
		}
		if _, err := st.db.ExecContext(ctx, `DROP INDEX fail_wake_notice`); err != nil {
			t.Fatal(err)
		}
		if advanced, err := st.RecordWakeAttempt(ctx, wake, now, "skipped_quota", "", &n); err != nil || !advanced {
			t.Fatalf("retry advanced=%v err=%v", advanced, err)
		}
		n.EventID = "stale"
		if advanced, err := st.RecordWakeAttempt(ctx, wake, now, "skipped_stopped", "", &n); err != nil || advanced {
			t.Fatalf("stale attempt advanced=%v err=%v", advanced, err)
		}
		if notes, err := st.ListNotifications(ctx, owner.membership, "", 10); err != nil || len(notes) != 2 || notes[0].EventID != "failed" || hooks != 1 {
			t.Fatalf("owner notifications=%+v hooks=%d err=%v", notes, hooks, err)
		}
	})
}

func TestRecordWakeAttemptDisarmsWithoutNotifyingInactiveOwner(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := t.Context()
		owner := newRevokeFixture(t, st)
		now := NowTS()
		wake := Schedule{ID: "wake", MembershipID: owner.membership, TenantID: owner.tenant,
			SpecKind: "once", Spec: now, SessionMode: "wake", NextRun: now, Enabled: true}
		if err := st.CreateSchedule(ctx, wake); err != nil {
			t.Fatal(err)
		}
		if err := st.SetMembershipStatus(ctx, owner.membership, "inactive"); err != nil {
			t.Fatal(err)
		}
		st.SetNotificationHook(func(n Notification) { t.Errorf("inactive owner's notice sent: %+v", n) })
		n := Notification{EventID: "failed", Kind: "watch-wake-failed", CreatedAt: now}
		// The scheduler can observe a failure before learning of a concurrent revocation.
		if advanced, err := st.RecordWakeAttempt(ctx, wake, now, "skipped_quota", "", &n); err != nil || !advanced {
			t.Fatalf("inactive booking advanced=%v err=%v", advanced, err)
		}
		if row, ok, err := st.GetSchedule(ctx, wake.ID); err != nil || !ok || row.Enabled || row.NextRun != "" {
			t.Fatalf("inactive owner's booking was not disarmed: row=%+v ok=%v err=%v", row, ok, err)
		}
		if notes, err := st.ListNotifications(ctx, owner.membership, "", 10); err != nil || len(notes) != 0 {
			t.Fatalf("inactive owner notifications=%+v err=%v", notes, err)
		}
	})
}
