-- The per-member daily call limit of a tenant OAuth MCP definition, its revision, and the revision
-- each member's Agent adopted (ADR 0149 decision 5, issue #5631). Additive: two defaulted columns
-- and a new table, nothing existing is read differently.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
--
-- daily_call_limit: tool calls a member may make through the relay a day, 0 = no limit. Only an
-- oauth row carries one.
ALTER TABLE mcp_server ADD COLUMN daily_call_limit BIGINT NOT NULL DEFAULT 0;
-- revision: raised by every change to the row and distributed with it, so the CP can tell
-- whether an Agent has adopted the current definition.
ALTER TABLE mcp_server ADD COLUMN revision BIGINT NOT NULL DEFAULT 1;
-- limit_revision: the revision at which the limit in force last changed (the limit of an enabled
-- oauth row, 0 otherwise), 0 = never limited. An Agent that adopted it or later has the current
-- limit, a removal included.
ALTER TABLE mcp_server ADD COLUMN limit_revision BIGINT NOT NULL DEFAULT 0;
-- reported: 0 for a count row only the CP added, as coverage of a date a report named partial
-- except for some definitions. A member's own view leaves such a row out, since it may name a
-- definition never distributed to them. Every earlier row came from a report.
ALTER TABLE mcp_call_count ADD COLUMN reported INTEGER NOT NULL DEFAULT 1;
-- mcp_call_adoption: the highest revision of a tenant definition the membership's Agent reported
-- adopting, from the MCP call collection. It goes with the definition, so a pull that read the
-- definitions before one was deleted cannot leave a row for it behind.
CREATE TABLE mcp_call_adoption (
    membership_id TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    tenant_id     TEXT NOT NULL,
    server_id     TEXT NOT NULL REFERENCES mcp_server(id) ON DELETE CASCADE,
    revision      BIGINT NOT NULL,
    reported_at   TEXT NOT NULL,
    PRIMARY KEY (membership_id, server_id)
);
CREATE INDEX idx_mcp_call_adoption_tenant ON mcp_call_adoption(tenant_id)
