-- MCP tool-call totals of tenant definitions (ADR 0149 decision 4, issue #5630). Postgres mirror
-- of migrations/0186_mcp_call_counts.sql, see that file for what each column holds. Additive.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
--
-- mcp_call_day: one row per membership and date the Agent held a record for. day is the
-- Agent's metering date (YYYY-MM-DD in the deployment's metering time zone, not UTC). closed and
-- partial only move from 0 to 1. partial = every tenant definition of the member is partial on
-- that date. A date without a row was never collected, which is not zero.
CREATE TABLE mcp_call_day (
    membership_id TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    tenant_id     TEXT NOT NULL,
    day           TEXT NOT NULL,
    closed        INTEGER NOT NULL DEFAULT 0,
    partial       INTEGER NOT NULL DEFAULT 0,
    collected_at  TEXT NOT NULL,
    PRIMARY KEY (membership_id, day)
);
CREATE INDEX idx_mcp_call_day_tenant ON mcp_call_day(tenant_id, day);
CREATE INDEX idx_mcp_call_day_day ON mcp_call_day(day);
-- mcp_call_count: one tenant definition (server_id = mcp_server.id) on one such date. sent
-- includes assumed. Every count is the highest the Agent ever reported, so a repeated or late
-- pull never adds twice or moves a total back. partial only moves from 0 to 1.
CREATE TABLE mcp_call_count (
    membership_id TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    tenant_id     TEXT NOT NULL,
    day           TEXT NOT NULL,
    server_id     TEXT NOT NULL,
    sent          BIGINT NOT NULL DEFAULT 0,
    assumed       BIGINT NOT NULL DEFAULT 0,
    limited       BIGINT NOT NULL DEFAULT 0,
    partial       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (membership_id, day, server_id)
);
CREATE INDEX idx_mcp_call_count_tenant ON mcp_call_count(tenant_id, day);
CREATE INDEX idx_mcp_call_count_day ON mcp_call_count(day);
-- mcp_call_cursor: where the next pull of the membership's Agent starts. since is the earliest
-- date that Agent run said it may still change, and agent_run names that run: the Agent honours
-- the cursor only for the run that gave it.
CREATE TABLE mcp_call_cursor (
    membership_id TEXT NOT NULL PRIMARY KEY REFERENCES membership(id) ON DELETE CASCADE,
    since         TEXT NOT NULL,
    agent_run     TEXT NOT NULL
)
