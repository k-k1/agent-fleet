package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// MCPCatalogStatusKey names one Registry version an MCP catalog definition was made from.
type MCPCatalogStatusKey struct {
	Registry, Name, Version string
}

// MCPCatalogStatus is the daily status check's row for one key (ADR 0150 decision 1). Times
// are Unix milliseconds.
type MCPCatalogStatus struct {
	MCPCatalogStatusKey
	// Snapshot is the last successful check, as the catalog wrote it; "" before the first.
	// CheckedAt is when it was taken, 0 before the first.
	Snapshot  string
	CheckedAt int64
	// AttemptAt is the last read, successful or not; Failures counts the reads that failed
	// since the last success; NextAt is when the next read is due.
	AttemptAt int64
	Failures  int
	NextAt    int64
	// SeenAt is when an add or a member's Console last named the key.
	SeenAt int64
}

// MCPCatalogStatusStore keeps the daily status check's rows. A member's definitions live only
// in their Agent's store, so there is a row per Registry version and none per member: the
// rows say nothing about who uses a version.
type MCPCatalogStatusStore interface {
	// SeeMCPCatalogStatus records that keys were named at now. A key without a row gets one,
	// due at once, while the table holds fewer than maxRows rows (two writers may pass the
	// bound by what they insert at once); created counts the rows made.
	SeeMCPCatalogStatus(ctx context.Context, keys []MCPCatalogStatusKey, now int64, maxRows int) (created int, err error)
	// ReadMCPCatalogStatus reads the rows of keys; a key without a row is absent from the map.
	ReadMCPCatalogStatus(ctx context.Context, keys []MCPCatalogStatusKey) (map[MCPCatalogStatusKey]MCPCatalogStatus, error)
	// DueMCPCatalogStatus lists up to limit rows due at now (next_at <= now), the longest
	// overdue first.
	DueMCPCatalogStatus(ctx context.Context, now int64, limit int) ([]MCPCatalogStatus, error)
	// RecordMCPCatalogCheck stores one read of key made at at. A non-empty snapshot is a
	// success: it replaces the last one, checked_at becomes at and failures 0. An empty one
	// is a failure: failures goes up by one and the last success is kept. Either way the
	// next read is due at nextAt.
	RecordMCPCatalogCheck(ctx context.Context, key MCPCatalogStatusKey, snapshot string, at, nextAt int64) error
	// PruneMCPCatalogStatus deletes the rows last seen before seenBefore.
	PruneMCPCatalogStatus(ctx context.Context, seenBefore int64) (int64, error)
}

const mcpCatalogStatusCols = `registry, name, version, snapshot, checked_at, attempt_at, failures, next_at, seen_at`

func scanMCPCatalogStatus(sc interface{ Scan(...any) error }) (MCPCatalogStatus, error) {
	var r MCPCatalogStatus
	err := sc.Scan(&r.Registry, &r.Name, &r.Version, &r.Snapshot, &r.CheckedAt, &r.AttemptAt, &r.Failures, &r.NextAt, &r.SeenAt)
	return r, err
}

func (s *SQL) SeeMCPCatalogStatus(ctx context.Context, keys []MCPCatalogStatusKey, now int64, maxRows int) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows := -1
	created := 0
	for _, k := range keys {
		res, err := tx.ExecContext(ctx,
			`UPDATE mcp_catalog_status SET seen_at=? WHERE registry=? AND name=? AND version=?`,
			now, k.Registry, k.Name, k.Version)
		if err != nil {
			return 0, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return 0, err
		} else if n > 0 {
			continue
		}
		if rows < 0 {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status`).Scan(&rows); err != nil {
				return 0, err
			}
		}
		if rows >= maxRows {
			continue
		}
		res, err = tx.ExecContext(ctx,
			`INSERT INTO mcp_catalog_status (registry, name, version, seen_at) VALUES(?, ?, ?, ?)
			 ON CONFLICT(registry, name, version) DO NOTHING`, k.Registry, k.Name, k.Version, now)
		if err != nil {
			return 0, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return 0, err
		} else if n == 1 {
			rows++
			created++
		}
	}
	return created, tx.Commit()
}

func (s *SQL) ReadMCPCatalogStatus(ctx context.Context, keys []MCPCatalogStatusKey) (map[MCPCatalogStatusKey]MCPCatalogStatus, error) {
	out := make(map[MCPCatalogStatusKey]MCPCatalogStatus, len(keys))
	for _, k := range keys {
		if _, done := out[k]; done {
			continue
		}
		r, err := scanMCPCatalogStatus(s.db.QueryRowContext(ctx,
			`SELECT `+mcpCatalogStatusCols+` FROM mcp_catalog_status WHERE registry=? AND name=? AND version=?`,
			k.Registry, k.Name, k.Version))
		switch {
		case err == nil:
			out[k] = r
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
	}
	return out, nil
}

func (s *SQL) DueMCPCatalogStatus(ctx context.Context, now int64, limit int) ([]MCPCatalogStatus, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mcpCatalogStatusCols+` FROM mcp_catalog_status WHERE next_at <= ?
		 ORDER BY next_at, registry, name, version LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPCatalogStatus
	for rows.Next() {
		r, err := scanMCPCatalogStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQL) RecordMCPCatalogCheck(ctx context.Context, key MCPCatalogStatusKey, snapshot string, at, nextAt int64) error {
	q := `UPDATE mcp_catalog_status SET failures=failures+1, attempt_at=?, next_at=? WHERE registry=? AND name=? AND version=?`
	args := []any{at, nextAt, key.Registry, key.Name, key.Version}
	if strings.TrimSpace(snapshot) != "" {
		q = `UPDATE mcp_catalog_status SET snapshot=?, checked_at=?, failures=0, attempt_at=?, next_at=?
			 WHERE registry=? AND name=? AND version=?`
		args = append([]any{snapshot, at}, args...)
	}
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

func (s *SQL) PruneMCPCatalogStatus(ctx context.Context, seenBefore int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM mcp_catalog_status WHERE seen_at < ?`, seenBefore)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
