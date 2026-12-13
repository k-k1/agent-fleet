package store

import (
	"context"
	"database/sql"
	"errors"
)

// ErrLimitResumeDue means all matching bookings were due or changed before they could be reused.
var ErrLimitResumeDue = errors.New("store: usage-limit resume booking is due or changed")

func (s *SQL) BookLimitResume(ctx context.Context, sc Schedule, matches func(Schedule) bool) (Schedule, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Schedule{}, false, err
	}
	defer tx.Rollback()

	if s.dialect == "sqlite" {
		// Reserve the writer before reading, including when another CP opened the same file.
		if _, err := tx.ExecContext(ctx, `UPDATE schedule SET enabled=enabled WHERE 1=0`); err != nil {
			return Schedule{}, false, err
		}
	} else {
		// Read Committed takes a fresh snapshot after waiting for the previous booking to commit.
		key := "af:limit-resume:" + sc.MembershipID + ":" + sc.ReuseTarget
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, key); err != nil {
			return Schedule{}, false, err
		}
	}
	rows, err := scanSchedules(tx.QueryContext(ctx, scheduleCols+`
		WHERE membership_id=? AND reuse_target=? AND enabled=1 AND (approval_pending=0 OR managed_kind=?)
		ORDER BY approval_pending, created_at`, sc.MembershipID, sc.ReuseTarget, ScheduleKindLegacy))
	if err != nil {
		return Schedule{}, false, err
	}
	matched := false
	for _, old := range rows {
		if !matches(old) {
			continue
		}
		matched = true
		// A resend can reach this CP before it has released the legacy row. Reuse
		// that ID so reconciliation cannot arm a second booking for the same stop.
		if old.ApprovalPending || old.Spec != sc.Spec {
			old, err = moveLimitResumeTime(ctx, tx, old, sc.Spec, sc.NextRun, NowTS())
		} else {
			old, err = s.readLimitResumeVersion(ctx, tx, old)
		}
		if errors.Is(err, ErrLimitResumeDue) {
			continue
		}
		if err != nil {
			return Schedule{}, false, err
		}
		return old, false, tx.Commit()
	}
	// A lost match is a conflict even when the request could otherwise insert a booking.
	if matched {
		return Schedule{}, false, ErrLimitResumeDue
	}
	sc.ManagedKind = ScheduleKindLimitResume
	if _, err := insertSchedule(ctx, tx, sc, ""); err != nil {
		return Schedule{}, false, err
	}
	return sc, true, tx.Commit()
}

func (s *SQL) readLimitResumeVersion(ctx context.Context, tx *sqlTx, old Schedule) (Schedule, error) {
	// An exact retry has no UPDATE to serialize it with the scheduler or member writes.
	// Lock its row through commit on Postgres. SQLite already holds the writer lock.
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR UPDATE"
	}
	current, err := scanSchedule(tx.QueryRowContext(ctx, scheduleCols+`
		WHERE id=? AND membership_id=? AND enabled=1 AND approval_pending=0 AND generation=? AND spec=?
		  AND next_run=? AND manual_fire_pending=? AND next_run<>''`+lock,
		old.ID, old.MembershipID, old.Generation, old.Spec, old.NextRun, b2i(old.ManualFirePending)))
	if errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, ErrLimitResumeDue
	}
	return current, err
}

func moveLimitResumeTime(ctx context.Context, q sqlExecQuery, old Schedule, spec, nextRun, now string) (Schedule, error) {
	// The scheduler and member writes do not take the booking lock. Compare the pending slot
	// before moving it so a concurrent fire, edit or pause cannot be undone by a resend.
	kind := old.ManagedKind
	if old.ApprovalPending {
		kind = ScheduleKindLimitResume
	}
	res, err := q.ExecContext(ctx,
		`UPDATE schedule SET spec=?, next_run=?, updated_at=?, generation=generation+1, rearmed_after_run=1,
			approval_pending=0, managed_kind=?
		 WHERE id=? AND membership_id=? AND enabled=1 AND approval_pending=? AND generation=? AND spec=?
		   AND next_run=? AND manual_fire_pending=? AND next_run>?`,
		spec, nextRun, now, kind, old.ID, old.MembershipID, b2i(old.ApprovalPending), old.Generation, old.Spec, old.NextRun, b2i(old.ManualFirePending), now)
	if err != nil {
		return Schedule{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Schedule{}, err
	}
	if n == 0 {
		return Schedule{}, ErrLimitResumeDue
	}
	old.Spec, old.NextRun, old.UpdatedAt = spec, nextRun, now
	old.ApprovalPending, old.ManagedKind = false, kind
	old.Generation++
	old.RearmedAfterRun = true
	return old, nil
}
