// Data layer for settings export / import (docs/log/79 / ADR 0060).
//
// A single JSON file (the bundle) carries only the layers of a person's settings that hold
// no secrets:
//   prefs        - Console personal settings (exactly what ui-prefs syncs)
//   ssm          - AWS SSM profiles / hosts (CP database, per member)
//   gcpProfiles  - Google Cloud profiles (CP database, per member; ADR 0107)
//   instructions - user instructions (~/.config/agent-fleet/user-notes.md)
// Connections (Git / agent / AWS tokens) are never included. The bundle is plain text meant
// to travel by mail or chat, so a single secret in it would change how the whole file must
// be handled.
//
// Pure logic only: no fetch, no React imports. The settings defaults and the "is this key
// accumulated" predicate come from the caller (settings.ts), because settings.ts touches
// localStorage and cannot be imported from node tests — mixing them would turn every test
// here into a DOM test.
//
// Two design points:
//   1. Hosts reference a profile by its display name, not by id. CP ids differ per
//      environment, so carrying an id always forces a re-link on import. The display name is
//      also the basis of the ~/.aws profile name and is a natural key a human can read, so
//      the format itself removes the id problem.
//   2. Import only adds. Anything already present is left alone (same-named profile, host
//      with the same alias+instance). Deleting from an existing environment to move settings
//      in is not worth the risk.

import type { MsgKey } from "../../../lib/i18n/index.ts";
export const BUNDLE_KIND = "agent-fleet-settings";
import { isMachineWrittenSetting } from "../../../lib/settings/prefs.ts";
import { validDuration, validExternalId, validRoleArn, validSessionName } from "./awsRoleChain.ts";

export const BUNDLE_VERSION = 2;

/** Text the member once sent, so a part of its own in a download (ADR 0160 decision 8). */
export const LEARNED_PREFS = ["quickReplies", "quickRepliesPinned", "quickRepliesHidden", "launchHistory"] as const;

export type SectionKey = "prefs" | "learned" | "ssm" | "gcpProfiles" | "instructions" | "workspace" | "notifications";
export const SECTION_KEYS: SectionKey[] = ["prefs", "learned", "ssm", "gcpProfiles", "instructions", "workspace", "notifications"];

/** The name of each part, as a message key. */
export const CATEGORY = {
  prefs: "backup.cat_prefs",
  learned: "backup.cat_learned",
  ssm: "backup.cat_ssm",
  gcpProfiles: "backup.cat_gcp",
  instructions: "backup.cat_instructions",
  workspace: "backup.cat_workspace",
  notifications: "backup.cat_notifications",
} as const satisfies Record<SectionKey, MsgKey>;

export interface SsmProfileEntry {
  label: string;
  startUrl: string;
  ssoRegion: string;
  accountId: string;
  roleName: string;
  region: string;
  /** Only on an assume-role profile (issue #1109); an sso entry carries none of these, so its
   *  bytes are what they always were. `source` is the display name of the SSO profile it
   *  assumes from, not its id (the destination assigns new ids). */
  kind?: "assume_role";
  source?: string;
  /** The source's SSO coordinates (ssoKey), so an import joins the chain to the same sign-in
   *  and never to another profile that happens to share the label. */
  sourceKey?: string;
  /** The existing Settings row to chain to, when the importer matched or the member picked one.
   *  Never in a bundle file (ids differ per environment); the ~/.aws/config import sets it so a
   *  label two rows share cannot send the chain to the other row. */
  sourceId?: string;
  roleArn?: string;
  externalId?: string;
  sessionName?: string;
  durationSeconds?: number;
  /** The profile asks for confirmation before use (ADR 0126). Carried so a gate never drops
   *  out through an export and import; absent when off, so other entries' bytes are unchanged. */
  confirmBeforeUse?: boolean;
  /** The profile is marked as a model route (ADR 0128): usable by the AF route gateway for
   *  Bedrock model calls. Carried so the mark never drops out through an export and import;
   *  absent when off. */
  modelRoute?: boolean;
  /** The shared sign-in an SSO profile is in (ADR 0125), by name: the import joins it or creates
   *  it from the entry's portal. Absent for a sign-in of its own. */
  signIn?: string;
}

