-- Postgres mirror of migrations/0220_signin_secret_expiry.sql.
-- See the SQLite file for what the columns mean.
ALTER TABLE tenant_idp ADD COLUMN secret_rev TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_sum TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_expires_on TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_idp ADD COLUMN secret_refused_at TEXT NOT NULL DEFAULT ''
