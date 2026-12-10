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
-- member added through the Control Plane. The member's Agent listing the definition renews the
-- claim (seen_at for the 30-day lapse, seen_gen the list's generation), and its no longer listing
-- it releases it. A
-- claim keeps a version's row (a row no claim names is deleted) and dates what the member may
-- see of the row: nothing read before claimed_at. A claim unseen for 30 days is deleted, and
-- made again from the evidence when the definition is listed again.
--
-- mcp_catalog_added is that evidence: each registry, name and version a member (identity, in a
-- tenant) added through the Control Plane. Only the add writes it, and nothing expires it with a
-- claim. Like the audit log it is kept, one row per version a member ever added.
--
-- mcp_catalog_list issues each membership's list generations: issued counts the lists asked
-- of its Agent, each taking the next number before the Agent is read, and applied is the newest
-- one acted on. Lists are ordered by these numbers, never by a clock, so an older list finishing
-- later never claims what a newer one found gone, nor releases what it renewed. A row with no
-- claim of its membership, untouched for 30 days, is deleted.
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
	seen_gen      INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (membership_id, registry, name, version)
);
CREATE INDEX mcp_catalog_claim_key ON mcp_catalog_claim (registry, name, version);
CREATE INDEX mcp_catalog_claim_tenant ON mcp_catalog_claim (tenant_id);
CREATE TABLE mcp_catalog_added (
	tenant_id TEXT    NOT NULL,
	actor_id  TEXT    NOT NULL,
	registry  TEXT    NOT NULL,
	name      TEXT    NOT NULL,
	version   TEXT    NOT NULL,
	added_at  INTEGER NOT NULL,
	PRIMARY KEY (tenant_id, actor_id, registry, name, version)
);
CREATE TABLE mcp_catalog_list (
	membership_id TEXT    PRIMARY KEY,
	issued        INTEGER NOT NULL DEFAULT 0,
	applied       INTEGER NOT NULL DEFAULT 0,
	touched_at    INTEGER NOT NULL DEFAULT 0
);
