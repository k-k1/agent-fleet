-- Whether a mirrored link names a pull request or an issue, as the launch recorded it (#5062): the
-- two keys look the same, and a launch item has no URL, so without it a stopped Workspace's board
-- draws a launch PR that was never read as a ticket. '' = not known. Additive: a new column with a
-- default, which an older Control Plane never reads.
ALTER TABLE session_work_link ADD COLUMN kind TEXT NOT NULL DEFAULT '';
