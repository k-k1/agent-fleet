package store

import (
	"context"
	"database/sql"
	"errors"
)

// ErrLimitResumeDue means a matched booking could not be armed or moved because it is due or changed.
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
	for _, old := range rows {
		if !matches(old) {
			continue
		}
		// A resend can reach this CP before it has released the legacy row. Reuse
		// that ID so reconciliation cannot arm a second booking for the same stop.
		if old.ApprovalPending || old.Spec != sc.Spec {
			old, err = moveLimitResumeTime(ctx, tx, old, sc.Spec, sc.NextRun, NowTS())
			if err != nil {
				return Schedule{}, false, err
			}
		}
		return old, false, tx.Commit()
	}
	sc.ManagedKind = ScheduleKindLimitResume
	if _, err := insertSchedule(ctx, tx, sc, ""); err != nil {
		return Schedule{}, false, err
	}
	return sc, true, tx.Commit()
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
		 WHERE id=? AND membership_id=? AND enabled=1 AND approval_pending=? AND generation=? AND spec=? AND next_run=? AND next_run>?`,
		spec, nextRun, now, kind, old.ID, old.MembershipID, b2i(old.ApprovalPending), old.Generation, old.Spec, old.NextRun, now)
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
