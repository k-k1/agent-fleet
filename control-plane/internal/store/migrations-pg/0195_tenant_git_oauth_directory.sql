-- Postgres mirror of migrations/0210_tenant_git_oauth_directory.sql.
-- See the SQLite file for what the column means.
ALTER TABLE tenant_git_oauth ADD COLUMN directory_id TEXT NOT NULL DEFAULT ''
