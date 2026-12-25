package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ErrLimitResumeDue means all matching bookings were due or changed before they could be reused.
var ErrLimitResumeDue = errors.New("store: usage-limit resume booking is due or changed")

// ErrLimitResumeAmbiguous means a retry cannot choose among unresolved legacy holds.
var ErrLimitResumeAmbiguous = errors.New("store: usage-limit resume booking needs a pending schedule ID")

func (s *SQL) beginLimitResume(ctx context.Context, membershipID, target string) (*sqlTx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if s.dialect == "sqlite" {
		// Reserve the writer before reading, including when another CP opened the same file.
		_, err = tx.ExecContext(ctx, `UPDATE schedule SET enabled=enabled WHERE 1=0`)
	} else {
		// Read Committed takes a fresh snapshot after waiting for the previous booking to commit.
		key := "af:limit-resume:" + membershipID + ":" + target
		_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, key)
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *SQL) BookLimitResume(ctx context.Context, sc Schedule, matches func(Schedule) bool, ambiguous func([]Schedule) bool) (Schedule, bool, error) {
	tx, err := s.beginLimitResume(ctx, sc.MembershipID, sc.ReuseTarget)
	if err != nil {
		return Schedule{}, false, err
	}
	defer tx.Rollback()

	rows, err := scanSchedules(tx.QueryContext(ctx, scheduleCols+`
		WHERE membership_id=? AND reuse_target=?
		  AND ((enabled=1 AND approval_pending=0) OR (managed_kind IN (?, ?, ?) AND (enabled=1 OR last_run<>'')))
		ORDER BY approval_pending, created_at`, sc.MembershipID, sc.ReuseTarget, ScheduleKindLegacy, ScheduleKindLimitResumeHeld, ScheduleKindLimitResume))
	if err != nil {
		return Schedule{}, false, err
	}
	blocked := ambiguous != nil && ambiguous(rows)
	matched := false
	for _, old := range rows {
		if !old.Enabled || (blocked && old.ApprovalPending) || !matches(old) {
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
		if sc.BookingOp != "" && sc.BookingOp != old.BookingOp {
			// The generation stays: this changes neither what a member approved nor when it runs.
			if _, err := tx.ExecContext(ctx, `UPDATE schedule SET booking_op=? WHERE id=?`, sc.BookingOp, old.ID); err != nil {
				return Schedule{}, false, err
			}
			old.BookingOp = sc.BookingOp
		}
		return old, false, tx.Commit()
	}
	if blocked {
		return Schedule{}, false, ErrLimitResumeAmbiguous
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

func (s *SQL) LimitResumeByOp(ctx context.Context, membershipID, op string) (Schedule, bool, error) {
	if op == "" {
		return Schedule{}, false, nil // every row without an op would match
	}
	sc, err := scanSchedule(s.db.QueryRowContext(ctx, scheduleCols+`
		WHERE membership_id=? AND booking_op=? ORDER BY created_at DESC, id LIMIT 1`, membershipID, op))
	if errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, false, nil
	}
	return sc, err == nil, err
}

// LimitResumeBooking names one session's usage-limit resume to DeleteLimitResume: the labels and the
// prompts the CP gives such a row (schedlimit.BookingOf).
type LimitResumeBooking struct {
	Session         string
	Labels, Prompts []string
}

// trimmedSpace is every character strings.TrimSpace takes off, which SQL's TRIM does not by itself.
const trimmedSpace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

func (s *SQL) DeleteLimitResume(ctx context.Context, id, membershipID string, b LimitResumeBooking) (bool, error) {
	return s.deleteLimitResumeIf(ctx, id, membershipID, b, "")
}

func (s *SQL) DeleteLimitResumeUnlessPaused(ctx context.Context, id, membershipID string, b LimitResumeBooking) (bool, error) {
	return s.deleteLimitResumeIf(ctx, id, membershipID, b, " AND "+scheduleNotPaused)
}

// deleteLimitResumeIf holds schedlimit.IsBooking as SQL, for the one session. The two must agree: a row
// only this one takes for a booking is a person's schedule deleted, and one only IsBooking does outlives
// its session. TestScheduleDeleteLimitResumeAgreesWithIsBooking compares them field by field. also is a
// further condition without parameters.
func (s *SQL) deleteLimitResumeIf(ctx context.Context, id, membershipID string, b LimitResumeBooking, also string) (bool, error) {
	if b.Session == "" || len(b.Labels) == 0 || len(b.Prompts) == 0 {
		return false, nil
	}
	args := []any{id, membershipID, b.Session, ScheduleKindLegacy, ScheduleKindLimitResumeHeld, ScheduleKindLimitResume}
	in := func(vals []string) string {
		for _, v := range vals {
			args = append(args, v)
		}
		return "(?" + strings.Repeat(", ?", len(vals)-1) + ")"
	}
	labels := in(b.Labels)
	args = append(args, trimmedSpace)
	prompts := in(b.Prompts)
	return affected(s.db.ExecContext(ctx,
		`DELETE FROM schedule WHERE id=? AND membership_id=? AND reuse_target=? AND managed_kind IN (?, ?, ?)
		   AND spec_kind='once' AND session_mode='reuse' AND missing_target_policy='fail'
		   AND overlap_policy='skip' AND wake_policy='wake'
		   AND report=0 AND stop_after_run=0 AND silent=0 AND new_branch=0
		   AND gate_kind='' AND gate_spec='' AND owner_conv='' AND rotation='' AND repo='' AND worktree=''
		   AND model='' AND route='' AND route_connection='' AND deliver_to IN ('', 'operator')
		   AND spec_label IN `+labels+` AND TRIM(prompt, ?) IN `+prompts+also, args...))
}

// LimitResumeRecovery applies a decision to the same held versions used to make it.
type LimitResumeRecovery struct {
	Hold, Release, Delete []Schedule
}

func (s *SQL) RecoverLimitResumes(ctx context.Context, membershipID, target, updatedAt string, decide func([]Schedule) LimitResumeRecovery) (released, removed int, err error) {
	tx, err := s.beginLimitResume(ctx, membershipID, target)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR UPDATE"
	}
	rows, err := scanSchedules(tx.QueryContext(ctx, scheduleCols+`
		WHERE membership_id=? AND reuse_target=? AND spec_kind='once'
		  AND managed_kind IN (?, ?, ?)
		ORDER BY id`+lock, membershipID, target, ScheduleKindLegacy, ScheduleKindLimitResumeHeld, ScheduleKindLimitResume))
	if err != nil {
		return 0, 0, err
	}
	decision := decide(rows)
	for _, row := range decision.Hold {
		// A durable mark keeps a remaining row held after its sibling is edited or deleted.
		res, err := tx.ExecContext(ctx, `UPDATE schedule SET managed_kind=?, generation=generation+1
			WHERE id=? AND membership_id=? AND approval_pending=1 AND generation=?`,
			ScheduleKindLimitResumeHeld, row.ID, row.MembershipID, row.Generation)
		if err != nil {
			return 0, 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if n != 1 {
			return 0, 0, ErrScheduleChanged
		}
	}
	for _, row := range decision.Release {
		ok, err := approveSchedule(ctx, tx, row.ID, row.MembershipID, row.Generation, row.NextRun, updatedAt, ScheduleKindLimitResume)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, ErrScheduleChanged
		}
	}
	for _, row := range decision.Delete {
		ok, err := deleteHeldSchedule(ctx, tx, row.ID, row.MembershipID, row.Generation, "system", "")
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, ErrScheduleChanged
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(decision.Release), len(decision.Delete), nil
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
