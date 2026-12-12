package store

import (
	"context"
	"testing"
	"time"
)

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
