-- Message queues: a refused create's reason, Postgres mirror of migrations/0201_memo_delivery_refusal.sql. See that file.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE memo_delivery ADD COLUMN IF NOT EXISTS refusal TEXT NOT NULL DEFAULT '';
ALTER TABLE memo_delivery ADD COLUMN IF NOT EXISTS refusal_held INTEGER NOT NULL DEFAULT 0
