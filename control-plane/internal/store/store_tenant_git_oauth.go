package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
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
	// SecretRev names the stored secret and SecretRefusedAt is when the provider first refused it as
	// expired; both are read only, kept by the store. SecretExpiresOn is the day (YYYY-MM-DD) an
	// administrator entered for the secret, "" when not known.
	SecretRev, SecretExpiresOn, SecretRefusedAt string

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
	// SaveTenantGitOAuth is PutTenantGitOAuth for an administrator's save. With keep, the secret in
	// row is ignored and the one stored when the row is written stays, so that a save which does not
	// name a secret cannot bring back one replaced meanwhile. It returns the row as written, or
	// ErrTenantGone for the Teams app of a tenant deleted meanwhile.
	SaveTenantGitOAuth(ctx context.Context, row TenantGitOAuth, keep *KeptSecret) (TenantGitOAuth, error)
	DeleteTenantGitOAuth(ctx context.Context, tenantID, provider string) error
	// SetTenantGitOAuthAppType records what a client_id turned out to be. It writes only
	// while the row still names clientID: the lesson comes from a token minted earlier,
	// and an administrator may have pointed the row at another app in the meantime.
	SetTenantGitOAuthAppType(ctx context.Context, tenantID, provider, clientID, appType, by string) error
	OAuthSecretStore
}

// KeptSecret is a save that keeps the stored secret.
type KeptSecret struct {
	// ExpiresOn is the day entered for it, nil to keep the stored one.
	ExpiresOn *string
	// Rev is the SecretRev ExpiresOn was entered for. It has to be the stored one's.
	Rev string
}

var (
	// ErrOAuthSecretRequired: a save keeps a secret that is not there.
	ErrOAuthSecretRequired = errors.New("no client secret is stored")
	// ErrOAuthSecretOtherApp: a save keeps the secret of another Teams app.
	ErrOAuthSecretOtherApp = errors.New("the stored client secret belongs to another app")
	// ErrOAuthSecretChanged: the day was not entered for the secret stored now.
	ErrOAuthSecretChanged = errors.New("the expiry date is not for the stored client secret")
)

// secretSum names the row's secret and the app it is for. Every save seals anew, so another secret
// has another sum. The app counts too, because without a master key the secret is stored as it is and
// the same value can be given to another app. It stays in the store, being a digest of the secret then.
func (g *TenantGitOAuth) secretSum() string {
	if g.SecretEnc == "" {
		return ""
	}
	return encSum(g.SecretEnc) + ":" + g.ClientID + ":" + g.DirectoryID
}

func encSum(enc string) string {
	h := sha256.Sum256([]byte(enc))
	return hex.EncodeToString(h[:16])
}

