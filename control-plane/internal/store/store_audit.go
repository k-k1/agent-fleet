package store

import (
	"context"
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
	_, err := s.db.ExecContext(ctx,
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
// runs in SQL, before LIMIT: filtering the newest N rows afterwards would answer "none" for
// an action that is older than those N rows.
func (s *SQL) SearchAuditByTenant(ctx context.Context, tenantID, query string, limit int) ([]AuditLog, error) {
	if limit <= 0 {
		limit = 100
	}
	// tenantID=="" spans every tenant (super_admin, deployment-wide view); a set
	// tenantID scopes to that tenant only.
	q := `SELECT id, tenant_id, actor_kind, actor_id, action, target, detail, at, http_status FROM audit_log WHERE 1=1`
	args := []any{}
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if query = strings.TrimSpace(query); query != "" {
		pat := "%" + auditLikeEscape.Replace(strings.ToLower(query)) + "%"
		q += ` AND (LOWER(action) LIKE ? ESCAPE '!'
		    OR LOWER(target) LIKE ? ESCAPE '!'
		    OR LOWER(actor_id) LIKE ? ESCAPE '!'
		    OR actor_id IN (SELECT id FROM identity WHERE LOWER(email) LIKE ? ESCAPE '!')
		    OR tenant_id IN (SELECT id FROM tenant WHERE LOWER(slug) LIKE ? ESCAPE '!'))`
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
