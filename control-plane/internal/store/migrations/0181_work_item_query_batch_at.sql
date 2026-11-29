-- Which list refresh a query's cached rows and fetch record come from (#5511). Both are fixed-width
-- UTC timestamps with nanoseconds, so that string order is time order, and both name when a
-- refresh began asking the provider. '' = unknown (every query refreshed before these columns).
--   batch_at   the refresh whose rows the query holds. A refresh that began earlier but commits later
--              is skipped for the query: its rows are older, even when they are the ones a newer
--              result dropped or lacked.
--   attempt_at the latest refresh that wrote the query's fetch record (fetched_at, last_error,
--              match_total), success or failure. A refresh that began earlier leaves the record alone.
ALTER TABLE work_item_query ADD COLUMN batch_at TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_query ADD COLUMN attempt_at TEXT NOT NULL DEFAULT '';
