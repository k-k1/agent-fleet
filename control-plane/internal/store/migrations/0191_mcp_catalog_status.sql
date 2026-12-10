-- The daily status check of MCP catalog definitions (ADR 0150 decision 1, #6081).
--
-- mcp_catalog_status holds one row per Registry version a definition was made from. status,
-- status_message and status_at are the last successful read of that exact version, kept apart
-- from the rest so that a deletion is recorded even when the other reads fail. snapshot (JSON,
-- '' before the first) and checked_at are the last check whose reads all succeeded. next_at is
-- when the version is read again, failures the reads that failed since the last whole check.
--
-- mcp_catalog_claim says which membership holds a definition of which version. Only the
-- Control Plane's own successful add makes a claim, so a claim is the evidence that the member
-- added that version through the catalog. The member's Agent listing the definition renews it
-- (seen_at), and its no longer listing it releases it. A claim bounds what each membership and
-- tenant may make the Control Plane read, keeps a version's row (a row no claim names is
-- deleted), and dates what the member may see of the row: nothing read before claimed_at. A
-- claim unseen for 30 days is deleted. The audit log's mcp.catalog.add rows already tie members
-- to versions.
--
-- Times are Unix milliseconds. Forward compatible: new tables nothing else reads.
CREATE TABLE mcp_catalog_status (
	registry       TEXT    NOT NULL,
	name           TEXT    NOT NULL,
	version        TEXT    NOT NULL,
	status         TEXT    NOT NULL DEFAULT '',
	status_message TEXT    NOT NULL DEFAULT '',
	status_at      INTEGER NOT NULL DEFAULT 0,
	snapshot       TEXT    NOT NULL DEFAULT '',
	checked_at     INTEGER NOT NULL DEFAULT 0,
	attempt_at     INTEGER NOT NULL DEFAULT 0,
	failures       INTEGER NOT NULL DEFAULT 0,
	next_at        INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (registry, name, version)
);
CREATE INDEX mcp_catalog_status_next ON mcp_catalog_status (next_at);
CREATE TABLE mcp_catalog_claim (
	membership_id TEXT    NOT NULL,
	tenant_id     TEXT    NOT NULL,
	registry      TEXT    NOT NULL,
	name          TEXT    NOT NULL,
	version       TEXT    NOT NULL,
	claimed_at    INTEGER NOT NULL,
	seen_at       INTEGER NOT NULL,
	PRIMARY KEY (membership_id, registry, name, version)
);
CREATE INDEX mcp_catalog_claim_key ON mcp_catalog_claim (registry, name, version);
CREATE INDEX mcp_catalog_claim_tenant ON mcp_catalog_claim (tenant_id);