export interface SsmHostEntry {
  alias: string;
  /** Display name of the referenced profile, not its id (design point 2 above). */
  profile: string;
  instanceId: string;
  documentName: string;
  region: string;
}

export interface SsmSection {
  profiles: SsmProfileEntry[];
  hosts: SsmHostEntry[];
}

/** A Google Cloud profile as the bundle carries it: the row without its id and its
 *  CP-computed name, both of which the destination assigns again. */
export interface GcpProfileEntry {
  label: string;
  loginMethod: string;
  project: string;
  quotaProject: string;
  account: string;
  region: string;
  zone: string;
  impersonateServiceAccount: string;
}

export interface InstructionsSection {
  /** Absent when the file does not say it, which is not the same as saying nothing. */
  text?: string;
  enabled?: boolean;
  targets: Record<string, boolean>;
}

export interface BundleSections {
  prefs?: Record<string, unknown>;
  ssm?: SsmSection;
  gcpProfiles?: GcpProfileEntry[];
  instructions?: InstructionsSection;
  learned?: Record<string, unknown>;
  /** Workspace settings, by the id of the settings list. Shown by an import, never written. */
  workspace?: Record<string, unknown>;
  /** What is not pushed to the member's browsers. Never an address of one. Shown, never written. */
  notifications?: { off: string[]; offOrigins: string[]; offGroups?: string[]; onOrigins?: string[] };
}

export interface SettingsBundle {
  kind: string;
  version: number;
  exportedAt: string;
  sections: BundleSections;
  /** Parts that could not be read, so that their absence is not taken for an empty one. */
  unread?: SectionKey[];
  /** Fields the secret scan left out. */
  redacted?: string[];
  /** Fields of a file that are missing or of the wrong type: never offered as a change. */
  bad?: string[];
}

const str = (v: unknown): string => (typeof v === "string" ? v.trim() : "");
const key = (v: string): string => v.trim().toLowerCase();

// --- Export ---------------------------------------------------------------------

/** Shallow copy of the settings holding only known keys. Unknown keys written by an older
 *  Console are dropped: the import side rejects them anyway, so carrying them is pointless. */
export function exportablePrefs(
  state: Record<string, unknown>,
  defaults: Record<string, unknown>,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const k of Object.keys(defaults)) {
    if (k in state && !isMachineWrittenSetting(k)) out[k] = state[k];
  }
  return out;
}

/** Convert the CP DTOs (id references) into the bundle shape (display-name references). A
 *  host whose profile cannot be resolved keeps an empty profile, so the import side skips it
 *  with a reason. */
/** A profile / host / GCP row as the lists hand it over: read field by field through `str`, so a
 *  row from an older Control Plane (or a test) with fields missing reads as empty, not as a crash. */
export type LooseRow = Record<string, unknown>;

/** Canonical identity of an SSO profile's sign-in: portal, SSO region, account and role. */
export function ssoKey(row: object | undefined): string {
  const p = row as LooseRow | undefined;
  return [str(p?.startUrl).replace(/\/+$/, ""), str(p?.ssoRegion), str(p?.accountId), str(p?.roleName)].join("|");
}

