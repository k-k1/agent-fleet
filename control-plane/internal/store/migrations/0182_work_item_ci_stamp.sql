-- A cached pull request's CI (checks) and mergeability each get their own observed stamp and the
-- head commit they were read for (#5514). observed_at orders title, state and labels only. A live
-- read that could not confirm CI used to stamp the row anyway, and the stale CI it kept then
-- outranked a refresh that had read the new head's CI.
--   *_at   when the provider was asked for that column, in the same fixed-width UTC format as
--          observed_at. '' = unknown. Rows cached before this migration take their observed_at.
--   *_head the head commit the value was read for, truncated to 12 lowercase characters (the
--          length Bitbucket's list payload carries). '' = unknown (an Agent that does not send
--          it, or a row that was never read).
--   head_seen, head_seen_at  the newest known head commit any read of the pull request saw, and
--          when. It orders heads independently of the CI values: a read that saw an older head
--          than this one must not store its CI, whatever the value stamps say.
ALTER TABLE work_item_cache ADD COLUMN checks_at TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_cache ADD COLUMN checks_head TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_cache ADD COLUMN mergeable_at TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_cache ADD COLUMN mergeable_head TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_cache ADD COLUMN head_seen TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_cache ADD COLUMN head_seen_at TEXT NOT NULL DEFAULT '';
UPDATE work_item_cache SET checks_at = observed_at, mergeable_at = observed_at;
