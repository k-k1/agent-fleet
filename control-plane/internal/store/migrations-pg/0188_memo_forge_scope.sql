-- A forge's base can distinguish two servers on one host. Existing references keep their
-- original uniqueness because their scope defaults to the empty string.
ALTER TABLE memo ADD COLUMN IF NOT EXISTS ref_scope TEXT NOT NULL DEFAULT '';
DROP INDEX IF EXISTS idx_memo_open_ref;
CREATE UNIQUE INDEX idx_memo_open_ref ON memo(membership_id, repo, category, ref_provider, lower(ref_key), ref_scope)
  WHERE ref_key <> '' AND state IN ('held', 'pending', 'claimed');
