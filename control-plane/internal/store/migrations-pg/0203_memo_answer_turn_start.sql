-- Message queues, the turn start the last-answer read is checked against, Postgres mirror of migrations/0218_memo_answer_turn_start.sql. See that file.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE memo_delivery ADD COLUMN IF NOT EXISTS close_turn_start_at TEXT NOT NULL DEFAULT '';
ALTER TABLE memo_delivery ADD COLUMN IF NOT EXISTS close_start_gen BIGINT NOT NULL DEFAULT 0
