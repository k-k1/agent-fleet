-- Existing stops lack provenance and must stay closed even if their timestamps match.
ALTER TABLE workspace_launch ADD COLUMN IF NOT EXISTS stop_inferred INTEGER NOT NULL DEFAULT 0;
