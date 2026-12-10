package store

import (
	"context"
	"database/sql"
	"errors"
)

// MCPShortlistSource is the id of the one shortlist the deployment takes in: mcporigin's.
const MCPShortlistSource = "mcporigin"

// MCPShortlistFetch is the deployment's copy of mcporigin's shortlist (ADR 0150 decision 4):
// the last publication that passed validation, and how the last attempt went. Body is the
// JSON of the featured list it offers (mcpcatalog.FeaturedList), Digest its digest, and
// GeneratedAt its publication time; all three are empty or zero before the first success.
// Times are Unix milliseconds.
type MCPShortlistFetch struct {
	Body, Digest string
	GeneratedAt  int64
	FetchedAt    int64
	AttemptAt    int64
	LastError    string
}

// MCPFeaturedHead is one tenant's featured-list state. Digest is "" while the tenant holds
// no list. AppliedBy is the identity that applied it, or "auto".
type MCPFeaturedHead struct {
	Digest         string
	GeneratedAt    int64
	SpecVersion    string
	ProminenceList string
	AppliedAt      int64
	AppliedBy      string
	AutoApply      bool
	AutoErrorAt    int64
	AutoError      string
}

// Held reports whether the tenant holds a list.
func (h MCPFeaturedHead) Held() bool { return h.Digest != "" }

// MCPFeaturedRemoteRow is one remote of a tenant's applied list, in Position order. URL is
// mcporigin's redacted form. RelativeTo and ListedBy are JSON, "" when absent; ReadAt is 0
// when mcporigin had not read the remote.
type MCPFeaturedRemoteRow struct {
	Position      int
	Name, Version string
	Title         string
	RemoteIndex   int
	URL, Tier     string
	RelativeTo    string
	UnconfirmedBy string
	WarningBy     string
	IssuerHost    string
	ReadAt        int64
	ListedBy      string
}

// MCPFeaturedStore keeps the shortlist copy and each tenant's applied featured list. Every
// tenant statement carries tenant_id.
type MCPFeaturedStore interface {
	// GetMCPShortlistFetch reads the deployment's copy; found is false before any attempt.
	GetMCPShortlistFetch(ctx context.Context) (f MCPShortlistFetch, found bool, err error)
	// RecordMCPShortlistFetch stores a validated publication as the copy, unless the copy is
	// already as new or newer (stored false: the copy and its last success stay, the attempt
	// and the cleared error are recorded).
	RecordMCPShortlistFetch(ctx context.Context, body, digest string, generatedAt, now int64) (stored bool, err error)
	// RecordMCPShortlistFetchFailure records a failed or unavailable attempt. The copy stays.
	RecordMCPShortlistFetchFailure(ctx context.Context, now int64, msg string) error

	// GetTenantMCPFeatured reads a tenant's head and its applied remotes in order. A tenant
	// with no row has the zero head and no remotes.
	GetTenantMCPFeatured(ctx context.Context, tenantID string) (MCPFeaturedHead, []MCPFeaturedRemoteRow, error)
	// ApplyTenantMCPFeatured replaces the tenant's list in one step with head's publication
	// and rows, only while the list it holds has digest base ("" = none held), and only with
	// a publication newer than the held one. Otherwise nothing changes and the error is
	// ErrMCPFeaturedBaseChanged or ErrMCPFeaturedNotNewer. AutoApply and the automatic
	// apply's failure in head are not written; a successful apply clears that failure. audit is
	// written in the same transaction: an apply is never stored without its row.
	ApplyTenantMCPFeatured(ctx context.Context, tenantID, base string, head MCPFeaturedHead, rows []MCPFeaturedRemoteRow, audit AuditLog) error
	// SetTenantMCPFeaturedAuto turns the automatic apply on or off for the tenant, with the
	// audit row audit builds from the value it replaced, in one transaction, and returns that
	// value.
	SetTenantMCPFeaturedAuto(ctx context.Context, tenantID string, on bool, audit func(before bool) AuditLog) (before bool, err error)
	// RecordTenantMCPFeaturedAutoError records why an automatic apply failed; the list stays.
	RecordTenantMCPFeaturedAutoError(ctx context.Context, tenantID string, at int64, msg string) error
	// ListTenantsMCPFeaturedAuto lists the tenants that hold a list and apply automatically.
	ListTenantsMCPFeaturedAuto(ctx context.Context) ([]string, error)
}

