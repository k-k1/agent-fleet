-- Workspace SSH (ADR 0152, addendum 2026-12-18). The tenant opt-in is off by default: existing
-- tenants get no SSH until an administrator turns it on.
ALTER TABLE tenant ADD COLUMN ssh_enabled INTEGER NOT NULL DEFAULT 0;

-- One registered key of one membership: a device. code_hash names the approval code it was
-- registered from, so replaying that code can take the device down. A revoked row stays until
-- pruned, so the Console can still show it.
CREATE TABLE IF NOT EXISTS ssh_device(
  id              TEXT PRIMARY KEY,
  membership_id   TEXT NOT NULL,
  tenant_id       TEXT NOT NULL,
  identity_id     TEXT NOT NULL,
  name            TEXT NOT NULL DEFAULT '',
  os              TEXT NOT NULL DEFAULT '',
  helper_version  TEXT NOT NULL DEFAULT '',
  public_key      TEXT NOT NULL,
  fingerprint     TEXT NOT NULL,
  code_hash       TEXT NOT NULL DEFAULT '',
  last_addr       TEXT NOT NULL DEFAULT '',
  created_at      BIGINT NOT NULL,
  last_used_at    BIGINT NOT NULL DEFAULT 0,
  idle_expires_at BIGINT NOT NULL,
  abs_expires_at  BIGINT NOT NULL,
  revoked_at      BIGINT NOT NULL DEFAULT 0,
  revoked_reason  TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS ssh_device_fingerprint ON ssh_device(fingerprint);
CREATE INDEX IF NOT EXISTS ssh_device_membership ON ssh_device(membership_id);
CREATE INDEX IF NOT EXISTS ssh_device_tenant ON ssh_device(tenant_id);
CREATE INDEX IF NOT EXISTS ssh_device_code ON ssh_device(code_hash);

-- kind is ticket (the member's consent, single use) or code (what the helper redeems, single
-- use). A spent row stays until it expires so that presenting it again is recognised as a replay.
CREATE TABLE IF NOT EXISTS ssh_approval(
  hash           TEXT PRIMARY KEY,
  kind           TEXT NOT NULL,
  membership_id  TEXT NOT NULL,
  tenant_id      TEXT NOT NULL,
  identity_id    TEXT NOT NULL,
  public_key     TEXT NOT NULL,
  fingerprint    TEXT NOT NULL,
  name           TEXT NOT NULL DEFAULT '',
  os             TEXT NOT NULL DEFAULT '',
  helper_version TEXT NOT NULL DEFAULT '',
  state          TEXT NOT NULL DEFAULT '',
  expires_at     BIGINT NOT NULL,
  used_at        BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS ssh_approval_membership ON ssh_approval(membership_id);
CREATE INDEX IF NOT EXISTS ssh_approval_tenant ON ssh_approval(tenant_id);
CREATE INDEX IF NOT EXISTS ssh_approval_expires ON ssh_approval(expires_at);
