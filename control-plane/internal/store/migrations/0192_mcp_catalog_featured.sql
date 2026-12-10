-- The tenant's featured list of the MCP catalog (ADR 0150 decision 4, #6081).
--
-- mcp_shortlist_fetch is the deployment's one copy of mcporigin's shortlist: a single row
-- (id = 'mcporigin') holding the newest publication that passed validation, as the featured
-- list it offers (body, JSON of mcpcatalog.FeaturedList, with its digest and generated_at), and
-- the outcome of the latest attempt by its start (attempt_at, and last_error, a failure code,
-- never an error's text, '' for a success). The copy is ordered by
-- generated_at and the outcome by attempt_at, each on its own. A failed or unavailable fetch
-- records last_error and keeps the body: it is never an empty list. Every tenant reviews and
-- applies from this copy.
--
-- tenant_mcp_featured is one tenant's applied list: the digest and generated_at of what it
-- applied ('' and 0 while it holds none), when and by whom ('auto' for the automatic apply),
-- whether later publications apply automatically (off by default, the first list being always an
-- admin's), and the last automatic apply's failure. tenant_mcp_featured_remote holds the
-- applied list's remotes in order, with mcporigin's evidence for the badge and the change set.
-- url is mcporigin's redacted form: no unredacted URL is stored. url_unchanged is mcporigin's
-- evidence (urlUnchanged) that the form is the Registry's URL as listed. relative_to and listed_by
-- are JSON ('' when absent), and read_at is 0 when mcporigin had not read the remote.
--
-- Times are Unix milliseconds. Forward compatible: new tables nothing else reads.
CREATE TABLE mcp_shortlist_fetch (
	id           TEXT    NOT NULL PRIMARY KEY,
	body         TEXT    NOT NULL DEFAULT '',
	digest       TEXT    NOT NULL DEFAULT '',
	generated_at INTEGER NOT NULL DEFAULT 0,
	fetched_at   INTEGER NOT NULL DEFAULT 0,
	attempt_at   INTEGER NOT NULL DEFAULT 0,
	last_error   TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE tenant_mcp_featured (
	tenant_id       TEXT    NOT NULL PRIMARY KEY REFERENCES tenant(id) ON DELETE CASCADE,
	digest          TEXT    NOT NULL DEFAULT '',
	generated_at    INTEGER NOT NULL DEFAULT 0,
	spec_version    TEXT    NOT NULL DEFAULT '',
	prominence_list TEXT    NOT NULL DEFAULT '',
	applied_at      INTEGER NOT NULL DEFAULT 0,
	applied_by      TEXT    NOT NULL DEFAULT '',
	auto_apply      INTEGER NOT NULL DEFAULT 0,
	auto_error_at   INTEGER NOT NULL DEFAULT 0,
	auto_error      TEXT    NOT NULL DEFAULT ''
);
CREATE TABLE tenant_mcp_featured_remote (
	tenant_id      TEXT    NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
	position       INTEGER NOT NULL,
	name           TEXT    NOT NULL,
	version        TEXT    NOT NULL,
	title          TEXT    NOT NULL DEFAULT '',
	remote_index   INTEGER NOT NULL,
	url            TEXT    NOT NULL,
	url_unchanged  INTEGER NOT NULL DEFAULT 0,
	tier           TEXT    NOT NULL,
	relative_to    TEXT    NOT NULL DEFAULT '',
	unconfirmed_by TEXT    NOT NULL DEFAULT '',
	warning_by     TEXT    NOT NULL DEFAULT '',
	issuer_host    TEXT    NOT NULL DEFAULT '',
	read_at        INTEGER NOT NULL DEFAULT 0,
	listed_by      TEXT    NOT NULL DEFAULT '',
	PRIMARY KEY (tenant_id, name, remote_index)
);
CREATE UNIQUE INDEX tenant_mcp_featured_remote_position ON tenant_mcp_featured_remote (tenant_id, position);
