-- Daily call limit, revision and adopted revisions of tenant MCP definitions (ADR 0149 decision 5,
-- issue #5631). Postgres mirror of migrations/0187_mcp_call_limit.sql, see that file for what
-- each column holds. Additive.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE mcp_server ADD COLUMN daily_call_limit BIGINT NOT NULL DEFAULT 0;
ALTER TABLE mcp_server ADD COLUMN revision BIGINT NOT NULL DEFAULT 1;
ALTER TABLE mcp_server ADD COLUMN limit_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE mcp_call_count ADD COLUMN reported INTEGER NOT NULL DEFAULT 1;
CREATE TABLE mcp_call_adoption (
    membership_id TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    tenant_id     TEXT NOT NULL,
    server_id     TEXT NOT NULL REFERENCES mcp_server(id) ON DELETE CASCADE,
    revision      BIGINT NOT NULL,
    reported_at   TEXT NOT NULL,
    PRIMARY KEY (membership_id, server_id)
);
CREATE INDEX idx_mcp_call_adoption_tenant ON mcp_call_adoption(tenant_id)