export function toSsmSection(profiles: LooseRow[], hosts: LooseRow[]): SsmSection {
  const labelOf = new Map<string, string>();
  const byId = new Map<string, LooseRow>();
  for (const p of profiles || []) {
    labelOf.set(String(p?.id ?? ""), str(p?.label));
    byId.set(String(p?.id ?? ""), p);
  }
  return {
    profiles: (profiles || []).map((p) =>
      p?.kind === "assume_role"
        ? {
            kind: "assume_role" as const,
            label: str(p?.label),
            startUrl: "",
            ssoRegion: "",
            accountId: str(p?.accountId),
            roleName: "",
            region: str(p?.region),
            source: labelOf.get(String(p?.sourceProfileId ?? "")) ?? "",
            sourceKey: byId.has(String(p?.sourceProfileId ?? "")) ? ssoKey(byId.get(String(p.sourceProfileId))) : "",
            roleArn: str(p?.roleArn),
            externalId: str(p?.externalId),
            sessionName: str(p?.sessionName),
            ...(Number(p?.durationSeconds) > 0 ? { durationSeconds: Number(p.durationSeconds) } : {}),
            ...(p?.confirmBeforeUse === true ? { confirmBeforeUse: true } : {}),
            ...(p?.modelRoute === true ? { modelRoute: true } : {}),
          }
        : {
            label: str(p?.label),
            startUrl: str(p?.startUrl),
            ssoRegion: str(p?.ssoRegion),
            accountId: str(p?.accountId),
            roleName: str(p?.roleName),
            region: str(p?.region),
            ...(p?.confirmBeforeUse === true ? { confirmBeforeUse: true } : {}),
            ...(p?.modelRoute === true ? { modelRoute: true } : {}),
            ...(str(p?.signIn) ? { signIn: str(p.signIn) } : {}),
          },
    ),
    hosts: (hosts || []).map((h) => ({
      alias: str(h?.alias),
      profile: labelOf.get(String(h?.profileId ?? "")) ?? "",
      instanceId: str(h?.instanceId),
      documentName: str(h?.documentName),
      region: str(h?.region),
    })),
  };
}

function gcpEntry(row: object | undefined): GcpProfileEntry {
  const raw = row as LooseRow | undefined;
  return {
    label: str(raw?.label),
    loginMethod: str(raw?.loginMethod) || "google",
    project: str(raw?.project),
    quotaProject: str(raw?.quotaProject),
    account: str(raw?.account),
    region: str(raw?.region),
    zone: str(raw?.zone),
    impersonateServiceAccount: str(raw?.impersonateServiceAccount),
  };
}

/** Convert the CP's Google Cloud rows into the bundle shape: only the fields a person
 *  entered, so `id`, `name` and `conflict` never travel. */
export function toGcpSection(profiles: LooseRow[]): GcpProfileEntry[] {
  return (profiles || []).map(gcpEntry);
}

/** Convert the user-notes GET response (targets is an array) into the bundle shape
 *  (kind -> on/off). */
export function toInstructionsSection(body: unknown): InstructionsSection {
  const payload = body as
    | { text?: unknown; enabled?: unknown; targets?: { kind?: unknown; supported?: unknown; on?: unknown }[] }
    | null
    | undefined;
  const targets: Record<string, boolean> = {};
  for (const t of payload?.targets || []) {
    if (t && typeof t.kind === "string" && t.supported) targets[t.kind] = t.on === true;
  }
  return {
    text: typeof payload?.text === "string" ? payload.text : "",
    enabled: payload?.enabled !== false,
    targets,
  };
}

export function buildBundle(
  sections: BundleSections,
  exportedAt: string,
  notes: { unread?: SectionKey[]; redacted?: string[] } = {},
): SettingsBundle {
  return {
    kind: BUNDLE_KIND,
    version: BUNDLE_VERSION,
    exportedAt,
    sections,
    ...(notes.unread?.length && { unread: notes.unread }),
    ...(notes.redacted?.length && { redacted: notes.redacted }),
  };
}

const record = (v: unknown): Record<string, unknown> | null =>
  v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((e): e is string => typeof e === "string") : []);

/** Export file name (af-settings-YYYYMMDD-HHmm.json). The time is local. */
export function bundleFileName(at: Date): string {
  const p = (n: number) => String(n).padStart(2, "0");
  return (
    "af-settings-" +
    at.getFullYear() +
    p(at.getMonth() + 1) +
    p(at.getDate()) +
    "-" +
    p(at.getHours()) +
    p(at.getMinutes()) +
    ".json"
  );
}

