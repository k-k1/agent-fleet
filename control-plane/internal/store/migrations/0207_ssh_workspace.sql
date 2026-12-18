-- What the SSH relay needs to know about one Workspace (ADR 0152). incarnation is issued by the
-- Control Plane at every start and is empty while no start is open, so an empty one means
-- admission is closed. host_key is the public half the Workspace presented first, and
-- pending_host_key a different one it presented later and that is held until a person approves it.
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
