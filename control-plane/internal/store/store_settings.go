package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SettingsStore is a small kv for deployment-wide toggles such as the egress
// mode (docs/log/20 M3). GetSetting returns "" when unset. ListSettingKeys /
// DeleteSetting exist for prefix-scoped cursors (claude audit) so stale keys
// don't accumulate forever.
type SettingsStore interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	ListSettingKeys(ctx context.Context, prefix string) ([]string, error)
	DeleteSetting(ctx context.Context, key string) error
}

// AuditedSettingStore writes a deployment switch together with the audit row that names it.
type AuditedSettingStore interface {
	// SetSettingAudited writes the setting and the audit row in ONE transaction: both land or
	// neither does, so the log never records a change that did not happen and a switch never
	// moves unrecorded. A failure of the audit row wraps ErrAuditWrite, which is how a caller
	// tells "refused, nothing was changed" (503) from a settings fault (500).
	SetSettingAudited(ctx context.Context, key, value string, a AuditLog) error
}

// ErrAuditWrite marks a failure of an audited write (SetSettingAudited and the other *Audited
// store calls) that came from the audit row. The transaction has rolled back, so the change
// it carried did not happen either.
var ErrAuditWrite = errors.New("audit row could not be written")

func (s *SQL) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM deployment_setting WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (s *SQL) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO deployment_setting(key, value) VALUES(?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *SQL) SetSettingAudited(ctx context.Context, key, value string, a AuditLog) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertAuditRow(ctx, tx, a); err != nil {
		return fmt.Errorf("%w: %w", ErrAuditWrite, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO deployment_setting(key, value) VALUES(?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return err
	}
	return tx.Commit()
}

// ListSettingKeys returns keys starting with prefix. LIKE narrows the scan but
// `_` in the prefix is a LIKE wildcard, so the literal-prefix check in Go is
// what actually decides membership.
func (s *SQL) ListSettingKeys(ctx context.Context, prefix string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key FROM deployment_setting WHERE key LIKE ? ORDER BY key`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

func (s *SQL) DeleteSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM deployment_setting WHERE key=?`, key)
	return err
}
