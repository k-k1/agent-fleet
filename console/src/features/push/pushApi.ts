// Web Push endpoints of the Control Plane (#4750). Every call answers the Response so a caller can
// tell "push is not configured on this deployment" (503) from a real failure. The paths stay
// string literals: control-plane/console_routes_test.go reads them as text.
import { raw, rawJSON } from "../../core/api/client.ts";

// The CP's release token for this browser's registration (answered by the add). Sent back with a
// release so a late release for an earlier registration cannot delete a later member's. The af
// prefix makes clearLocalState drop it at sign-out.
// webPush.ts removes it by the same key when it forgets the device id.
const RELEASE_TOKEN_KEY = "af-push-release-token";
// webPush.ts holds a cross-tab lock over the add and other tabs wait a bounded time for it, so the
// add must not hold the lock for long.
const ADD_TIMEOUT_MS = 20_000;
/** The token and the subscription (by endpoint) it was issued for. An empty token means unknown. */
export interface ReleaseBinding {
  endpoint: string;
  token: string;
}
const readSlot = (): string | null => {
  try {
    return localStorage.getItem(RELEASE_TOKEN_KEY);
  } catch {
    return null;
  }
};
const parseSlot = (raw: string | null): ReleaseBinding | null => {
  try {
    const j = JSON.parse(raw || "null");
    return j && typeof j.endpoint === "string" && typeof j.token === "string" ? { endpoint: j.endpoint, token: j.token } : null;
  } catch {
    return null;
  }
};
/** What storage holds right now; take it when a release is decided on, not when it is sent. */
export const snapshotReleaseBinding = (): ReleaseBinding | null => {
  const b = parseSlot(readSlot());
  return b?.endpoint ? b : null;
};
/**
 * Stores the answer of an add; `sent` is the entry as it was when the add was sent. The lock that
 * orders adds across tabs is not waited for forever, so two can be in flight at once, and nothing
 * tells which of them the CP processed last. When another answer was stored while this one was in
 * flight and the two differ, neither token can be trusted to be the row's: the entry is kept with an
 * empty token, so the release goes by the keys alone instead of with a token the CP may have
 * replaced. It stays an entry so that a third overlapping answer cannot write its token back.
 * `v` makes every write distinct, so a rewrite of the same token still counts as another answer.
 * Times are not compared: the clock can be coarse or set back.
 */
const storeReleaseBinding = (b: ReleaseBinding | null, sent: string | null) => {
  try {
    const slot = readSlot();
    const at = parseSlot(slot);
    const overlapped = !!at && slot !== sent;
    const v = Math.random().toString(36).slice(2);
    if (overlapped && (!b || at.token !== b.token || at.endpoint !== b.endpoint)) {
      // The endpoint stays when both answers name it: sign-out uses it to tell its own subscription.
      const endpoint = at.endpoint === b?.endpoint ? at.endpoint : "";
      localStorage.setItem(RELEASE_TOKEN_KEY, JSON.stringify({ endpoint, token: "", v }));
    } else if (b) localStorage.setItem(RELEASE_TOKEN_KEY, JSON.stringify({ ...b, v }));
    else localStorage.removeItem(RELEASE_TOKEN_KEY);
  } catch {
    // The new binding could not be written, and the old one names a subscription this call has just
    // replaced: leaving it would make the next sign-out skip the new subscription. Without a
    // binding the release falls back to the keys alone.
    try {
      localStorage.removeItem(RELEASE_TOKEN_KEY);
    } catch {
      /* storage is unusable; nothing more to do */
    }
  }
};

export interface PushDevice {
  id: string;
  userAgent: string;
  createdAt: string;
  lastOkAt: string;
}

/** The kinds a member may turn off for push; the CP refuses any other (pushsrv.PrefKinds). */
export const PUSH_KINDS = ["question", "plan-approval", "permission-request", "answer-ready", "turn-failed"] as const;
export type PushKind = (typeof PUSH_KINDS)[number];

/**
 * The applicationServerKey; null when this deployment has no Web Push (503) or the member cannot
 * use it (4xx). Throws on a transient failure (network, 5xx other than 503), so a caller can tell
 * "not configured" from "ask again later".
 */
export async function probePushKey(): Promise<string | null> {
  const r = await raw("api/push/config");
  if (r.status >= 400 && r.status < 500) return null;
  // Only the CP's own "not configured" answer is definite; a gateway's bare 503 during a restart is not.
  if (r.status === 503) {
    const code = await r.json().then((j) => j?.error?.code, () => "");
    if (code === "push_unavailable") return null;
    throw new Error("503");
  }
  if (!r.ok) throw new Error(String(r.status));
  const j = await r.json();
  return typeof j?.publicKey === "string" && j.publicKey ? j.publicKey : null;
}

export async function listPushDevices(): Promise<PushDevice[]> {
  const r = await raw("api/push/subscriptions");
  if (!r.ok) throw new Error(String(r.status));
  const j = await r.json();
  return Array.isArray(j?.subscriptions) ? j.subscriptions : [];
}

/**
 * Registers the subscription. `binding` is what this attempt's own answer bound (null when the CP
 * sent no token), whether or not storage took it: a caller that takes the attempt back releases with
 * it rather than with whatever is stored by then. `keep` is asked when the answer arrives: a
 * cancelled attempt must write nothing, since storage is shared with other tabs and the sign-out
 * clears it.
 */
