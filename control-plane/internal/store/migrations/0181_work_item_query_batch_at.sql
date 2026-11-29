-- When the list refresh whose result this query's cached rows hold began asking the provider
-- (#5511). A fixed-width UTC timestamp with nanoseconds, so that string order is time order.
-- A refresh that began earlier than the stored stamp but commits later is skipped for this
-- query: its rows are older, even when they are the ones a newer result dropped or lacked.
-- '' = unknown (every query refreshed before this column), which any batch replaces.
ALTER TABLE work_item_query ADD COLUMN batch_at TEXT NOT NULL DEFAULT '';
