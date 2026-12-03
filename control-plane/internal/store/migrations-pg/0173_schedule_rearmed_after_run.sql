-- Schedule outcome (issue #5693), Postgres mirror of
-- migrations/0188_schedule_rearmed_after_run.sql. See that file for semantics.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE schedule ADD COLUMN IF NOT EXISTS rearmed_after_run INTEGER NOT NULL DEFAULT 0
