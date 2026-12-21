-- Whether every pending check of a mirrored PR link is a workflow held for a maintainer's
-- approval (0/1), so a stopped Workspace's board words the wait as "waiting for approval" rather
-- than "running". Additive: a new column with a default, which an older Control Plane never reads.
ALTER TABLE session_work_link ADD COLUMN awaiting_approval INTEGER NOT NULL DEFAULT 0;
