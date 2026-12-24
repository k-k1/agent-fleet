package store

import (
	"context"
	"database/sql"
)

// TenantGitOAuth is one tenant's OAuth app for a git provider (docs/log/71, migration
// 0048). SecretEnc is opaque ciphertext here exactly like TenantIdP.SecretEnc: the
// SQL layer stores and returns it, tenant_git_oauth.go owns the sealing.
//
// ★ There is no status. Unlike TenantIdP, this row declares nothing about who
// anybody is — it only names the OAuth app a member's "connect GitHub / Bitbucket"
// button talks to — so it takes effect the moment the tenant_admin saves it
// (ADR0052 decision 3). An empty SecretEnc is normal for GitHub: its device flow
// authenticates with the client_id alone.
//
// Source, AppType, AppTypeBy and InstallURL are GitHub's (migration 0088): which app
// the row points at — a built-in one compiled into the binary, or the tenant's own —
// and, for the tenant's own, whether it is an OAuth App or a GitHub App.
type TenantGitOAuth struct {
	ID, TenantID, Provider string
	ClientID               string
	SecretEnc, KeyRef      string
	Source                 string
	AppType, AppTypeBy     string
	InstallURL             string
	// ScopeGroups is the comma-separated optional scope groups the administrator confirmed
	// the app grants (migration 0100); "" is none.
	ScopeGroups string
	// DirectoryID is the Entra directory of a Teams app (migration 0210); "" otherwise.
	DirectoryID string
	// SecretRev names the stored secret: a caller that stores a new one gives a new value, "" is
	// one stored before migration 0216. SecretExpiresOn is the day (YYYY-MM-DD) an administrator
	// entered for it, "" when not known.
	SecretRev, SecretExpiresOn string
	// SecretRefusedAt is when the provider first refused this secret as expired. It is read only:
	// MarkTenantOAuthSecretRefused writes it, and PutTenantGitOAuth clears it with a new secret.
	SecretRefusedAt      string
	UpdatedBy            string
	CreatedAt, UpdatedAt string
}

// TenantGitOAuthStore is the per-tenant git provider OAuth app registry (docs/log/71).
// Every call carries tenant_id, the way TenantIdPStore does, so a tenant_admin of
// one tenant can never read or write another's app — and the secret in particular
// never leaves the tenant it was sealed for.
type TenantGitOAuthStore interface {
	ListTenantGitOAuth(ctx context.Context, tenantID string) ([]TenantGitOAuth, error)
	GetTenantGitOAuth(ctx context.Context, tenantID, provider string) (TenantGitOAuth, bool, error)
	// PutTenantGitOAuth is an upsert on (tenant_id, provider): a tenant has one app
	// per host, so "create" and "edit" are the same act and splitting them would only
	// invite a duplicate row the unique index then refuses.
	PutTenantGitOAuth(ctx context.Context, row TenantGitOAuth) error
	DeleteTenantGitOAuth(ctx context.Context, tenantID, provider string) error
	// SetTenantGitOAuthAppType records what a client_id turned out to be. It writes only
	// while the row still names clientID: the lesson comes from a token minted earlier,
	// and an administrator may have pointed the row at another app in the meantime.
	SetTenantGitOAuthAppType(ctx context.Context, tenantID, provider, clientID, appType, by string) error
	OAuthSecretStore
}

// --- tenant-owned git provider OAuth apps (docs/log/71 + ADR0052) ------------------

const tenantGitOAuthCols = `SELECT id, tenant_id, provider, client_id, secret_enc, key_ref,
       source, app_type, app_type_by, install_url, scope_groups, directory_id,
       secret_rev, secret_expires_on, secret_refused_at, updated_by, created_at, updated_at FROM tenant_git_oauth`

func scanTenantGitOAuth(sc scanner) (TenantGitOAuth, error) {
	var g TenantGitOAuth
	err := sc.Scan(&g.ID, &g.TenantID, &g.Provider, &g.ClientID, &g.SecretEnc, &g.KeyRef,
		&g.Source, &g.AppType, &g.AppTypeBy, &g.InstallURL, &g.ScopeGroups, &g.DirectoryID,
		&g.SecretRev, &g.SecretExpiresOn, &g.SecretRefusedAt, &g.UpdatedBy, &g.CreatedAt, &g.UpdatedAt)
	return g, err
}

func (s *SQL) ListTenantGitOAuth(ctx context.Context, tenantID string) ([]TenantGitOAuth, error) {
	rows, err := s.db.QueryContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? ORDER BY provider`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantGitOAuth
	for rows.Next() {
		g, err := scanTenantGitOAuth(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *SQL) GetTenantGitOAuth(ctx context.Context, tenantID, provider string) (TenantGitOAuth, bool, error) {
	g, err := scanTenantGitOAuth(s.db.QueryRowContext(ctx,
		tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`, tenantID, provider))
	if err == sql.ErrNoRows {
		return TenantGitOAuth{}, false, nil
	}
	return g, err == nil, err
}

