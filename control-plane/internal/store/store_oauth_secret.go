package store

import (
	"context"
	"database/sql"
	"slices"
)

// OAuthSecret names one stored client secret of a tenant's OAuth app, with what is known of its
// expiry.
type OAuthSecret struct {
	TenantID, TenantSlug, Provider string
	Rev, ExpiresOn, RefusedAt      string
}

// OAuthSecretStore keeps when the client secrets of the tenants' OAuth apps expire and who was
// told (#6966). The records of who was told go with the tenant or the membership only: a save or a
// removal of the app that deleted them would lock them after the app, and DeleteTenant locks them
// before it.
type OAuthSecretStore interface {
	// ListExpiringOAuthSecrets lists the secrets of active tenants that the provider refused as
	// expired, or whose day is on or before until (YYYY-MM-DD).
	ListExpiringOAuthSecrets(ctx context.Context, until string) ([]OAuthSecret, error)
	// GetOAuthSecret reads the secret stored now for one tenant's app.
	GetOAuthSecret(ctx context.Context, tenantID, provider string) (OAuthSecret, bool, error)
	// MarkTenantOAuthSecretRefused records that the provider refused rev as expired. It writes once
	// per secret, and nothing when another secret was saved meanwhile.
	MarkTenantOAuthSecretRefused(ctx context.Context, tenantID, provider, rev, at string) error
	// TellOAuthSecret files n for each active administrator of the secret's tenant who was not told
	// stage or a later one about it yet, and returns how many it told. It tells nobody when the
	// stored secret is no longer the one sec describes: replaced, given another day, or refused
	// meanwhile.
	TellOAuthSecret(ctx context.Context, sec OAuthSecret, stage int, at int64, n Notification) (int, error)
}

func (s *SQL) oauthSecrets(ctx context.Context, where string, args ...any) ([]OAuthSecret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id, g.tenant_id, t.slug, g.provider, g.client_id, g.directory_id, g.secret_enc, g.secret_sum, g.secret_rev,
		g.secret_expires_on, g.secret_refused_at FROM tenant_git_oauth g JOIN tenant t ON t.id=g.tenant_id
		WHERE t.status='active' AND `+where+` ORDER BY t.slug, g.provider`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OAuthSecret
	for rows.Next() {
		var slug, sum string
		var g TenantGitOAuth
		if err := rows.Scan(&g.ID, &g.TenantID, &slug, &g.Provider, &g.ClientID, &g.DirectoryID, &g.SecretEnc, &sum, &g.SecretRev, &g.SecretExpiresOn, &g.SecretRefusedAt); err != nil {
			return nil, err
		}
		g.bindSecret(sum)
		out = append(out, OAuthSecret{TenantID: g.TenantID, TenantSlug: slug, Provider: g.Provider,
			Rev: g.SecretRev, ExpiresOn: g.SecretExpiresOn, RefusedAt: g.SecretRefusedAt})
	}
	return out, rows.Err()
}

func (s *SQL) ListExpiringOAuthSecrets(ctx context.Context, until string) ([]OAuthSecret, error) {
	secs, err := s.oauthSecrets(ctx, `(g.secret_refused_at<>'' OR (g.secret_expires_on<>'' AND g.secret_expires_on<=?))`, until)
	// What the query matched may have belonged to a secret replaced since.
	return slices.DeleteFunc(secs, func(o OAuthSecret) bool { return o.ExpiresOn == "" && o.RefusedAt == "" }), err
}

func (s *SQL) GetOAuthSecret(ctx context.Context, tenantID, provider string) (OAuthSecret, bool, error) {
	out, err := s.oauthSecrets(ctx, `g.tenant_id=? AND g.provider=?`, tenantID, provider)
	if err != nil || len(out) == 0 {
		return OAuthSecret{}, false, err
	}
	return out[0], true, nil
}

func (s *SQL) MarkTenantOAuthSecretRefused(ctx context.Context, tenantID, provider, rev, at string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	g, ok, err := lockTenantGitOAuth(ctx, tx, tenantID, provider)
	if err != nil || !ok || g.SecretRev != rev || g.SecretRefusedAt != "" {
		return err
	}
	// All four, because the row may still carry what belonged to an earlier secret.
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_git_oauth SET secret_rev=?, secret_sum=?, secret_expires_on=?, secret_refused_at=?
		WHERE tenant_id=? AND provider=?`, g.SecretRev, g.secretSum(), g.SecretExpiresOn, at, tenantID, provider); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) TellOAuthSecret(ctx context.Context, sec OAuthSecret, stage int, at int64, n Notification) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Who is eligible, and the secret, must hold until the notices commit. Postgres locks the rows
	// it reads, in DeleteTenant's order: tenant, memberships, app. SQLite has one write lock, which
	// the transaction takes with its first statement.
	share := ""
	if s.dialect == "postgres" {
		share = " FOR SHARE"
	} else if _, err := tx.ExecContext(ctx, `UPDATE tenant_git_oauth SET provider=provider WHERE tenant_id=? AND provider=?`,
		sec.TenantID, sec.Provider); err != nil {
		return 0, err
	}
	tenant, err := queryIDs(ctx, tx, `SELECT id FROM tenant WHERE id=? AND status='active'`+share, sec.TenantID)
	if err != nil || len(tenant) == 0 {
		return 0, err
	}
	admins, err := queryIDs(ctx, tx, `SELECT id FROM membership WHERE tenant_id=? AND role='tenant_admin' AND status='active'
		ORDER BY id`+share, sec.TenantID)
	if err != nil {
		return 0, err
	}
	g, err := scanTenantGitOAuth(tx.QueryRowContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`+share, sec.TenantID, sec.Provider))
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil || g.SecretRev != sec.Rev || g.SecretExpiresOn != sec.ExpiresOn || g.SecretRefusedAt != sec.RefusedAt {
		return 0, err
	}
	expiresOn := sec.ExpiresOn
	if sec.RefusedAt != "" {
		expiresOn = "" // a corrected day changes nothing about a refusal
	}
	var told []Notification
	for _, id := range admins {
		// Another sweep's row for the same administrator makes this wait and then compare with it.
		first, err := affected(tx.ExecContext(ctx, `INSERT INTO tenant_oauth_secret_notice(tenant_id, provider, secret_rev, expires_on, membership_id, stage, told_at)
			VALUES(?,?,?,?,?,?,?) ON CONFLICT(tenant_id, provider, secret_rev, expires_on, membership_id)
			DO UPDATE SET stage=excluded.stage, told_at=excluded.told_at WHERE tenant_oauth_secret_notice.stage<excluded.stage`,
			sec.TenantID, sec.Provider, sec.Rev, expiresOn, id, stage, at))
		if err != nil {
			return 0, err
		}
		if !first {
			continue
		}
		n.MembershipID = id
		if _, err := insertNotification(ctx, tx, n); err != nil {
			return 0, err
		}
		told = append(told, n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if s.onNotification != nil {
		for _, n := range told {
			s.onNotification(n)
		}
	}
	return len(told), nil
}
