-- The page of the GitLab or Gitea / Forgejo item a session was started from (#6351): such a key names
-- its server by host only, and the page tells two servers of one host apart. '' = another provider,
-- or a row from before. Additive: a new column with a default, which an older Control Plane never
-- reads.
ALTER TABLE work_item_session ADD COLUMN IF NOT EXISTS item_url TEXT NOT NULL DEFAULT '';
