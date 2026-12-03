-- The Agent run each adopted revision was reported by (ADR 0149 decision 5, issue #5738).
-- Additive: one defaulted column, nothing existing is read differently.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
--
-- run: the Agent run id of the report that stored the row. A row of an earlier run does not
-- vouch for the Agent running now: a restart may have rolled it back to an Agent that adopts
-- nothing. Rows stored before this column read as no run, so the next pull replaces them.
ALTER TABLE mcp_call_adoption ADD COLUMN run TEXT NOT NULL DEFAULT ''