// --- Parsing --------------------------------------------------------------------

/** What JSON.parse hands back for a bundle file: every member is checked before it is trusted. */
type RawBundle = {
  kind?: unknown;
  version?: unknown;
  exportedAt?: unknown;
  sections?: {
    prefs?: unknown;
    ssm?: { profiles?: unknown; hosts?: unknown };
    gcpProfiles?: unknown;
    instructions?: { text?: unknown; enabled?: unknown; targets?: unknown };
    learned?: unknown;
    workspace?: unknown;
    notifications?: unknown;
  };
  unread?: unknown;
  redacted?: unknown;
};

export type ParseError = "bad_json" | "bad_kind" | "bad_version" | "empty";

// Each field on its own: a missing or mistyped one must not read as "empty" or "on", which the
// screen would offer to write.
function readInstructions(v: Record<string, unknown>, bad: string[], redacted: readonly string[]): InstructionsSection {
  const out: InstructionsSection = { targets: {} };
  const missing = (field: string) => {
    if (!redacted.includes(`instructions.${field}`)) bad.push(`instructions.${field}`);
  };
  if (typeof v.text === "string") out.text = v.text;
  else missing("text");
  if (typeof v.enabled === "boolean") out.enabled = v.enabled;
  else missing("enabled");
  const targets = record(v.targets);
  if (!targets) missing("targets");
  for (const [kind, on] of Object.entries(targets ?? {})) {
    if (typeof on === "boolean") out.targets[kind] = on;
    else bad.push(`instructions.targets.${kind}`);
  }
  return out;
}

/** Read the received JSON as a bundle. Failures come back as a reason code; the caller
 *  supplies the wording. */
export function parseBundle(text: string): { bundle: SettingsBundle } | { error: ParseError } {
  let raw: RawBundle | null;
  try {
    raw = JSON.parse(text);
  } catch {
    return { error: "bad_json" };
  }
  if (!raw || typeof raw !== "object" || raw.kind !== BUNDLE_KIND) return { error: "bad_kind" };
  // The version is deliberately not forward-compatible. Partially applying an unknown
  // version leaves the user with no way to tell what was imported and what was not.
  if (raw.version !== 1 && raw.version !== BUNDLE_VERSION) return { error: "bad_version" };
  const src = raw.sections && typeof raw.sections === "object" ? raw.sections : {};
  const sections: BundleSections = {};
  if (src.prefs && typeof src.prefs === "object" && !Array.isArray(src.prefs)) {
    sections.prefs = src.prefs as Record<string, unknown>;
  }
  if (src.ssm && typeof src.ssm === "object") {
    sections.ssm = {
      profiles: Array.isArray(src.ssm.profiles) ? (src.ssm.profiles as SsmSection["profiles"]) : [],
      hosts: Array.isArray(src.ssm.hosts) ? (src.ssm.hosts as SsmSection["hosts"]) : [],
    };
  }
  if (Array.isArray(src.gcpProfiles)) {
    sections.gcpProfiles = src.gcpProfiles as GcpProfileEntry[];
  }
  const redacted = strings(raw.redacted);
  const bad: string[] = [];
  const ins = record(src.instructions);
  if (ins) sections.instructions = readInstructions(ins, bad, redacted);
  if (raw.version >= 2) {
    const learned = record(src.learned);
    const workspace = record(src.workspace);
    const noti = record(src.notifications);
    if (learned) sections.learned = learned;
    if (workspace) sections.workspace = workspace;
    if (noti) sections.notifications = { off: strings(noti.off), offOrigins: strings(noti.offOrigins), ...(Array.isArray(noti.offGroups) && { offGroups: strings(noti.offGroups) }), ...(Array.isArray(noti.onOrigins) && { onOrigins: strings(noti.onOrigins) }) };
  }
  if (Object.keys(sections).length === 0) return { error: "empty" };
  const unread = strings(raw.unread).filter((k): k is SectionKey => (SECTION_KEYS as string[]).includes(k));
  return {
    bundle: {
      kind: raw.kind,
      version: raw.version,
      exportedAt: str(raw.exportedAt),
      sections,
      ...(unread.length && { unread }),
      ...(redacted.length && { redacted }),
      ...(bad.length && { bad }),
    },
  };
}

