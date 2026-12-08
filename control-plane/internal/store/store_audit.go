package store

import (
	"context"
	"database/sql"
	"strings"
)

// AuditLog records one administrative action (docs/decisions/0006, P3-6).
// ActorKind ∈ user | admin | mcp | system; ActorID is the identity/PAT id behind
// it. TenantID scopes the entry ("" = deployment-wide). HTTPStatus is the
// proxied operation's status when recorded (0 for legacy/non-HTTP events).
// At is RFC3339.
type AuditLog struct {
	ID, TenantID, ActorKind, ActorID, Action, Target, Detail, At string
	HTTPStatus                                                   int
}

// AuditStore is the audit log (docs/decisions/0006, P3-6; docs/log/20 M1).
// InsertAudit records one action; ListAuditByTenant serves the most recent
// entries (newest first) scoped to a tenant, or — when tenantID=="" —
// deployment-wide (super_admin). SearchAuditByTenant is the same list narrowed by
// a case-insensitive substring over the fields the Console search box covers.
type AuditStore interface {
	InsertAudit(ctx context.Context, a AuditLog) error
	ListAuditByTenant(ctx context.Context, tenantID string, limit int) ([]AuditLog, error)
	SearchAuditByTenant(ctx context.Context, tenantID, query string, limit int) ([]AuditLog, error)
}

// auditLikeEscape makes s a literal inside a LIKE pattern (escape character '!').
var auditLikeEscape = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func (s *SQL) InsertAudit(ctx context.Context, a AuditLog) error {
	return insertAuditRow(ctx, s.db, a)
}

// sqlExecer is what *sqlDB and *sqlTx share, so one statement serves both. Both rebind `?` for
// Postgres; a raw *sql.DB or *sql.Tx would not.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertAuditRow(ctx context.Context, x sqlExecer, a AuditLog) error {
	_, err := x.ExecContext(ctx,
		`INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at, http_status)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TenantID, a.ActorKind, a.ActorID, a.Action, a.Target, a.Detail, a.At, a.HTTPStatus)
	return err
}

func (s *SQL) ListAuditByTenant(ctx context.Context, tenantID string, limit int) ([]AuditLog, error) {
	return s.SearchAuditByTenant(ctx, tenantID, "", limit)
}

// SearchAuditByTenant returns the newest limit rows whose action, target, actor id, actor
// email or tenant slug contains query (case-insensitive; "" matches every row). The filter
// runs before the limit: filtering the newest N rows afterwards would answer "none" for an
// action that is older than those N rows.
//
// An ASCII query is matched in SQL, where auditASCIILower pins Postgres to COLLATE "C" so
// its LOWER folds ASCII only, like SQLite's. A query with any other character is matched in Go by auditFold,
// because the database's own LOWER cannot be relied on there: SQLite folds only ASCII, and
// Postgres follows the database's LC_CTYPE (a C-locale database folds only ASCII).
func (s *SQL) SearchAuditByTenant(ctx context.Context, tenantID, query string, limit int) ([]AuditLog, error) {
	if limit <= 0 {
		limit = 100
	}
	query = strings.TrimSpace(query)
	if !auditASCII(query) {
		return s.searchAuditFolded(ctx, tenantID, query, limit)
	}
	// tenantID=="" spans every tenant (super_admin, deployment-wide view); a set
	// tenantID scopes to that tenant only.
	q := `SELECT id, tenant_id, actor_kind, actor_id, action, target, detail, at, http_status FROM audit_log WHERE 1=1`
	args := []any{}
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if query != "" {
		pat := "%" + auditLikeEscape.Replace(strings.ToLower(query)) + "%"
		lc := s.auditASCIILower
		q += ` AND (` + lc("action") + ` LIKE ? ESCAPE '!'
		    OR ` + lc("target") + ` LIKE ? ESCAPE '!'
		    OR ` + lc("actor_id") + ` LIKE ? ESCAPE '!'
		    OR actor_id IN (SELECT id FROM identity WHERE ` + lc("email") + ` LIKE ? ESCAPE '!')
		    OR tenant_id IN (SELECT id FROM tenant WHERE ` + lc("slug") + ` LIKE ? ESCAPE '!'))`
		args = append(args, pat, pat, pat, pat, pat)
	}
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditLog
	for rows.Next() {
		var a AuditLog
		if err := rows.Scan(&a.ID, &a.TenantID, &a.ActorKind, &a.ActorID,
			&a.Action, &a.Target, &a.Detail, &a.At, &a.HTTPStatus); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// auditASCIILower lower-cases a column the way strings.ToLower lowers an ASCII term. Postgres'
// LOWER follows the column's collation, and under a Turkish one "I" becomes "ı", so the
// collation is pinned to C there (SQLite's LOWER is ASCII-only already).
func (s *SQL) auditASCIILower(col string) string {
	if s.dialect == "postgres" {
		return `LOWER(` + col + ` COLLATE "C")`
	}
	return `LOWER(` + col + `)`
}

func auditASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// auditFoldFixups is shared so auditFold, which runs per field of every scanned row, does not
// rebuild it on each call.
var auditFoldFixups = strings.NewReplacer("ς", "σ", "İ", "i\u0307")

// auditFold is the case rule of the non-ASCII search path: Unicode lower-casing as
// JavaScript's toLowerCase (what the old browser filter used) does it, where Go differs.
// Capital sigma: Go always writes σ, JavaScript writes ς at a word end, so the two sigmas are
// made equal. U+0130 (İ): Go writes plain i, JavaScript writes i + U+0307.
func auditFold(s string) string {
	return strings.ToLower(auditFoldFixups.Replace(s))
}

// searchAuditFolded reads the ledger newest first and keeps the first limit rows that match,
// so a term that occurs often stops early and a rare one reads the whole scope.
func (s *SQL) searchAuditFolded(ctx context.Context, tenantID, query string, limit int) ([]AuditLog, error) {
	q := `SELECT a.id, a.tenant_id, a.actor_kind, a.actor_id, a.action, a.target, a.detail, a.at, a.http_status,
	             COALESCE(i.email, ''), COALESCE(t.slug, '')
	      FROM audit_log a
	      LEFT JOIN identity i ON i.id = a.actor_id
	      LEFT JOIN tenant t ON t.id = a.tenant_id`
	args := []any{}
	if tenantID != "" {
		q += ` WHERE a.tenant_id=?`
		args = append(args, tenantID)
	}
	q += ` ORDER BY a.at DESC, a.id DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	needle := auditFold(query)
	var out []AuditLog
	for rows.Next() {
		var a AuditLog
		var email, slug string
		if err := rows.Scan(&a.ID, &a.TenantID, &a.ActorKind, &a.ActorID,
			&a.Action, &a.Target, &a.Detail, &a.At, &a.HTTPStatus, &email, &slug); err != nil {
			return nil, err
		}
		for _, f := range []string{a.Action, a.Target, a.ActorID, email, slug} {
			if strings.Contains(auditFold(f), needle) {
				out = append(out, a)
				break
			}
		}
		if len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}
