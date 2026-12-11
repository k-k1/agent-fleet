-- Who was told that a catalog version tenant definitions are pinned to is gone from the Registry
-- (ADR 0150, #6081 phase 4 part 5b): one row per version, tenant and tenant administrator told.
--
-- The notice itself lives in notification, which a retention sweep empties: this row is what
-- keeps a recipient from being told the same deletion twice, however long the deletion lasts.
-- It is written in the same transaction as the notice, by a statement that reads the recipient's
-- active tenant_admin membership, the active tenant and the definition's pin, so nobody is told
-- who was not one at that moment. A row goes when its tenant no longer pins the version, its
-- membership is gone, or a check reads the version back from the Registry: a version deleted
-- again after that is a new deletion. told_at is Unix milliseconds.
--
-- Forward compatible: a new table nothing older reads.
CREATE TABLE mcp_catalog_gone_notice (
	registry      TEXT    NOT NULL,
	name          TEXT    NOT NULL,
	version       TEXT    NOT NULL,
	tenant_id     TEXT    NOT NULL,
	membership_id TEXT    NOT NULL,
	told_at       BIGINT  NOT NULL,
	PRIMARY KEY (registry, name, version, tenant_id, membership_id)
);