/** One of the copies the Agent made (settingsbackup's File) as a bundle, so that a restore and an
 *  import are one screen. A session can write the folder: nothing in it is taken as checked. */
export function parseCopy(text: string): { bundle: SettingsBundle } | { error: ParseError } {
  let raw: Record<string, unknown> | null;
  try {
    raw = record(JSON.parse(text));
  } catch {
    return { error: "bad_json" };
  }
  const prefs = record(raw?.prefs);
  if (!raw || !prefs) return { error: "bad_kind" };
  if (raw.version !== 1) return { error: "bad_version" };
  const sections: BundleSections = { prefs };
  const redacted = strings(raw.left_out)
    .filter((e) => e.startsWith("secret_scan:"))
    .map((e) => e.slice("secret_scan:".length));
  const bad: string[] = [];
  const ins = record(raw.instructions);
  if (ins) sections.instructions = readInstructions(ins, bad, redacted);
  return {
    bundle: {
      kind: BUNDLE_KIND,
      version: BUNDLE_VERSION,
      exportedAt: str(raw.at),
      sections,
      ...(redacted.length && { redacted }),
      ...(bad.length && { bad }),
    },
  };
}

// --- Import (personal settings) -------------------------------------------------

/** Keep only known keys whose value shape matches the default. A mismatched value (another
 *  Console version, or a hand edit) put straight into state breaks every reader at once. */
export function sanitizeImportedPrefs(
  raw: Record<string, unknown>,
  defaults: Record<string, unknown>,
): { patch: Record<string, unknown>; skipped: string[] } {
  const patch: Record<string, unknown> = {};
  const skipped: string[] = [];
  for (const [k, v] of Object.entries(raw || {})) {
    if (!(k in defaults) || isMachineWrittenSetting(k)) {
      skipped.push(k);
      continue;
    }
    if (!sameShape(defaults[k], v)) {
      skipped.push(k);
      continue;
    }
    patch[k] = v;
  }
  return { patch, skipped };
}

function sameShape(def: unknown, v: unknown): boolean {
  if (Array.isArray(def)) return Array.isArray(v);
  if (def === null) return true; // a null default pins no shape
  if (typeof def === "object") return !!v && typeof v === "object" && !Array.isArray(v);
  return typeof v === typeof def;
}

/** Layer the imported values onto the current ones. Accumulated data (learned suggestions,
 *  key bindings, working sets, ...) is never overwritten by an empty value, and objects are
 *  merged rather than replaced: the same hole that once wiped every device's accumulated data
 *  through a whole-object PUT (see the prefsLoaded comment in settings.ts) must not be
 *  reopened by import, which is a single irreversible action. Accumulated arrays (reply
 *  suggestions and the like) are replaced, because element identity cannot be judged here,
 *  but never by an empty array. */
export function mergeImportedPrefs(
  current: Record<string, unknown>,
  patch: Record<string, unknown>,
  isAccumulated: (key: string) => boolean,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(patch)) {
    if (!isAccumulated(k)) {
      out[k] = v;
      continue;
    }
    if (isEmptyValue(v)) continue; // never overwrite with an empty value
    const cur = current[k];
    if (isPlainObject(v) && isPlainObject(cur)) {
      out[k] = { ...(cur as object), ...(v as object) };
      continue;
    }
    out[k] = v;
  }
  return out;
}

