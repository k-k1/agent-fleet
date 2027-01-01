package store

import (
	"context"
	"database/sql"
	"errors"
)

// AssistantWake is what the Control Plane holds to start a stopped workspace for the Assistant's daily
// summary (ADR 0159 decisions 5 and 12).
type AssistantWake struct {
	MembershipID string
	// Wake is the member's permission to start, Paused the switch that stops what the Assistant
	// starts by itself.
	Wake, Paused bool
	Hour         int
	Zone         string
	// Version rises with every change, and a booking names the one it was made under.
	Version int64
	// NextRun is the booked instant, "" for none, and NextDay the local date it is for. LastDay is the
	// newest date a start was committed for.
	NextRun, NextDay, LastDay string
	// ZoneSeq rises before the time zone can change, ZoneRead is the one Zone was read for.
	ZoneSeq, ZoneRead int64
	// ZoneHold is until when a change of the zone may be on its way, "" for none.
	ZoneHold string
}

// AssistantWakeStore keeps the bookings. Every write is a compare-and-set, so that two Control Plane
// replicas commit a date once and a change is not undone by a tick that read before it.
type AssistantWakeStore interface {
	AssistantWakeOf(ctx context.Context, membershipID string) (AssistantWake, bool, error)
	// SaveAssistantWake writes w over the row of version from, 0 for none, and never LastDay. false
	// means that nothing was written: the row changed, or the membership is gone.
	SaveAssistantWake(ctx context.Context, w AssistantWake, from int64) (bool, error)
	DueAssistantWakes(ctx context.Context, nowRFC string) ([]AssistantWake, error)
	// CommitAssistantStart is the one step that takes a date. judge reads the row inside the transaction
	// that then writes it, so that every change is before the decision or after it. It returns the next
	// booking, and false to write nothing. false from the call: nothing was committed.
	CommitAssistantStart(ctx context.Context, membershipID string, judge func(AssistantWake) (nextRun, nextDay string, ok bool)) (bool, error)
	// MarkAssistantZone says that the time zone may change or is about to be read again, and returns the
	// new ZoneSeq. hold, unless "", is until when the change may be on its way. Nothing is started until SettleAssistantZone of it, and a reading of an earlier one is
	// void. found is false without a row.
	MarkAssistantZone(ctx context.Context, membershipID, hold string) (seq int64, found bool, err error)
	// SettleAssistantZone says that Zone is what was read for seq, unless a newer one was marked.
	SettleAssistantZone(ctx context.Context, membershipID string, seq int64) error
	// UnreadAssistantZones are the allowed rows whose zone is still to be read or confirmed at now: none
	// that a change may still be on its way for.
	UnreadAssistantZones(ctx context.Context, nowRFC string) ([]AssistantWake, error)
	// ReleaseAssistantZone ends the hold, unless a newer one was set.
	ReleaseAssistantZone(ctx context.Context, membershipID, hold string) error
	// RebookAssistantWake moves the booking of w without taking a date.
	RebookAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) error
}

const assistantWakeCols = `SELECT membership_id, wake, paused, hour, zone, version, next_run, next_day, last_day, zone_seq, zone_read, zone_hold FROM assistant_wake`

func scanAssistantWake(row interface{ Scan(...any) error }) (AssistantWake, error) {
	var w AssistantWake
	var wake, paused int
	err := row.Scan(&w.MembershipID, &wake, &paused, &w.Hour, &w.Zone, &w.Version, &w.NextRun, &w.NextDay, &w.LastDay, &w.ZoneSeq, &w.ZoneRead, &w.ZoneHold)
	w.Wake, w.Paused = wake != 0, paused != 0
	return w, err
}

func (s *SQL) AssistantWakeOf(ctx context.Context, membershipID string) (AssistantWake, bool, error) {
	w, err := scanAssistantWake(s.db.QueryRowContext(ctx, assistantWakeCols+` WHERE membership_id=?`, membershipID))
	if errors.Is(err, sql.ErrNoRows) {
		return AssistantWake{}, false, nil
	}
	return w, err == nil, err
}

