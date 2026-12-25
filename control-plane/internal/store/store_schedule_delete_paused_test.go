package store

import (
	"context"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

// A pause, or an edit into another schedule, that commits while the conditional delete is under way
// keeps the row: the condition is judged on the row as it is when the delete takes it, not on an
// earlier read (#6936, #6993). Postgres only: SQLite runs
// one write at a time, so there the pause is over before the delete begins.
func TestConditionalDeleteSeesAWriteThatCommitsMeanwhile(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL: the race needs Postgres row locks")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	unlessPaused := st.DeleteScheduleUnlessPaused
	booking := LimitResumeBooking{Session: "a", Labels: []string{"l"}, Prompts: []string{"p"}}
	limitResume := func(ctx context.Context, id, membershipID string) (bool, error) {
		return st.DeleteLimitResume(ctx, id, membershipID, booking)
	}
	unpausedResume := func(ctx context.Context, id, membershipID string) (bool, error) {
		return st.DeleteLimitResumeUnlessPaused(ctx, id, membershipID, booking)
	}
	for _, tc := range []struct {
		name, write string
		del         func(ctx context.Context, id, membershipID string) (bool, error)
		deleted     bool
	}{
		{"a pause", `UPDATE schedule SET enabled=0, next_run='' WHERE id=?`, unlessPaused, false},
		{"an edit that leaves it armed", `UPDATE schedule SET spec_label='x' WHERE id=?`, unlessPaused, true},
		{"a pause of a session's resume", `UPDATE schedule SET enabled=0, next_run='' WHERE id=?`, limitResume, true},
		{"an edit of a session's resume into another schedule", `UPDATE schedule SET prompt='x', managed_kind='' WHERE id=?`, limitResume, false},
		{"a pause of a resume given up", `UPDATE schedule SET enabled=0, next_run='' WHERE id=?`, unpausedResume, false},
		{"an edit of a resume given up into another schedule", `UPDATE schedule SET prompt='x', managed_kind='' WHERE id=?`, unpausedResume, false},
		{"another time for a resume given up", `UPDATE schedule SET spec='2026-12-31T09:00:00Z', next_run='2026-12-31T09:00:00Z' WHERE id=?`, unpausedResume, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := Schedule{ID: "s_" + tc.name, MembershipID: "m1", TenantID: "default", SpecKind: "once", Spec: "2026-12-30T09:00:00Z",
				SpecLabel: "l", Prompt: "p", Enabled: true, NextRun: "2026-12-30T09:00:00Z", SessionMode: "reuse", ReuseTarget: "a",
				MissingTargetPolicy: "fail", OverlapPolicy: "skip", WakePolicy: "wake", ManagedKind: ScheduleKindLimitResume}
			if err := st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
			tx, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			var pid int
			if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, tc.write, sc.ID); err != nil {
				t.Fatal(err)
			}
			type result struct {
				deleted bool
				err     error
			}
			done := make(chan result, 1)
			go func() {
				ok, err := tc.del(ctx, sc.ID, sc.MembershipID)
				done <- result{ok, err}
			}()
			for waiting := false; !waiting; {
				if err := st.db.QueryRowContext(ctx,
					`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Fatalf("the delete never waited for the open write: %v", err)
				}
				time.Sleep(5 * time.Millisecond)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			r := <-done
			_, exists, err := st.GetSchedule(ctx, sc.ID)
			if r.err != nil || err != nil || r.deleted != tc.deleted || exists == tc.deleted {
				t.Errorf("deleted %v (%v), row there %v (%v); want deleted %v", r.deleted, r.err, exists, err, tc.deleted)
			}
		})
	}
}
