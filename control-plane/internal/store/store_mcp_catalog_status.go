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
	// Status, StatusMessage and StatusAt are the last successful read of the exact version
	// (the Registry's status, or "missing"), recorded even when the check's other reads fail.
	Status        string
	StatusMessage string
	StatusAt      int64
	// Snapshot is the last check whose reads all succeeded, as the catalog wrote it; "" before
	// the first. CheckedAt is when it was taken, 0 before the first.
	Snapshot  string
	CheckedAt int64
	// AttemptAt is the last read, successful or not; Failures counts the checks that failed
	// since the last whole one; NextAt is when the next read is due.
	AttemptAt int64
	Failures  int
	NextAt    int64
}

// MCPCatalogClaimBudget bounds what claims may make the Control Plane read.
type MCPCatalogClaimBudget struct {
	// PerMembership and PerTenant bound the claims a membership and a tenant hold; Rows bounds
	// the status rows.
	PerMembership, PerTenant, Rows int
}

// MCPCatalogStatusStore keeps the daily status check's rows and the claims on them. A row is
// shared by every membership that holds a definition of its version; a claim is one
// membership's, and dates what that member may see of the row.
type MCPCatalogStatusStore interface {
	// ClaimMCPCatalogStatus records that membership (of tenant) holds definitions of keys, at
	// now, and returns each key's claimed_at; a key missing from the map is not claimed (over
	// a budget). A key already claimed has its seen_at refreshed. A new claim is made while
	// the membership and the tenant hold fewer claims than their budgets and the table holds
	// fewer rows than its own, whether or not the key has a row, so that a refusal says
	// nothing about other members' versions. A new claim makes the key's row due at now with
	// no failures counted, as a new row is: the claimer's first answer is a check made after
	// the claim, never an older one. The claims are made in one transaction under a lock
	// every claim takes, so concurrent claims never pass a budget. made counts the new claims.
	ClaimMCPCatalogStatus(ctx context.Context, membershipID, tenantID string, keys []MCPCatalogStatusKey, now int64,
		b MCPCatalogClaimBudget) (claimedAt map[MCPCatalogStatusKey]int64, made int, err error)
	// ReleaseMCPCatalogClaims deletes membership's claims on keys other than keep: the
	// definitions its Agent no longer holds.
	ReleaseMCPCatalogClaims(ctx context.Context, membershipID string, keep []MCPCatalogStatusKey) error
	// ReadMCPCatalogStatus reads the rows of keys; a key without a row is absent from the map.
	ReadMCPCatalogStatus(ctx context.Context, keys []MCPCatalogStatusKey) (map[MCPCatalogStatusKey]MCPCatalogStatus, error)
	// DueMCPCatalogStatus lists up to limit rows due at now (next_at <= now), the longest
	// overdue first.
	DueMCPCatalogStatus(ctx context.Context, now int64, limit int) ([]MCPCatalogStatus, error)
	// RecordMCPCatalogVersion stores a successful read of key's exact version made at at.
	RecordMCPCatalogVersion(ctx context.Context, key MCPCatalogStatusKey, status, message string, at int64) error
	// RecordMCPCatalogCheck stores one check of key made at at. A non-empty snapshot is a
	// whole check: it replaces the last one, checked_at becomes at and failures 0. An empty
	// one is a failure: failures goes up by one and the last whole check is kept. Either way
	// the next read is due at nextAt.
	RecordMCPCatalogCheck(ctx context.Context, key MCPCatalogStatusKey, snapshot string, at, nextAt int64) error
	// PruneMCPCatalogStatus deletes the claims last seen before seenBefore, then the rows no
	// claim names, and returns how many rows went.
	PruneMCPCatalogStatus(ctx context.Context, seenBefore int64) (int64, error)
}

const mcpCatalogStatusCols = `registry, name, version, status, status_message, status_at, snapshot, checked_at, attempt_at, failures, next_at`

func scanMCPCatalogStatus(sc interface{ Scan(...any) error }) (MCPCatalogStatus, error) {
	var r MCPCatalogStatus
	err := sc.Scan(&r.Registry, &r.Name, &r.Version, &r.Status, &r.StatusMessage, &r.StatusAt, &r.Snapshot,
		&r.CheckedAt, &r.AttemptAt, &r.Failures, &r.NextAt)
	return r, err
}

