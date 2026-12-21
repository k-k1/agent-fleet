-- Postgres mirror of migrations/0211_session_work_link_awaiting_approval.sql. Additive: a new
-- column with a default.
ALTER TABLE session_work_link ADD COLUMN IF NOT EXISTS awaiting_approval INTEGER NOT NULL DEFAULT 0;
