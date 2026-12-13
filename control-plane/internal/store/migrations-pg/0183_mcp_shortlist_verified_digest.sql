-- Bind verification to the copy's digest so a write from an older binary cannot inherit it.
ALTER TABLE mcp_shortlist_fetch ADD COLUMN IF NOT EXISTS verified_digest TEXT NOT NULL DEFAULT '';
