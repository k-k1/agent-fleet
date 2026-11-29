-- When a pull request panel's live read last wrote this row (ADR 0061 decision 24, amended for
-- #5501), as a fixed-width UTC timestamp with nanoseconds so that string order is time order.
-- '' = never: the row is exactly what the last list refresh returned. A refresh whose provider
-- read began before this stamp keeps the live columns instead of putting an older read back.
ALTER TABLE work_item_cache ADD COLUMN live_read_at TEXT NOT NULL DEFAULT '';
