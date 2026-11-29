-- When the provider was asked for this row's pull request columns (title, state, labels, checks,
-- mergeable), by whichever wrote them last: a list refresh or a pull request panel's live read
-- (ADR 0061 decision 24, amended for #5501). A fixed-width UTC timestamp with nanoseconds, so
-- that string order is time order. '' = unknown (every row cached before this column). A write
-- whose read began before the stored stamp keeps the stored columns instead of putting an older
-- read back.
ALTER TABLE work_item_cache ADD COLUMN observed_at TEXT NOT NULL DEFAULT '';
