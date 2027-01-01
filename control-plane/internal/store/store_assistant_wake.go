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
	// newest date that was taken.
	NextRun, NextDay, LastDay string
	// StartDay and StartVersion are the booking a start was last decided for.
	StartDay     string
	StartVersion int64
}

// AssistantWakeStore keeps the bookings. Every write is a compare-and-set, so that two Control Plane
// replicas take a date once and a change is not undone by a tick that read before it.
type AssistantWakeStore interface {
	AssistantWakeOf(ctx context.Context, membershipID string) (AssistantWake, bool, error)
	// SaveAssistantWake writes w over the row of version from, 0 for none, and never LastDay. false
	// means that nothing was written: the row changed, or the membership is gone.
	SaveAssistantWake(ctx context.Context, w AssistantWake, from int64) (bool, error)
	DueAssistantWakes(ctx context.Context, nowRFC string) ([]AssistantWake, error)
	// TakeAssistantWake takes the date of the booking w and books next. false: another took it, the row
	// changed, or the date was taken before.
	TakeAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) (bool, error)
	// DecideAssistantStart records that the workspace is about to be started for the date of w. false: the
	// permission was withdrawn, the switch paused or the row changed, and nothing may be started. It
	// writes the row, so every change of the member's is either before this decision or after it.
	DecideAssistantStart(ctx context.Context, w AssistantWake) (bool, error)
	// RebookAssistantWake moves the booking of w without taking a date.
	RebookAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) error
}

const assistantWakeCols = `SELECT membership_id, wake, paused, hour, zone, version, next_run, next_day, last_day, start_day, start_version FROM assistant_wake`

func scanAssistantWake(row interface{ Scan(...any) error }) (AssistantWake, error) {
	var w AssistantWake
	var wake, paused int
	err := row.Scan(&w.MembershipID, &wake, &paused, &w.Hour, &w.Zone, &w.Version, &w.NextRun, &w.NextDay, &w.LastDay, &w.StartDay, &w.StartVersion)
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

func (s *SQL) DueAssistantWakes(ctx context.Context, nowRFC string) ([]AssistantWake, error) {
	rows, err := s.db.QueryContext(ctx, assistantWakeCols+` WHERE wake=1 AND paused=0 AND next_run!='' AND next_run<=? ORDER BY next_run`, nowRFC)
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

func (s *SQL) TakeAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET last_day=?, next_run=?, next_day=?
		WHERE membership_id=? AND version=? AND next_run=? AND last_day<?`,
		w.NextDay, nextRun, nextDay, w.MembershipID, w.Version, w.NextRun, w.NextDay)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQL) DecideAssistantStart(ctx context.Context, w AssistantWake) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET start_day=?, start_version=?
		WHERE membership_id=? AND version=? AND wake=1 AND paused=0`,
		w.NextDay, w.Version, w.MembershipID, w.Version)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQL) RebookAssistantWake(ctx context.Context, w AssistantWake, nextRun, nextDay string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE assistant_wake SET next_run=?, next_day=? WHERE membership_id=? AND version=? AND next_run=?`,
		nextRun, nextDay, w.MembershipID, w.Version, w.NextRun)
	return err
}