export async function addPushDevice(
  sub: PushSubscriptionJSON,
  keep: () => boolean = () => true,
): Promise<{ id: string; binding: ReleaseBinding | null }> {
  const sent = readSlot();
  const r = await raw("api/push/subscriptions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ endpoint: sub.endpoint, keys: sub.keys }),
    signal: AbortSignal.timeout(ADD_TIMEOUT_MS),
  });
  if (!r.ok) {
    let msg = String(r.status);
    try {
      msg = (await r.json())?.error?.message || msg;
    } catch {
      /* keep the status */
    }
    throw new Error(msg);
  }
  const j = await r.json();
  const binding = typeof j?.releaseToken === "string" && j.releaseToken ? { endpoint: String(sub.endpoint), token: j.releaseToken } : null;
  if (keep()) storeReleaseBinding(binding, sent);
  return { id: String(j?.id || ""), binding };
}

export async function removePushDevice(id: string, signal?: AbortSignal): Promise<void> {
  const r = await raw(`api/push/subscriptions/${encodeURIComponent(id)}`, { method: "DELETE", signal });
  if (!r.ok && r.status !== 404) throw new Error(String(r.status));
}

/** The origin switches a member may turn off for push; the CP refuses any other (pushsrv.PrefOrigins). */
export const PUSH_ORIGINS = ["own", "own-child", "autorun", "autorun-child", "schedule", "schedule-child"] as const;
export type PushOrigin = (typeof PUSH_ORIGINS)[number];

/** The switches saved apart, in offGroups (pushsrv.groupOrigins). */
export const PUSH_GROUPS = ["project", "project-child", "assistant"] as const;
export type PushGroup = (typeof PUSH_GROUPS)[number];

/** Switches that are off until turned on (pushsrv.pushOptIns). */
export const PUSH_OPT_INS = ["project-child-turns"] as const;
export type PushOptIn = (typeof PUSH_OPT_INS)[number];

export interface PushPrefs {
  off: string[];
  offOrigins: string[];
  /** The turned-off project and assistant switches; absent from a Control Plane without them, as is onOrigins. */
  offGroups?: string[];
  onOrigins?: string[];
}

export async function getPushPrefs(): Promise<PushPrefs> {
  const r = await raw("api/push/prefs");
  if (!r.ok) throw new Error(String(r.status));
  const j = await r.json();
  const list = (v: unknown): string[] | undefined => (Array.isArray(v) ? v : undefined);
  return { off: list(j?.off) ?? [], offOrigins: list(j?.offOrigins) ?? [], offGroups: list(j?.offGroups), onOrigins: list(j?.onOrigins) };
}

/** For a download and a comparison, where a field the server did not send must not read as
 *  "nothing is switched off". */
export async function readPushPrefsStrict(): Promise<PushPrefs> {
  const r = await raw("api/push/prefs");
  if (!r.ok) throw new Error(String(r.status));
  const j = await r.json();
  const strings = (v: unknown): v is string[] => Array.isArray(v) && v.every((e) => typeof e === "string");
  if (!strings(j?.off) || !strings(j?.offOrigins)) throw new Error("bad answer");
  return { off: j.off, offOrigins: j.offOrigins, offGroups: strings(j.offGroups) ? j.offGroups : undefined, onOrigins: strings(j.onOrigins) ? j.onOrigins : undefined };
}

export type PushPrefsSave = Partial<Omit<PushPrefs, "offGroups">> & {
  /** The group switches this save flipped, name to on; the CP applies them to what it has saved. */
  setGroups?: Partial<Record<PushGroup, boolean>>;
};

/** A list is left out when it did not change: the CP then keeps the saved one, so a stale screen cannot
 *  undo it. Answers what holds after the save, undefined when that cannot be read. */
export async function putPushPrefs(p: PushPrefsSave): Promise<PushPrefs | undefined> {
  const r = await rawJSON("api/push/prefs", "PUT", p);
  if (!r.ok) throw new Error(String(r.status));
  // The save stands even when the answer cannot be read; the caller then keeps what it sent.
  const j = await r.json?.().catch(() => undefined);
  if (!Array.isArray(j?.off) || !Array.isArray(j?.offOrigins)) return undefined;
  return { off: j.off, offOrigins: j.offOrigins, offGroups: Array.isArray(j.offGroups) ? j.offGroups : undefined, onOrigins: Array.isArray(j.onOrigins) ? j.onOrigins : undefined };
}

/**
 * `tenant` pins the report to the tenant it was made for: a later tenant switch must not re-aim it.
 * `seq` rises with every report the device makes; the CP drops one that arrives after a later one.
 */
export async function postViewing(device: string, session: string, tenant?: string, seq?: number): Promise<void> {
  await raw("api/push/viewing", {
    method: "POST",
    headers: { "Content-Type": "application/json", ...(tenant ? { "X-AF-Tenant": tenant } : {}) },
    body: JSON.stringify({ device, session, ...(seq ? { seq } : {}) }),
    // A POST that never answers must not hold the reports queued behind it.
    signal: AbortSignal.timeout(10_000),
  });
}

/** Sign-out: drops the browser's subscription server-side; the keys are the proof (no session needed). */
export async function releasePushEndpoint(
  sub: PushSubscriptionJSON,
  signal?: AbortSignal,
  binding: ReleaseBinding | null = snapshotReleaseBinding(),
): Promise<void> {
  // A token issued for another subscription is not this one's. Callers that decide on a release
  // before an asynchronous step pass the binding they took first, so a registration made in
  // between (another tab, another member) is not the one released.
  const releaseToken = binding && binding.endpoint === sub.endpoint ? binding.token : "";
  const r = await raw("api/push/release", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ endpoint: sub.endpoint, keys: sub.keys, ...(releaseToken ? { releaseToken } : {}) }),
    signal,
  });
  // A 500 is not "released": the caller must not report the device as gone.
  if (!r.ok) throw new Error(String(r.status));
}
