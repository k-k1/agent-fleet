-- Postgres mirror of migrations/0209_ssh_host_key_verified.sql. See that file.
ALTER TABLE ssh_workspace ADD COLUMN host_key_verified INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS ssh_workspace_unverified ON ssh_workspace(workspace_id) WHERE incarnation<>'' AND host_key_verified=0;