var (
	// ErrMCPFeaturedBaseChanged: the tenant's list is not the one the change set was computed
	// against. The change set is computed again (ADR 0150 decision 4).
	ErrMCPFeaturedBaseChanged = errors.New("the tenant's featured list changed meanwhile")
	// ErrMCPFeaturedNotNewer: the publication is no newer than the list the tenant holds.
	ErrMCPFeaturedNotNewer = errors.New("the publication is not newer than the tenant's featured list")
)

// maxMCPErrorBytes bounds a stored failure message.
const maxMCPErrorBytes = 1024

func clipMCPError(s string) string {
	if len(s) <= maxMCPErrorBytes {
		return s
	}
	// Cut on a rune boundary so the column holds valid UTF-8.
	cut := maxMCPErrorBytes
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

func (s *SQL) GetMCPShortlistFetch(ctx context.Context) (MCPShortlistFetch, bool, error) {
	var f MCPShortlistFetch
	err := s.db.QueryRowContext(ctx,
		`SELECT body, digest, generated_at, fetched_at, attempt_at, last_error FROM mcp_shortlist_fetch WHERE id=?`,
		MCPShortlistSource).Scan(&f.Body, &f.Digest, &f.GeneratedAt, &f.FetchedAt, &f.AttemptAt, &f.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPShortlistFetch{}, false, nil
	}
	return f, err == nil, err
}

func (s *SQL) RecordMCPShortlistFetch(ctx context.Context, body, digest string, generatedAt, now int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO mcp_shortlist_fetch (id, body, digest, generated_at, fetched_at, attempt_at, last_error)
		 VALUES(?, ?, ?, ?, ?, ?, '')
		 ON CONFLICT(id) DO UPDATE SET body=excluded.body, digest=excluded.digest, generated_at=excluded.generated_at,
		   fetched_at=excluded.fetched_at, attempt_at=excluded.attempt_at, last_error=''
		 WHERE mcp_shortlist_fetch.generated_at < excluded.generated_at`,
		MCPShortlistSource, body, digest, generatedAt, now, now)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return n == 1, err
	}
	// Not newer: the copy stays, but the attempt succeeded and is no longer a failure.
	_, err = s.db.ExecContext(ctx, `UPDATE mcp_shortlist_fetch SET attempt_at=?, last_error='' WHERE id=?`, now, MCPShortlistSource)
	return false, err
}

func (s *SQL) RecordMCPShortlistFetchFailure(ctx context.Context, now int64, msg string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO mcp_shortlist_fetch (id, attempt_at, last_error) VALUES(?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET attempt_at=excluded.attempt_at, last_error=excluded.last_error`,
		MCPShortlistSource, now, clipMCPError(msg))
	return err
}

const mcpFeaturedHeadCols = `digest, generated_at, spec_version, prominence_list, applied_at, applied_by, auto_apply, auto_error_at, auto_error`

func scanMCPFeaturedHead(row scanner) (MCPFeaturedHead, error) {
	var h MCPFeaturedHead
	var auto int
	err := row.Scan(&h.Digest, &h.GeneratedAt, &h.SpecVersion, &h.ProminenceList, &h.AppliedAt, &h.AppliedBy, &auto, &h.AutoErrorAt, &h.AutoError)
	h.AutoApply = auto != 0
	return h, err
}

