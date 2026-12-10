-- The daily status check of MCP catalog definitions (ADR 0150 decision 1, #6081).
--
-- mcp_catalog_status holds one row per Registry version a definition was made from. status,
-- status_message and status_at are the last successful read of that exact version, kept apart
-- from the rest so that a deletion is recorded even when the other reads fail. snapshot (JSON,
-- '' before the first) and checked_at are the last check whose reads all succeeded. next_at is
-- when the version is read again, failures the reads that failed since the last whole check.
--
-- mcp_catalog_claim says which membership has a version checked: a slot within the
-- membership's, the tenant's and the table's budgets. A claim is made only for a version the
-- member added through the Control Plane, as its mcp.catalog.add audit row records (the add
-- evidence, kept apart from the slot and never expiring with it). The member's Agent listing the
-- definition renews the claim (seen_at), and its no longer listing it releases it. A claim keeps
-- a version's row (a row no claim names is deleted) and dates what the member may see of the
-- row: nothing read before claimed_at. A claim unseen for 30 days is deleted, and made again
-- from the evidence when the definition is listed again.
--
-- audit_log_actor_action finds a member's adds in the audit log without scanning the tenant's.
--
-- Times are Unix milliseconds. Forward compatible: new tables nothing else reads.
CREATE TABLE mcp_catalog_status (
	registry       TEXT    NOT NULL,
	name           TEXT    NOT NULL,
	version        TEXT    NOT NULL,
	status         TEXT    NOT NULL DEFAULT '',
	status_message TEXT    NOT NULL DEFAULT '',
	status_at      BIGINT  NOT NULL DEFAULT 0,
	snapshot       TEXT    NOT NULL DEFAULT '',
	checked_at     BIGINT  NOT NULL DEFAULT 0,
	attempt_at     BIGINT  NOT NULL DEFAULT 0,
	failures       INTEGER NOT NULL DEFAULT 0,
	next_at        BIGINT  NOT NULL DEFAULT 0,
	PRIMARY KEY (registry, name, version)
);
CREATE INDEX mcp_catalog_status_next ON mcp_catalog_status (next_at);
CREATE TABLE mcp_catalog_claim (
	membership_id TEXT    NOT NULL,
	tenant_id     TEXT    NOT NULL,
	registry      TEXT    NOT NULL,
	name          TEXT    NOT NULL,
	version       TEXT    NOT NULL,
	claimed_at    BIGINT  NOT NULL,
	seen_at       BIGINT  NOT NULL,
	PRIMARY KEY (membership_id, registry, name, version)
);
CREATE INDEX mcp_catalog_claim_key ON mcp_catalog_claim (registry, name, version);
CREATE INDEX mcp_catalog_claim_tenant ON mcp_catalog_claim (tenant_id);
CREATE INDEX audit_log_actor_action ON audit_log (tenant_id, actor_id, action, at);