// unboundRev is the rev of a secret stored without one, by a Control Plane from before migration
// 0216. It is keyed with the row's id, which no API returns, because a rev is shown to
// administrators who must not be able to check a guess of the secret against it.
func unboundRev(rowID, enc string) string {
	if enc == "" {
		return ""
	}
	h := hmac.New(sha256.New, []byte(rowID))
	h.Write([]byte(enc))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// --- tenant-owned git provider OAuth apps (docs/log/71 + ADR0052) ------------------

const tenantGitOAuthCols = `SELECT id, tenant_id, provider, client_id, secret_enc, key_ref,
       source, app_type, app_type_by, install_url, scope_groups, directory_id,
       secret_rev, secret_sum, secret_expires_on, secret_refused_at, updated_by, created_at, updated_at FROM tenant_git_oauth`

func scanTenantGitOAuth(sc scanner) (TenantGitOAuth, error) {
	var g TenantGitOAuth
	var sum string
	err := sc.Scan(&g.ID, &g.TenantID, &g.Provider, &g.ClientID, &g.SecretEnc, &g.KeyRef,
		&g.Source, &g.AppType, &g.AppTypeBy, &g.InstallURL, &g.ScopeGroups, &g.DirectoryID,
		&g.SecretRev, &sum, &g.SecretExpiresOn, &g.SecretRefusedAt, &g.UpdatedBy, &g.CreatedAt, &g.UpdatedAt)
	g.bindSecret(sum)
	return g, err
}

// bindSecret drops what is stored about another secret than the row's: sum is the secret_sum it
// belongs to, and an older Control Plane replaces the secret alone.
func (g *TenantGitOAuth) bindSecret(sum string) {
	if g.SecretEnc == "" || g.secretSum() != sum {
		g.SecretRev, g.SecretExpiresOn, g.SecretRefusedAt = unboundRev(g.ID, g.SecretEnc), "", ""
	}
}

// lockTenantGitOAuth reads the row and keeps it from changing until tx ends. The write comes first:
// it takes the row lock on Postgres and the write lock on SQLite.
func lockTenantGitOAuth(ctx context.Context, tx *sqlTx, tenantID, provider string) (TenantGitOAuth, bool, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_git_oauth SET provider=provider WHERE tenant_id=? AND provider=?`, tenantID, provider); err != nil {
		return TenantGitOAuth{}, false, err
	}
	g, err := scanTenantGitOAuth(tx.QueryRowContext(ctx, tenantGitOAuthCols+` WHERE tenant_id=? AND provider=?`, tenantID, provider))
	if err == sql.ErrNoRows {
		return TenantGitOAuth{}, false, nil
	}
	return g, err == nil, err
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
	_, err := s.SaveTenantGitOAuth(ctx, g, nil)
	return err
}

func (s *SQL) SaveTenantGitOAuth(ctx context.Context, g TenantGitOAuth, keep *KeptSecret) (TenantGitOAuth, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return g, err
	}
	defer tx.Rollback()
	if g.Provider == teamsProvider {
		// DeleteTenant ends permissions to post member by member, so no order of them suits both. It
		// locks the tenant first too, and so only one of the two runs. The table has no foreign key to
		// the tenant: a save that waited for the delete would leave its secret behind.
		if found, err := s.lockTenantTx(ctx, tx, g.TenantID); err != nil {
			return g, err
		} else if !found {
			return g, ErrTenantGone
		}
	}
	old, existed, err := lockTenantGitOAuth(ctx, tx, g.TenantID, g.Provider)
	if err != nil {
		return g, err
	}
	if existed {
		g.ID, g.CreatedAt = old.ID, old.CreatedAt
	}
	if keep != nil {
		switch {
		case old.SecretEnc == "":
			return g, ErrOAuthSecretRequired
		// A Teams secret belongs to one app of one directory: kept for another, the save would look
		// done and every member's sign-in would fail.
		case g.Provider == teamsProvider && (old.ClientID != g.ClientID || old.DirectoryID != g.DirectoryID):
			return g, ErrOAuthSecretOtherApp
		case keep.ExpiresOn != nil && keep.Rev != old.SecretRev:
			return g, ErrOAuthSecretChanged
		}
		g.SecretEnc, g.KeyRef, g.SecretExpiresOn = old.SecretEnc, old.KeyRef, old.SecretExpiresOn
		if keep.ExpiresOn != nil {
			g.SecretExpiresOn = *keep.ExpiresOn
		}
	}
	switch {
	case g.SecretEnc == "":
		g.SecretRev, g.SecretRefusedAt = "", ""
	case existed && old.secretSum() == g.secretSum():
		g.SecretRev, g.SecretRefusedAt = old.SecretRev, old.SecretRefusedAt
	default:
		g.SecretRev, g.SecretRefusedAt = NewID(), ""
	}
	// A row that does not allow them now, or no row, means that they ended when it was written, also if
	// an older Control Plane wrote it and left them behind.
	allowed := existed && g.Provider == teamsProvider && TeamsUnattendedAllowed(old)
	self := existed && g.Provider == teamsProvider && TeamsSelfAllowed(old)
	_, err = tx.ExecContext(ctx,
		`INSERT INTO tenant_git_oauth(id, tenant_id, provider, client_id, secret_enc, key_ref,
		   source, app_type, app_type_by, install_url, scope_groups, directory_id,
		   secret_rev, secret_sum, secret_expires_on, secret_refused_at, updated_by, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(tenant_id, provider) DO UPDATE SET
		   client_id=excluded.client_id, secret_enc=excluded.secret_enc, key_ref=excluded.key_ref,
		   source=excluded.source, app_type=excluded.app_type, app_type_by=excluded.app_type_by,
		   install_url=excluded.install_url, scope_groups=excluded.scope_groups, directory_id=excluded.directory_id,
		   secret_rev=excluded.secret_rev, secret_sum=excluded.secret_sum,
		   secret_expires_on=excluded.secret_expires_on, secret_refused_at=excluded.secret_refused_at,
		   updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
		g.ID, g.TenantID, g.Provider, g.ClientID, g.SecretEnc, g.KeyRef,
		g.Source, g.AppType, g.AppTypeBy, g.InstallURL, g.ScopeGroups, g.DirectoryID,
		g.SecretRev, g.secretSum(), g.SecretExpiresOn, g.SecretRefusedAt, g.UpdatedBy, g.CreatedAt, g.UpdatedAt)
	if err != nil {
		return g, err
	}
	if g.Provider == teamsProvider {
		// The own chat and channels each have a setting of their own. One call for both: it takes the
		// permissions in one order, and a member being removed or deleted takes them in the same.
		var ended []string
		endedArgs := []any{g.TenantID}
		for _, k := range []struct {
			which string
			keep  bool
		}{{"channel_id<>?", allowed && TeamsUnattendedAllowed(g)}, {"channel_id=?", self && TeamsSelfAllowed(g)}} {
			cond := k.which
			endedArgs = append(endedArgs, TeamsSelfChannel)
			if k.keep {
				cond += " AND (client_id<>? OR directory_id<>?)"
				endedArgs = append(endedArgs, g.ClientID, g.DirectoryID)
			}
			ended = append(ended, "("+cond+")")
		}
		if err := deleteTeamsPermissionsWhere(ctx, tx, "tenant_id=? AND ("+strings.Join(ended, " OR ")+")", endedArgs, TeamsRunSwitchedOff, "user", g.UpdatedBy); err != nil {
			return g, err
		}
		where, args := "tenant_id=?", []any{g.TenantID}
		if allowed && TeamsUnattendedAllowed(g) {
			where, args = where+" AND (client_id<>? OR directory_id<>?)", append(args, g.ClientID, g.DirectoryID)
		}
		if err := deleteTeamsReplies(ctx, tx, where, args, TeamsRunSwitchedOff, "user", g.UpdatedBy); err != nil {
			return g, err
		}
	}
	return g, tx.Commit()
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
	if provider == teamsProvider {
		// As SaveTenantGitOAuth does, against DeleteTenant.
		if _, err := s.lockTenantTx(ctx, tx, tenantID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_git_oauth WHERE tenant_id=? AND provider=?`, tenantID, provider); err != nil {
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