func (s *SQL) GetTenantMCPFeatured(ctx context.Context, tenantID string) (MCPFeaturedHead, []MCPFeaturedRemoteRow, error) {
	// One transaction, so the head and the remotes are of the same apply.
	var opts *sql.TxOptions
	if s.dialect == "postgres" {
		// Read committed, Postgres's default, may see the head of one apply and the remotes of
		// the next.
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	defer tx.Rollback()
	h, err := scanMCPFeaturedHead(tx.QueryRowContext(ctx, `SELECT `+mcpFeaturedHeadCols+` FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return MCPFeaturedHead{}, nil, nil
	}
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT position, name, version, title, remote_index, url, tier, relative_to, unconfirmed_by, warning_by, issuer_host, read_at, listed_by
		 FROM tenant_mcp_featured_remote WHERE tenant_id=? ORDER BY position`, tenantID)
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	defer rows.Close()
	var out []MCPFeaturedRemoteRow
	for rows.Next() {
		var r MCPFeaturedRemoteRow
		if err := rows.Scan(&r.Position, &r.Name, &r.Version, &r.Title, &r.RemoteIndex, &r.URL, &r.Tier, &r.RelativeTo,
			&r.UnconfirmedBy, &r.WarningBy, &r.IssuerHost, &r.ReadAt, &r.ListedBy); err != nil {
			return MCPFeaturedHead{}, nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	return h, out, tx.Commit()
}

func (s *SQL) ApplyTenantMCPFeatured(ctx context.Context, tenantID, base string, head MCPFeaturedHead, rows []MCPFeaturedRemoteRow, audit AuditLog) error {
	if head.Digest == "" {
		return errors.New("store: a featured list without a digest")
	}
	// The tenant lock that definition saves and tenant deletion take: an apply never lands in
	// a tenant being deleted, and two applies to one tenant go one after the other.
	tx, err := s.beginTenantMCPMutation(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tenant WHERE id=?)`, tenantID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrMCPTenantNotFound
	}
	held, err := scanMCPFeaturedHead(tx.QueryRowContext(ctx, `SELECT `+mcpFeaturedHeadCols+` FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		held = MCPFeaturedHead{}
	case err != nil:
		return err
	}
	if held.Digest != base {
		return ErrMCPFeaturedBaseChanged
	}
	if held.Held() && head.GeneratedAt <= held.GeneratedAt {
		return ErrMCPFeaturedNotNewer
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tenant_mcp_featured (tenant_id, digest, generated_at, spec_version, prominence_list, applied_at, applied_by)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(tenant_id) DO UPDATE SET digest=excluded.digest, generated_at=excluded.generated_at,
		   spec_version=excluded.spec_version, prominence_list=excluded.prominence_list, applied_at=excluded.applied_at,
		   applied_by=excluded.applied_by, auto_error_at=0, auto_error=''`,
		tenantID, head.Digest, head.GeneratedAt, head.SpecVersion, head.ProminenceList, head.AppliedAt, head.AppliedBy); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_mcp_featured_remote WHERE tenant_id=?`, tenantID); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO tenant_mcp_featured_remote (tenant_id, position, name, version, title, remote_index, url, tier,
			   relative_to, unconfirmed_by, warning_by, issuer_host, read_at, listed_by)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tenantID, r.Position, r.Name, r.Version, r.Title, r.RemoteIndex, r.URL, r.Tier,
			r.RelativeTo, r.UnconfirmedBy, r.WarningBy, r.IssuerHost, r.ReadAt, r.ListedBy); err != nil {
			return err
		}
	}
	if err := insertAuditRow(ctx, tx, audit); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) SetTenantMCPFeaturedAuto(ctx context.Context, tenantID string, on bool, audit func(before bool) AuditLog) (bool, error) {
	v := 0
	if on {
		v = 1
	}
	// The tenant lock, as for an apply: the row is never made for a tenant being deleted.
	tx, err := s.beginMCPServerWrite(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var before int
	switch err := tx.QueryRowContext(ctx, `SELECT auto_apply FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID).Scan(&before); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tenant_mcp_featured (tenant_id, auto_apply) VALUES(?, ?)
		 ON CONFLICT(tenant_id) DO UPDATE SET auto_apply=excluded.auto_apply`, tenantID, v); err != nil {
		return false, err
	}
	if err := insertAuditRow(ctx, tx, audit(before != 0)); err != nil {
		return false, err
	}
	return before != 0, tx.Commit()
}

func (s *SQL) RecordTenantMCPFeaturedAutoError(ctx context.Context, tenantID string, at int64, msg string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tenant_mcp_featured SET auto_error_at=?, auto_error=? WHERE tenant_id=?`, at, clipMCPError(msg), tenantID)
	return err
}

func (s *SQL) ListTenantsMCPFeaturedAuto(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tenant_id FROM tenant_mcp_featured WHERE auto_apply<>0 AND digest<>'' ORDER BY tenant_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
