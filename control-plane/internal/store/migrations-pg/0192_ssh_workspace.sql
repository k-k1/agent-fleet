-- Postgres mirror of migrations/0207_ssh_workspace.sql. See that file.
CREATE TABLE IF NOT EXISTS ssh_workspace(
  workspace_id        TEXT PRIMARY KEY,
  membership_id       TEXT NOT NULL,
  tenant_id           TEXT NOT NULL,
  incarnation         TEXT NOT NULL DEFAULT '',
  started_at          BIGINT NOT NULL DEFAULT 0,
  host_key            TEXT NOT NULL DEFAULT '',
  pending_host_key    TEXT NOT NULL DEFAULT '',
  host_key_changed_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS ssh_workspace_membership ON ssh_workspace(membership_id);
CREATE INDEX IF NOT EXISTS ssh_workspace_tenant ON ssh_workspace(tenant_id);
