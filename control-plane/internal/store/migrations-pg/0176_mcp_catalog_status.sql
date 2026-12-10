-- The daily status check of MCP catalog definitions (ADR 0150 decision 1, #6081). A member's
-- definitions live only in their Agent's store, so the Control Plane keeps one row per Registry
-- version a definition was made from, with no member or tenant column: the version's last
-- successful check (snapshot, JSON, '' before the first) and when it was taken, the schedule of
-- the next read (next_at, with failures counting the reads that failed since the last
-- success), and when an add or a member's Console last named it (seen_at: a row unseen for 30
-- days is deleted). Times are Unix milliseconds. Forward compatible: a new table nothing else reads.
CREATE TABLE mcp_catalog_status (
	registry   TEXT    NOT NULL,
	name       TEXT    NOT NULL,
	version    TEXT    NOT NULL,
	snapshot   TEXT    NOT NULL DEFAULT '',
	checked_at BIGINT  NOT NULL DEFAULT 0,
	attempt_at BIGINT  NOT NULL DEFAULT 0,
	failures   INTEGER NOT NULL DEFAULT 0,
	next_at    BIGINT  NOT NULL DEFAULT 0,
	seen_at    BIGINT  NOT NULL DEFAULT 0,
	PRIMARY KEY (registry, name, version)
);
CREATE INDEX mcp_catalog_status_next ON mcp_catalog_status (next_at);
