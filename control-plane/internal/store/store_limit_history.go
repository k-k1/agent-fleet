package store

// Persistence of the subscription limit history (ADR 0148 decision 1). The decisions are the
// pure functions in limit_history.go. This file loads the series' newest run and earlier
// windows, applies the decision, prunes and reads.

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LimitClockSkew bounds how far in the future an observation may claim to be, and is the margin
// history keeps after a board is switched back on (an Agent clock running ahead of the CP's
// could otherwise bring an off-period reading in).
const LimitClockSkew = 5 * time.Minute

// Counters (cp_counter) for what history leaves out and cannot show: a newer reading of an
// older window, and a re-report of an earlier window.
const (
	LimitHistoryDroppedCounter = "limit_history_dropped"
)

// Caps of one read. A series is (kind, unit, epoch).
const (
	LimitHistoryMaxSpan          = 90 * 24 * time.Hour
	LimitHistoryMaxRowsPerSeries = 2000
)

// ErrLimitHistorySpan is returned for a span that is empty, malformed or longer than the cap.
var ErrLimitHistorySpan = errors.New("limit history: bad span")

// appendLimitHistory appends the history-bound observations of one call. It runs inside the
// RecordLimitObservations transaction, under the tenant and (membership, kind) locks.
func (s *SQL) appendLimitHistory(ctx context.Context, tx *sqlTx, membershipID, kind, epoch, epochSince, at string, sw limitSwitch, obs []LimitObservation) error {
	now, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return nil
	}
	for _, o := range obs {
		if !o.History || !limitHistoryTakes(o.ObservedAt, sw.ResumedAt, now, LimitClockSkew) {
			continue
		}
		in := limitHistoryObs{UsedPct: o.UsedPct, Reset: o.ResetsAt, ResetApprox: o.ResetApprox,
			Mins: o.WindowMins, At: o.ObservedAt, EpochSince: epochSince, Period: sw.Period}
		tail, err := limitTail(ctx, tx, s.dialect, membershipID, kind, o.Unit, epoch)
		if err != nil {
			return err
		}
		var earlier []limitWindow
		if tail != nil && in.Mins != 0 && tail.WindowMins != 0 && in.Mins != tail.WindowMins {
			if earlier, err = limitWindows(ctx, tx, membershipID, kind, o.Unit, epoch); err != nil {
				return err
			}
		}
		d := decideLimitRun(tail, earlier, in)
		switch d.Action {
		case limitRunDrop:
			if _, err := tx.ExecContext(ctx, `INSERT INTO cp_counter(name, value) VALUES(?, 1)
				ON CONFLICT(name) DO UPDATE SET value = cp_counter.value + 1`, LimitHistoryDroppedCounter); err != nil {
				return err
			}
		case limitRunExtend:
			res, err := tx.ExecContext(ctx, `UPDATE limit_history_run SET last_observed_at=?
				WHERE membership_id=? AND kind=? AND unit=? AND epoch=? AND first_observed_at=? AND last_observed_at < ?`,
				in.At, membershipID, kind, o.Unit, epoch, tail.FirstObservedAt, in.At)
			if err != nil {
				return err
			}
			// A same-second refinement moves no last_observed_at, so only a later observation
			// can find the tail gone. The tail is locked on Postgres, so this is the belt.
			if n, _ := res.RowsAffected(); n == 0 && in.At > tail.LastObservedAt {
				if err := insertLimitRun(ctx, tx, membershipID, kind, o.Unit, epoch, epochSince, d.Window, in); err != nil {
					return err
				}
			}
		case limitRunNew:
			if err := insertLimitRun(ctx, tx, membershipID, kind, o.Unit, epoch, epochSince, d.Window, in); err != nil {
				return err
			}
		}
		if (d.Action == limitRunExtend || d.Action == limitRunNew) && d.Refined {
			// The window's reset and length belong to the window, not to one run.
			if _, err := tx.ExecContext(ctx, `UPDATE limit_history_run SET window_reset=?, reset_approx=?, window_mins=?
				WHERE membership_id=? AND kind=? AND unit=? AND epoch=? AND window_id=?`,
				d.Window.Reset, b2i(d.Window.ResetApprox), d.Window.Mins, membershipID, kind, o.Unit, epoch, d.Window.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func insertLimitRun(ctx context.Context, tx *sqlTx, membershipID, kind, unit, epoch, epochSince string, w limitWindow, in limitHistoryObs) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO limit_history_run
		(membership_id, kind, unit, epoch, epoch_since, window_id, window_reset, reset_approx, window_mins,
		 used_pct, first_observed_at, last_observed_at, period)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		membershipID, kind, unit, epoch, epochSince, w.ID, w.Reset, b2i(w.ResetApprox),
		w.Mins, in.UsedPct, in.At, in.At, in.Period)
	return err
}

const limitRunCols = `membership_id, kind, unit, epoch, epoch_since, window_id, window_reset, reset_approx, window_mins,
	used_pct, first_observed_at, last_observed_at, period`

func scanLimitRun(sc interface{ Scan(...any) error }) (LimitRun, error) {
	var r LimitRun
	var approx int
	err := sc.Scan(&r.MembershipID, &r.Kind, &r.Unit, &r.Epoch, &r.EpochSince, &r.WindowID, &r.WindowReset, &approx,
		&r.WindowMins, &r.UsedPct, &r.FirstObservedAt, &r.LastObservedAt, &r.Period)
	r.ResetApprox = approx != 0
	return r, err
}

// limitTail is the series' newest run, nil for an empty series.
func limitTail(ctx context.Context, tx *sqlTx, dialect, membershipID, kind, unit, epoch string) (*LimitRun, error) {
	// On Postgres the tail is locked: a prune that picked it as expired waits (it skips locked
	// rows) instead of deleting the run this append is about to extend.
	lock := ""
	if dialect == "postgres" {
		lock = " FOR UPDATE"
	}
	r, err := scanLimitRun(tx.QueryRowContext(ctx, `SELECT `+limitRunCols+` FROM limit_history_run
		WHERE membership_id=? AND kind=? AND unit=? AND epoch=?
		ORDER BY last_observed_at DESC, first_observed_at DESC LIMIT 1`+lock, membershipID, kind, unit, epoch))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// limitWindows lists the series' windows, one entry per window id.
func limitWindows(ctx context.Context, tx *sqlTx, membershipID, kind, unit, epoch string) ([]limitWindow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT window_id, window_reset, reset_approx, window_mins FROM limit_history_run
		WHERE membership_id=? AND kind=? AND unit=? AND epoch=?`, membershipID, kind, unit, epoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []limitWindow
	for rows.Next() {
		var w limitWindow
		var approx int
		if err := rows.Scan(&w.ID, &w.Reset, &approx, &w.Mins); err != nil {
			return nil, err
		}
		w.ResetApprox = approx != 0
		out = append(out, w)
	}
	return out, rows.Err()
}

// LimitHistoryDropped is how many observations history left out as a re-report or a newer
// reading of an older window.
func (s *SQL) LimitHistoryDropped(ctx context.Context) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT value FROM cp_counter WHERE name=?`, LimitHistoryDroppedCounter).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

func (s *SQL) PruneLimitHistory(ctx context.Context, before string, limit int) (int, error) {
	// On Postgres the candidates are locked with SKIP LOCKED, so a run an append holds (it locks
	// its tail) is left for the next sweep, and the outer condition re-checks the expiry on the
	// row as it is when deleted: an append that extended the run and committed first keeps it.
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR UPDATE SKIP LOCKED"
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM limit_history_run WHERE (membership_id, kind, unit, epoch, first_observed_at) IN
		(SELECT membership_id, kind, unit, epoch, first_observed_at FROM limit_history_run
		 WHERE last_observed_at < ? ORDER BY last_observed_at LIMIT ?`+lock+`) AND last_observed_at < ?`, before, limit, before)
	return rowsDeleted(res, err)
}

// LimitHistoryQuery asks for the runs of one (membership, kind) overlapping [From, To]
// (RFC3339). A run is returned when first_observed_at <= To and last_observed_at >= From, so the
// run that straddles an edge is included whole: the caller clips it, and a clipped edge is not
// an observation. Caps: the span is at most LimitHistoryMaxSpan, and a series (unit, epoch)
// returns its newest LimitHistoryMaxRowsPerSeries runs.
type LimitHistoryQuery struct {
	MembershipID, Kind, From, To string
}

// LimitHistory is a read's answer. Truncated says some series hit the row cap, so its oldest
// runs in the span are missing.
type LimitHistory struct {
	Runs      []LimitRun
	Truncated bool
}

func (s *SQL) ListLimitHistory(ctx context.Context, q LimitHistoryQuery) (LimitHistory, error) {
	from, err1 := time.Parse(time.RFC3339, q.From)
	to, err2 := time.Parse(time.RFC3339, q.To)
	if err1 != nil || err2 != nil || to.Before(from) || to.Sub(from) > LimitHistoryMaxSpan {
		return LimitHistory{}, ErrLimitHistorySpan
	}
	// The stored times are UTC seconds compared as strings, so the bounds are brought to that
	// form: the same instant in another offset or with a fraction must read the same rows.
	// Rounded inward-out (From up, To down) so a fraction never admits a run it does not reach.
	to = to.UTC().Truncate(time.Second)
	from = from.UTC()
	if f := from.Truncate(time.Second); !f.Equal(from) {
		from = f.Add(time.Second)
	}
	// The two rounded bounds go to the two inequalities independently: a positive interval inside
	// one second still overlaps a run that spans it, even though From rounded past To.
	q.From, q.To = from.Format(time.RFC3339), to.Format(time.RFC3339)
	// The newest runs of each series win the cap, so the chart's recent end is never the part
	// that is missing. One more than the cap is read to tell "exactly the cap" from "more".
	rows, err := s.db.QueryContext(ctx, `SELECT `+limitRunCols+` FROM (
			SELECT `+limitRunCols+`, ROW_NUMBER() OVER (PARTITION BY unit, epoch ORDER BY last_observed_at DESC, first_observed_at DESC) AS rn
			FROM limit_history_run
			WHERE membership_id=? AND kind=? AND first_observed_at <= ? AND last_observed_at >= ?) t
		WHERE rn <= ? ORDER BY unit, epoch, first_observed_at`,
		q.MembershipID, q.Kind, q.To, q.From, LimitHistoryMaxRowsPerSeries+1)
	if err != nil {
		return LimitHistory{}, err
	}
	defer rows.Close()
	var out LimitHistory
	type key struct{ unit, epoch string }
	counts := map[key]int{}
	var all []LimitRun
	for rows.Next() {
		r, err := scanLimitRun(rows)
		if err != nil {
			return LimitHistory{}, err
		}
		counts[key{r.Unit, r.Epoch}]++
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return LimitHistory{}, err
	}
	// all is ordered oldest first per series: when a series read cap+1 rows its first one is the
	// extra and goes.
	seen := map[key]int{}
	for _, r := range all {
		k := key{r.Unit, r.Epoch}
		seen[k]++
		if counts[k] > LimitHistoryMaxRowsPerSeries {
			out.Truncated = true
			if seen[k] == 1 {
				continue
			}
		}
		out.Runs = append(out.Runs, r)
	}
	return out, nil
}
