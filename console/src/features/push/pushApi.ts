// Web Push endpoints of the Control Plane (#4750). Every call answers the Response so a caller can
// tell "push is not configured on this deployment" (503) from a real failure. The paths stay
// string literals: control-plane/console_routes_test.go reads them as text.
import { raw, rawJSON } from "../../core/api/client.ts";

// The CP's release token for this browser's registration (answered by the add). Sent back with a
// release so a late release for an earlier registration cannot delete a later member's. The af
// prefix makes clearLocalState drop it at sign-out.
// webPush.ts removes it by the same key when it forgets the device id.
const RELEASE_TOKEN_KEY = "af-push-release-token";
// webPush.ts holds a cross-tab lock over the add and other tabs wait a bounded time for it: an add
// that could answer long after that would overwrite a newer binding.
const ADD_TIMEOUT_MS = 20_000;
/** The token and the subscription (by endpoint) it was issued for. */
export interface ReleaseBinding {
  endpoint: string;
  token: string;
}
/** What storage holds right now; take it when a release is decided on, not when it is sent. */
export const snapshotReleaseBinding = (): ReleaseBinding | null => {
  try {
    const j = JSON.parse(localStorage.getItem(RELEASE_TOKEN_KEY) || "null");
    return j && typeof j.endpoint === "string" && typeof j.token === "string" && j.token ? j : null;
  } catch {
    return null;
  }
};
const storeReleaseBinding = (b: ReleaseBinding | null) => {
  try {
    if (b) localStorage.setItem(RELEASE_TOKEN_KEY, JSON.stringify(b));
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
  if (keep()) storeReleaseBinding(binding);
  return { id: String(j?.id || ""), binding };
}

export async function removePushDevice(id: string, signal?: AbortSignal): Promise<void> {
  const r = await raw(`api/push/subscriptions/${encodeURIComponent(id)}`, { method: "DELETE", signal });
  if (!r.ok && r.status !== 404) throw new Error(String(r.status));
}

/** The origin switches a member may turn off for push; the CP refuses any other (pushsrv.PrefOrigins). */
export const PUSH_ORIGINS = ["own", "own-child", "autorun", "autorun-child", "schedule", "schedule-child"] as const;
export type PushOrigin = (typeof PUSH_ORIGINS)[number];

export interface PushPrefs {
  off: string[];
  offOrigins: string[];
}

export async function getPushPrefs(): Promise<PushPrefs> {
  const r = await raw("api/push/prefs");
  if (!r.ok) throw new Error(String(r.status));
  const j = await r.json();
  return { off: Array.isArray(j?.off) ? j.off : [], offOrigins: Array.isArray(j?.offOrigins) ? j.offOrigins : [] };
}

/** `offOrigins` is left out when only kinds change: the CP then keeps the saved origins, so a stale screen cannot undo them. */
export async function putPushPrefs(p: { off: string[]; offOrigins?: string[] }): Promise<void> {
  const r = await rawJSON("api/push/prefs", "PUT", p.offOrigins ? { off: p.off, offOrigins: p.offOrigins } : { off: p.off });
  if (!r.ok) throw new Error(String(r.status));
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
