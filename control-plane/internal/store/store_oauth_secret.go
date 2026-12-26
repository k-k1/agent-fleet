package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// OAuthSecret names one stored client secret of a tenant's OAuth app or own sign-in method, with what
// is known of its expiry.
type OAuthSecret struct {
	// Provider is the provider of the OAuth app, or SignInSecret of the sign-in method.
	TenantID, TenantSlug, Provider string
	// Name is the sign-in method's name, "" for an OAuth app.
	Name                      string
	Rev, ExpiresOn, RefusedAt string
}

const signInSecretPrefix = "idp:"

// SignInSecret is the OAuthSecret.Provider of the tenant_idp row id. No provider of an OAuth app has a
// colon in its name.
func SignInSecret(id string) string { return signInSecretPrefix + id }

// SignInMethodID is the tenant_idp row whose secret provider names; ok is false for an OAuth app's.
func SignInMethodID(provider string) (id string, ok bool) {
	return strings.CutPrefix(provider, signInSecretPrefix)
}

// OAuthSecretStore keeps when the client secrets of the tenants' OAuth apps (#6966) and of their own
// sign-in methods (#7002) expire, and who was told. A sign-in method counts only while it is active:
// nobody signs in with another one. The records of who was told go with the tenant or the membership
// only: a save or a removal of the app that deleted them would lock them after the app, and
// DeleteTenant locks them before it.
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

func (t *TenantIdP) oauthSecret(slug string) OAuthSecret {
	return OAuthSecret{TenantID: t.TenantID, TenantSlug: slug, Provider: SignInSecret(t.ID), Name: t.Name,
		Rev: t.SecretRev, ExpiresOn: t.SecretExpiresOn, RefusedAt: t.SecretRefusedAt}
}

func (s *SQL) signInSecrets(ctx context.Context, where string, args ...any) ([]OAuthSecret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tenantIdPFields+`, t.slug FROM tenant_idp p JOIN tenant t ON t.id=p.tenant_id
		WHERE t.status='active' AND p.status='active' AND `+where+` ORDER BY t.slug, p.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OAuthSecret
	for rows.Next() {
		var slug string
		p, err := scanTenantIdP(rows, &slug)
		if err != nil {
			return nil, err
		}
		out = append(out, p.oauthSecret(slug))
	}
	return out, rows.Err()
}

func (s *SQL) ListExpiringOAuthSecrets(ctx context.Context, until string) ([]OAuthSecret, error) {
	secs, err := s.oauthSecrets(ctx, `(g.secret_refused_at<>'' OR (g.secret_expires_on<>'' AND g.secret_expires_on<=?))`, until)
	if err != nil {
		return nil, err
	}
	signIn, err := s.signInSecrets(ctx, `(p.secret_refused_at<>'' OR (p.secret_expires_on<>'' AND p.secret_expires_on<=?))`, until)
	secs = append(secs, signIn...)
	// What the query matched may have belonged to a secret replaced since.
	return slices.DeleteFunc(secs, func(o OAuthSecret) bool { return o.ExpiresOn == "" && o.RefusedAt == "" }), err
}

func (s *SQL) GetOAuthSecret(ctx context.Context, tenantID, provider string) (OAuthSecret, bool, error) {
	var out []OAuthSecret
	var err error
	if id, ok := SignInMethodID(provider); ok {
		out, err = s.signInSecrets(ctx, `p.tenant_id=? AND p.id=?`, tenantID, id)
	} else {
		out, err = s.oauthSecrets(ctx, `g.tenant_id=? AND g.provider=?`, tenantID, provider)
	}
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
	if id, ok := SignInMethodID(provider); ok {
		p, ok, err := lockTenantIdP(ctx, tx, tenantID, id)
		if err != nil || !ok || p.SecretRev != rev || p.SecretRefusedAt != "" {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_idp SET secret_rev=?, secret_sum=?, secret_expires_on=?, secret_refused_at=?
			WHERE tenant_id=? AND id=?`, p.SecretRev, p.secretSum(), p.SecretExpiresOn, at, tenantID, id); err != nil {
			return err
		}
		return tx.Commit()
	}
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
	} else if _, err := tx.ExecContext(ctx, `UPDATE tenant SET id=id WHERE id=?`, sec.TenantID); err != nil {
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
	var rev, expires, refused string
	if id, ok := SignInMethodID(sec.Provider); ok {
		var p TenantIdP
		p, err = scanTenantIdP(tx.QueryRowContext(ctx, tenantIdPCols+` WHERE p.tenant_id=? AND p.id=? AND p.status='active'`+share, sec.TenantID, id))
		rev, expires, refused = p.SecretRev, p.SecretExpiresOn, p.SecretRefusedAt
	} else {
		var g TenantGitOAuth
		g, err = scanTenantGitOAuth(tx.QueryRowContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`+share, sec.TenantID, sec.Provider))
		rev, expires, refused = g.SecretRev, g.SecretExpiresOn, g.SecretRefusedAt
	}
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil || rev != sec.Rev || expires != sec.ExpiresOn || refused != sec.RefusedAt {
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
