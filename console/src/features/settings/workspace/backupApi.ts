// backupApi — typed wrappers for the endpoints the settings export / import tab (BackupTab)
// reads and writes. The paths stay string literals here: control-plane/console_routes_test.go
// reads them as text to prove each one has a route.
//
// Replies follow api.ts: `T | { error }`, told apart by `isOk`.
import { api, rawJSON, apiJSONStatus } from "../../../core/api/client.ts";
import type { Reply } from "../api.ts";
import type { GcpProfileEntry } from "./settingsBundle.ts";

/** One SSM profile or host row as the export / import planners read it. Their field-by-field
 *  narrowing lives in settingsBundle.ts, which also serves the AWS import flows, so the row
 *  stays open here rather than duplicating the SSM tab's own wire type. */
export type BackupRow = Record<string, unknown>;

/** One Google Cloud profile (control-plane/gcp_profiles.go gcpProfileDTO). */
export type GcpProfileRow = {
  id: string;
  label: string;
  loginMethod: string;
  project: string;
  quotaProject: string;
  account: string;
  region: string;
  zone: string;
  impersonateServiceAccount: string;
  /** The gcloud configuration name the CP derives; ignored on input. */
  name: string;
  /** Present only when another label maps to the same name. */
  conflict?: { reason: string; labels: string[] };
};

/** One agent kind's row in the user-instructions answer (workspace/agent instrTarget). */
export type UserNotesTarget = {
  kind: string;
  supported: boolean;
  /** Why an unsupported kind is unsupported. */
  reason?: string;
  delivery?: string;
  path?: string;
  /** The member's choice; always false for an unsupported kind. */
  on: boolean;
  /** Whether the state on disk matches the choice right now. */
  applied: boolean;
  error?: string;
};

/** GET /api/user-notes (workspace/agent/agent_instructions.go instrStateWire). */
export type UserNotes = {
  /** The saved state could not be read: text and switches are not it. */
  unreadable?: boolean;
  text: string;
  bytes: number;
  max_bytes: number;
  enabled: boolean;
  path: string;
  targets: UserNotesTarget[];
  fleet_bytes: number;
};

export const listSsmProfileRows = (): Promise<Reply<BackupRow[]>> => api("api/ssm/profiles");
export const listSsmHostRows = (): Promise<Reply<BackupRow[]>> => api("api/ssm/hosts");
export const listGcpProfiles = (): Promise<Reply<GcpProfileRow[]>> => api("api/gcp/profiles");
export const getUserNotes = (): Promise<Reply<UserNotes>> => api("api/user-notes");

/** GET /api/settings-backup: the copies the Agent made by itself (ADR 0160 decision 7). */
export type SettingsBackups = {
  dir: string;
  copies: { name: string; at: string; reason: string }[];
  /** The last copy that could not be made, until one is. */
  failed?: { at: string; reason: string };
};

export const getSettingsBackups = (): Promise<Reply<SettingsBackups>> => api("api/settings-backup");

/** Asks for the copy that comes before an import. False when it was not made and the import must not
 *  go on; an Agent from before these copies makes none and loses nothing by going on. */
export async function copyBeforeImport(): Promise<boolean> {
  // The status as well as the body: a failure whose body names no error must not pass.
  const { status, res } = await apiJSONStatus("api/settings-backup", "POST", { reason: "import" });
  const made = (res as { made?: unknown } | null)?.made;
  if (status >= 200 && status < 300) return typeof made === "string" && made !== "";
  if (status !== 404 && status !== 405) return false;
  // A 404 does not tell an old Agent from a proxy. The Agent says itself whether it makes copies.
  const notes = (await getUserNotes()) as (Partial<UserNotes> & { backup?: boolean }) | null;
  return Array.isArray(notes?.targets) && !notes.backup;
}

/** Returns the raw Response: one POST per profile, each answered (and counted) on its own. */
export const createGcpProfile = (profile: GcpProfileEntry): Promise<Response> =>
  rawJSON("api/gcp/profiles", "POST", profile);
