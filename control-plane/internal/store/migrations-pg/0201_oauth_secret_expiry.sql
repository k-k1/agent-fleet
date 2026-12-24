-- Postgres mirror of migrations/0216_oauth_secret_expiry.sql.
-- See the SQLite file for what the columns and the table mean.
ALTER TABLE tenant_git_oauth ADD COLUMN secret_rev TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_git_oauth ADD COLUMN secret_sum TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_git_oauth ADD COLUMN secret_expires_on TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_git_oauth ADD COLUMN secret_refused_at TEXT NOT NULL DEFAULT '';
CREATE TABLE tenant_oauth_secret_notice (
	tenant_id     TEXT    NOT NULL,
	provider      TEXT    NOT NULL,
	secret_rev    TEXT    NOT NULL,
	expires_on    TEXT    NOT NULL,
	membership_id TEXT    NOT NULL,
	stage         INTEGER NOT NULL,
	told_at       BIGINT  NOT NULL,
	PRIMARY KEY (tenant_id, provider, secret_rev, expires_on, membership_id)
)
