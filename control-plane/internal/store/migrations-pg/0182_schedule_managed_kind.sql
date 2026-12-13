-- An omitted kind identifies writes from a Control Plane that did not record provenance.
ALTER TABLE schedule ADD COLUMN IF NOT EXISTS managed_kind TEXT NOT NULL DEFAULT 'legacy'