func (s *SQL) SaveAssistantWake(ctx context.Context, w AssistantWake, from int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The membership's row first, as its delete takes it (SaveAssistantFactLedger).
	res, err := tx.ExecContext(ctx, `UPDATE membership SET status=status WHERE id=?`, w.MembershipID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if from == 0 {
		res, err = tx.ExecContext(ctx, `INSERT INTO assistant_wake(membership_id, wake, paused, hour, zone, version, next_run, next_day, last_day)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, '') ON CONFLICT(membership_id) DO NOTHING`,
			w.MembershipID, b2i(w.Wake), b2i(w.Paused), w.Hour, w.Zone, w.Version, w.NextRun, w.NextDay)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE assistant_wake SET wake=?, paused=?, hour=?, zone=?, version=?, next_run=?, next_day=?
			WHERE membership_id=? AND version=?`,
			b2i(w.Wake), b2i(w.Paused), w.Hour, w.Zone, w.Version, w.NextRun, w.NextDay, w.MembershipID, from)
	}
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (s *SQL) MarkAssistantZone(ctx context.Context, membershipID, hold string) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE assistant_wake SET zone_seq=zone_seq+1, zone_hold=CASE WHEN ?='' THEN zone_hold ELSE ? END
		WHERE membership_id=?`, hold, hold, membershipID)
	if err != nil {
		return 0, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, false, err
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT zone_seq FROM assistant_wake WHERE membership_id=?`, membershipID).Scan(&seq); err != nil {
		return 0, false, err
	}
	return seq, true, tx.Commit()
}

func (s *SQL) SettleAssistantZone(ctx context.Context, membershipID string, seq int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET zone_read=? WHERE membership_id=? AND zone_seq=?`, seq, membershipID, seq)
	return err
}

func (s *SQL) UnreadAssistantZones(ctx context.Context, nowRFC string) ([]AssistantWake, error) {
	return s.assistantWakes(ctx, assistantWakeCols+` WHERE wake=1 AND (zone_seq!=zone_read OR zone_hold!='') AND zone_hold<=?`, nowRFC)
}

func (s *SQL) ReleaseAssistantZone(ctx context.Context, membershipID, hold string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET zone_hold='' WHERE membership_id=? AND zone_hold=?`, membershipID, hold)
	return err
}

func (s *SQL) DueAssistantWakes(ctx context.Context, nowRFC string) ([]AssistantWake, error) {
	return s.assistantWakes(ctx, assistantWakeCols+` WHERE wake=1 AND paused=0 AND zone_seq=zone_read AND next_run!='' AND next_run<=? ORDER BY next_run`, nowRFC)
}

func (s *SQL) assistantWakes(ctx context.Context, query string, args ...any) ([]AssistantWake, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssistantWake
	for rows.Next() {
		w, err := scanAssistantWake(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *SQL) CommitAssistantStart(ctx context.Context, membershipID string, judge func(AssistantWake) (string, string, bool)) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The write lock first, so that what judge reads is what is written over.
	res, err := tx.ExecContext(ctx, `UPDATE assistant_wake SET version=version WHERE membership_id=?`, membershipID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	w, err := scanAssistantWake(tx.QueryRowContext(ctx, assistantWakeCols+` WHERE membership_id=?`, membershipID))
	if err != nil {
		return false, err
	}
	nextRun, nextDay, ok := judge(w)
	if !ok {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE assistant_wake SET last_day=?, next_run=?, next_day=? WHERE membership_id=?`,
		w.NextDay, nextRun, nextDay, membershipID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *SQL) RebookAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET next_run=?, next_day=? WHERE membership_id=? AND version=? AND next_run=?`,
		nextRun, nextDay, w.MembershipID, w.Version, w.NextRun)
	return err
}