// PutTenantGitOAuth upserts on the (tenant_id, provider) unique index. created_at is
// left alone on conflict so the row keeps the date it was first registered.
//
// A Teams app that no longer allows posts without a card, or that is another app, takes the
// permissions given under it along in the same transaction (ADR 0154 decision 8).
func (s *SQL) PutTenantGitOAuth(ctx context.Context, g TenantGitOAuth) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A row that does not allow them now, or no row, means that they ended when it was written, also if
	// an older Control Plane wrote it and left them behind.
	allowed, self := false, false
	if g.Provider == teamsProvider {
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_git_oauth SET provider=provider WHERE tenant_id=? AND provider=?`, g.TenantID, g.Provider); err != nil {
			return err
		}
		old, err := scanTenantGitOAuth(tx.QueryRowContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`, g.TenantID, g.Provider))
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		allowed, self = err == nil && TeamsUnattendedAllowed(old), err == nil && TeamsSelfAllowed(old)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO tenant_git_oauth(id, tenant_id, provider, client_id, secret_enc, key_ref,
		   source, app_type, app_type_by, install_url, scope_groups, directory_id,
		   secret_rev, secret_expires_on, updated_by, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(tenant_id, provider) DO UPDATE SET
		   client_id=excluded.client_id, secret_enc=excluded.secret_enc, key_ref=excluded.key_ref,
		   source=excluded.source, app_type=excluded.app_type, app_type_by=excluded.app_type_by,
		   install_url=excluded.install_url, scope_groups=excluded.scope_groups, directory_id=excluded.directory_id,
		   secret_refused_at=CASE WHEN tenant_git_oauth.secret_rev=excluded.secret_rev THEN tenant_git_oauth.secret_refused_at ELSE '' END,
		   secret_rev=excluded.secret_rev, secret_expires_on=excluded.secret_expires_on,
		   updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
		g.ID, g.TenantID, g.Provider, g.ClientID, g.SecretEnc, g.KeyRef,
		g.Source, g.AppType, g.AppTypeBy, g.InstallURL, g.ScopeGroups, g.DirectoryID,
		g.SecretRev, g.SecretExpiresOn, g.UpdatedBy, g.CreatedAt, g.UpdatedAt)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_oauth_secret_notice WHERE tenant_id=? AND provider=? AND secret_rev<>?`,
		g.TenantID, g.Provider, g.SecretRev); err != nil {
		return err
	}
	if g.Provider == teamsProvider {
		// The own chat and channels each have a setting of their own.
		for _, k := range []struct {
			which string
			keep  bool
		}{{"channel_id<>?", allowed && TeamsUnattendedAllowed(g)}, {"channel_id=?", self && TeamsSelfAllowed(g)}} {
			where, args := "tenant_id=? AND "+k.which, []any{g.TenantID, TeamsSelfChannel}
			if k.keep {
				where, args = where+" AND (client_id<>? OR directory_id<>?)", append(args, g.ClientID, g.DirectoryID)
			}
			if err := deleteTeamsPermissionsWhere(ctx, tx, where, args, TeamsRunSwitchedOff, "user", g.UpdatedBy); err != nil {
				return err
			}
		}
		where, args := "tenant_id=?", []any{g.TenantID}
		if allowed && TeamsUnattendedAllowed(g) {
			where, args = where+" AND (client_id<>? OR directory_id<>?)", append(args, g.ClientID, g.DirectoryID)
		}
		if err := deleteTeamsReplies(ctx, tx, where, args, TeamsRunSwitchedOff, "user", g.UpdatedBy); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQL) SetTenantGitOAuthAppType(ctx context.Context, tenantID, provider, clientID, appType, by string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tenant_git_oauth SET app_type=?, app_type_by=? WHERE tenant_id=? AND provider=? AND client_id=?`,
		appType, by, tenantID, provider, clientID)
	return err
}

func (s *SQL) DeleteTenantGitOAuth(ctx context.Context, tenantID, provider string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_git_oauth WHERE tenant_id=? AND provider=?`, tenantID, provider); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_oauth_secret_notice WHERE tenant_id=? AND provider=?`, tenantID, provider); err != nil {
		return err
	}
	if provider == teamsProvider {
		if err := deleteTeamsPermissions(ctx, tx, "tenant_id=?", tenantID, TeamsRunSwitchedOff, "system", ""); err != nil {
			return err
		}
		if err := deleteTeamsReplies(ctx, tx, "tenant_id=?", []any{tenantID}, TeamsRunSwitchedOff, "system", ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}
