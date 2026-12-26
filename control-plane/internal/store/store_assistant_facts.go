package store

import (
	"context"
	"database/sql"
	"errors"
)

// AssistantFactStore keeps the ledger of the Control Plane's facts for the Assistant (ADR 0159
// decision 3). The document is internal/assistfacts'; the store only guards its order.
type AssistantFactStore interface {
	// AssistantFactLedger answers a membership's ledger and its revision, "" and 0 for none.
	AssistantFactLedger(ctx context.Context, membershipID string) (body string, rev int64, err error)
	// SaveAssistantFactLedger writes body over the ledger read at rev. false means that nothing was
	// written: another collection wrote since, or the membership is gone.
	SaveAssistantFactLedger(ctx context.Context, membershipID, body string, rev int64) (bool, error)
}

func (s *SQL) AssistantFactLedger(ctx context.Context, membershipID string) (string, int64, error) {
	var body string
	var rev int64
	err := s.db.QueryRowContext(ctx, `SELECT body, rev FROM assistant_fact_ledger WHERE membership_id=?`, membershipID).Scan(&body, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	return body, rev, err
}

func (s *SQL) SaveAssistantFactLedger(ctx context.Context, membershipID, body string, rev int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The membership's row first, as its delete takes it: a write that waited on the delete would
	// otherwise leave a row for a membership that is gone.
	res, err := tx.ExecContext(ctx, `UPDATE membership SET status=status WHERE id=?`, membershipID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if rev == 0 {
		res, err = tx.ExecContext(ctx, `INSERT INTO assistant_fact_ledger(membership_id, rev, body) VALUES(?, 1, ?)
			ON CONFLICT(membership_id) DO NOTHING`, membershipID, body)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE assistant_fact_ledger SET rev=rev+1, body=? WHERE membership_id=? AND rev=?`,
			body, membershipID, rev)
	}
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	return true, tx.Commit()
}