function isPlainObject(v: unknown): boolean {
  return !!v && typeof v === "object" && !Array.isArray(v);
}

function isEmptyValue(v: unknown): boolean {
  if (v == null || v === "") return true;
  if (Array.isArray(v)) return v.length === 0;
  if (typeof v === "object") return Object.keys(v as object).length === 0;
  return false;
}

// --- Import (SSM) ---------------------------------------------------------------

export type SkipReason = "exists" | "invalid" | "no_profile";

export interface SsmPlan {
  /** Profiles to create. */
  profiles: SsmProfileEntry[];
  /** Hosts to create; profile is still a display name and is resolved to an id after the
   *  profiles have been created. */
  hosts: SsmHostEntry[];
  skippedProfiles: { label: string; reason: SkipReason }[];
  skippedHosts: { alias: string; reason: SkipReason }[];
}

/** Match the parsed section against what already exists and narrow it to what will actually
 *  be created. A profile counts as existing when the display name matches; a host when both
 *  alias and instance id match. */
export function planSsmImport(
  section: SsmSection,
  existingProfiles: LooseRow[],
  existingHosts: LooseRow[],
): SsmPlan {
  const plan: SsmPlan = { profiles: [], hosts: [], skippedProfiles: [], skippedHosts: [] };
  const haveProfile = new Set((existingProfiles || []).map((p) => key(str(p?.label))));
  const haveHost = new Set(
    (existingHosts || []).map((h) => key(str(h?.alias)) + "\u0000" + key(str(h?.instanceId))),
  );
  // Profile names referenceable after the import = existing plus the ones about to be made.
  const willHave = new Set(haveProfile);
  // Names of the sso profiles a chained entry may name as its source: existing ones, plus the
  // ones this plan creates. Chained entries are handled after the sso ones so that order in the
  // file does not matter.
  // exact label -> sign-in of the sso profiles that exist or will exist after this import. A
  // chain joins a source only by exact label AND the same sign-in: AWS profile names are
  // case-sensitive, and a label that merely folds to the same lower-case string may be another
  // account (the profile list itself folds case, so such an sso entry is "exists", not created).
  const ssoByLabel = new Map<string, string>();
  for (const p of existingProfiles || []) if (p?.kind !== "assume_role") ssoByLabel.set(str(p?.label), ssoKey(p));
  const ssoById = new Map<string, string>();
  for (const p of existingProfiles || []) if (p?.kind !== "assume_role") ssoById.set(String(p?.id ?? ""), ssoKey(p));
  const entries = (section.profiles || []).map((raw) => ({
    raw,
    chained: raw?.kind === "assume_role",
  }));
  for (const { raw, chained } of [...entries.filter((e) => !e.chained), ...entries.filter((e) => e.chained)]) {
    const p: SsmProfileEntry = {
      label: str(raw?.label),
      startUrl: str(raw?.startUrl),
      ssoRegion: str(raw?.ssoRegion),
      accountId: str(raw?.accountId),
      roleName: str(raw?.roleName),
      region: str(raw?.region),
    };
    if (raw?.confirmBeforeUse === true) p.confirmBeforeUse = true;
    if (raw?.modelRoute === true) p.modelRoute = true;
    if (!chained && str(raw?.signIn)) p.signIn = str(raw.signIn);
    if (chained) {
      p.kind = "assume_role";
      p.source = str(raw?.source);
      p.sourceKey = str(raw?.sourceKey);
      if (str(raw?.sourceId)) p.sourceId = str(raw?.sourceId);
      p.roleArn = str(raw?.roleArn);
      p.externalId = str(raw?.externalId);
      p.sessionName = str(raw?.sessionName);
      const d = Number(raw?.durationSeconds);
      if (d > 0) p.durationSeconds = d;
    }
    // Same minimum condition as CP's validateProfile. Without dropping these here the user
    // just sees a row of 400s and cannot tell how many entries were imported.
    const valid = chained
      ? !!p.label && validRoleArn(p.roleArn || "") && validExternalId(p.externalId || "") && validSessionName(p.sessionName || "") && (p.durationSeconds === undefined || validDuration(p.durationSeconds)) && !!p.sourceKey && (p.sourceId ? ssoById.get(p.sourceId) === p.sourceKey : ssoByLabel.get(p.source || "") === p.sourceKey)
      : !!p.label && /^https:\/\/\S+$/.test(p.startUrl) && !!p.ssoRegion;
    if (!valid) {
      plan.skippedProfiles.push({ label: p.label, reason: "invalid" });
      continue;
    }
    if (willHave.has(key(p.label))) {
      plan.skippedProfiles.push({ label: p.label, reason: "exists" });
      continue;
    }
    willHave.add(key(p.label));
    if (!chained) ssoByLabel.set(p.label, ssoKey(p));
    plan.profiles.push(p);
  }
  const seenHost = new Set(haveHost);
  for (const raw of section.hosts || []) {
    const h: SsmHostEntry = {
      alias: str(raw?.alias),
      profile: str(raw?.profile),
      instanceId: str(raw?.instanceId),
      documentName: str(raw?.documentName),
      region: str(raw?.region),
    };
    if (!h.alias || !h.instanceId) {
      plan.skippedHosts.push({ alias: h.alias, reason: "invalid" });
      continue;
    }
    const id = key(h.alias) + "\u0000" + key(h.instanceId);
    if (seenHost.has(id)) {
      plan.skippedHosts.push({ alias: h.alias, reason: "exists" });
      continue;
    }
    if (!h.profile || !willHave.has(key(h.profile))) {
      plan.skippedHosts.push({ alias: h.alias, reason: "no_profile" });
      continue;
    }
    seenHost.add(id);
    plan.hosts.push(h);
  }
  return plan;
}

