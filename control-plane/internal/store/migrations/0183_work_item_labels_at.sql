-- When the provider was asked for a cached pull request's labels and label colours (#5503). Until
-- now observed_at ordered them with the title and state, which a read that does not see labels
-- (the watch source's) also advanced, so its newer stamp could keep a refresh's newer labels from
-- landing. Same fixed-width UTC format as observed_at. '' = unknown. Rows cached before this
-- migration take their observed_at.
ALTER TABLE work_item_cache ADD COLUMN labels_at TEXT NOT NULL DEFAULT '';
UPDATE work_item_cache SET labels_at = observed_at;
