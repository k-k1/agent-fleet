-- Message queues, the turn start the last-answer read is checked against (issue #6997).
-- close_turn_start_at is when the root session's latest turn started (lastTurnStartAt, the Agent's
-- clock) as a kept read of the Agent saw it, "" when that read showed none, and close_start_gen
-- that read's number (held_gen). Both are written with every kept read while the delivery is open,
-- and hold only while close_start_gen equals held_gen. A session whose latest turn started at any
-- other time was taken up again after that read, however soon.
-- Forward compatible: columns with defaults. A binary that predates them ignores them and compares
-- the turn start with the time of the close, as it did.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE memo_delivery ADD COLUMN close_turn_start_at TEXT NOT NULL DEFAULT '';
ALTER TABLE memo_delivery ADD COLUMN close_start_gen INTEGER NOT NULL DEFAULT 0