// --- Import (Google Cloud) -----------------------------------------------------

export interface GcpPlan {
  profiles: GcpProfileEntry[];
  skipped: { label: string; reason: SkipReason }[];
}

/** Narrow the section to the profiles that will be created. Same rules as the AWS profiles:
 *  a label that already exists (case-insensitive) is left alone, and an entry the CP would
 *  refuse for want of a label, a project or a supported login method is skipped with a
 *  reason instead of turning into a row of 400s. */
export function planGcpImport(section: GcpProfileEntry[], existing: readonly object[]): GcpPlan {
  const plan: GcpPlan = { profiles: [], skipped: [] };
  const have = new Set((existing as readonly LooseRow[] || []).map((p) => key(str(p?.label))));
  for (const raw of section || []) {
    const p = gcpEntry(raw);
    if (!p.label || !p.project || p.loginMethod !== "google") {
      plan.skipped.push({ label: p.label, reason: "invalid" });
      continue;
    }
    if (have.has(key(p.label))) {
      plan.skipped.push({ label: p.label, reason: "exists" });
      continue;
    }
    have.add(key(p.label));
    plan.profiles.push(p);
  }
  return plan;
}

// --- Summary --------------------------------------------------------------------

export interface BundleSummary {
  prefs: number;
  profiles: number;
  hosts: number;
  gcpProfiles: number;
  instructionBytes: number;
  instructions: boolean;
}

export function summarizeBundle(b: SettingsBundle): BundleSummary {
  const s = b.sections;
  return {
    prefs: s.prefs ? Object.keys(s.prefs).length : 0,
    profiles: s.ssm?.profiles.length ?? 0,
    hosts: s.ssm?.hosts.length ?? 0,
    gcpProfiles: s.gcpProfiles?.length ?? 0,
    instructionBytes: s.instructions ? utf8Bytes(s.instructions.text ?? "") : 0,
    instructions: !!s.instructions,
  };
}

export function utf8Bytes(s: string): number {
  if (typeof TextEncoder !== "undefined") return new TextEncoder().encode(s).byteLength;
  return s.length;
}
