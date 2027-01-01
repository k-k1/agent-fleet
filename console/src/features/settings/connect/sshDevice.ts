import type { SshDevice } from "./connectApi.ts";

export type SshDeviceStatus = "active" | "expired" | "revoked";

export function sshDeviceStatus(d: SshDevice, nowSec = Date.now() / 1000): SshDeviceStatus {
  if (d.revoked) return "revoked";
  // A deadline of 0 is "not set", never "already past".
  if ((d.idle_expires_at && d.idle_expires_at <= nowSec) || (d.abs_expires_at && d.abs_expires_at <= nowSec)) return "expired";
  return "active";
}