func (s *SQL) ClaimMCPCatalogStatus(ctx context.Context, membershipID, tenantID string, keys []MCPCatalogStatusKey, now int64,
	b MCPCatalogClaimBudget) (map[MCPCatalogStatusKey]int64, int, error) {
	out := make(map[MCPCatalogStatusKey]int64, len(keys))
	if len(keys) == 0 {
		return out, 0, nil
	}
	var opts *sql.TxOptions
	if s.dialect == "postgres" {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	// One lock for every claim: the budgets count rows across memberships, tenants and keys,
	// which no row lock covers. Under read committed, the counts below are read after the lock
	// and so see every claim committed before it. SQLite runs one writer at a time already.
	if s.dialect == "postgres" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, "af:mcp-catalog-claim"); err != nil {
			return nil, 0, err
		}
	}
	var mine, tenant, rows int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_claim WHERE membership_id=?`, membershipID).Scan(&mine); err != nil {
		return nil, 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_claim WHERE tenant_id=?`, tenantID).Scan(&tenant); err != nil {
		return nil, 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status`).Scan(&rows); err != nil {
		return nil, 0, err
	}
	made := 0
	for _, k := range keys {
		if _, done := out[k]; done {
			continue
		}
		var at int64
		err := tx.QueryRowContext(ctx,
			`UPDATE mcp_catalog_claim SET seen_at=? WHERE membership_id=? AND registry=? AND name=? AND version=? RETURNING claimed_at`,
			now, membershipID, k.Registry, k.Name, k.Version).Scan(&at)
		if err == nil {
			out[k] = at
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, 0, err
		}
		if mine >= b.PerMembership || tenant >= b.PerTenant || rows >= b.Rows {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_catalog_claim (membership_id, tenant_id, registry, name, version, claimed_at, seen_at)
			 VALUES(?, ?, ?, ?, ?, ?, ?)`, membershipID, tenantID, k.Registry, k.Name, k.Version, now, now); err != nil {
			return nil, 0, err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_catalog_status (registry, name, version, next_at) VALUES(?, ?, ?, ?)
			 ON CONFLICT(registry, name, version) DO NOTHING`, k.Registry, k.Name, k.Version, now)
		if err != nil {
			return nil, 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, 0, err
		}
		if n == 1 {
			rows++
		} else if _, err := tx.ExecContext(ctx,
			`UPDATE mcp_catalog_status SET failures=0, next_at=? WHERE registry=? AND name=? AND version=? AND next_at > ?`,
			now, k.Registry, k.Name, k.Version, now); err != nil {
			return nil, 0, err
		}
		mine++
		tenant++
		made++
		out[k] = now
	}
	return out, made, tx.Commit()
}

func (s *SQL) ReleaseMCPCatalogClaims(ctx context.Context, membershipID string, keep []MCPCatalogStatusKey) error {
	held, err := s.db.QueryContext(ctx, `SELECT registry, name, version FROM mcp_catalog_claim WHERE membership_id=?`, membershipID)
	if err != nil {
		return err
	}
	keepSet := make(map[MCPCatalogStatusKey]bool, len(keep))
	for _, k := range keep {
		keepSet[k] = true
	}
	var drop []MCPCatalogStatusKey
	for held.Next() {
		var k MCPCatalogStatusKey
		if err := held.Scan(&k.Registry, &k.Name, &k.Version); err != nil {
			held.Close()
			return err
		}
		if !keepSet[k] {
			drop = append(drop, k)
		}
	}
	if err := held.Close(); err != nil {
		return err
	}
	for _, k := range drop {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_catalog_claim WHERE membership_id=? AND registry=? AND name=? AND version=?`,
			membershipID, k.Registry, k.Name, k.Version); err != nil {
			return err
		}
	}
	return nil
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

func (s *SQL) RecordMCPCatalogVersion(ctx context.Context, key MCPCatalogStatusKey, status, message string, at int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE mcp_catalog_status SET status=?, status_message=?, status_at=? WHERE registry=? AND name=? AND version=?`,
		status, message, at, key.Registry, key.Name, key.Version)
	return err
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
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_catalog_claim WHERE seen_at < ?`, seenBefore); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM mcp_catalog_status WHERE NOT EXISTS (SELECT 1 FROM mcp_catalog_claim c
		WHERE c.registry=mcp_catalog_status.registry AND c.name=mcp_catalog_status.name AND c.version=mcp_catalog_status.version)`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
