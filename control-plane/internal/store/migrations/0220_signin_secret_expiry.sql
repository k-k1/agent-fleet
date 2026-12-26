-- When the client secret of a tenant's own sign-in method expires (#7002). With Entra it does after
-- 24 months at most, and then nobody can sign in with the method.
--
-- The columns mean what they mean in tenant_git_oauth (migration 0216). secret_sum names the
-- secret_enc, the client and the issuer the other three belong to: a Control Plane from before this
-- migration replaces secret_enc and leaves them alone, so they count only while it matches.
--
-- Who was told is in tenant_oauth_secret_notice too, with 'idp:' and the id of the tenant_idp row as
-- the provider.
--
-- Forward compatible: defaulted columns nothing older reads.
ALTER TABLE tenant_idp ADD COLUMN secret_rev TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_sum TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_expires_on TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_refused_at TEXT NOT NULL DEFAULT ''
