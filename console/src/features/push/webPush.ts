// Browser side of Web Push (#4750): subscribe / unsubscribe this device through the service worker
// (public/sw.js), and release it on sign-out. Nothing here caches or intercepts a request.
import { addPushDevice, probePushKey, releasePushEndpoint, removePushDevice, snapshotReleaseBinding, type ReleaseBinding } from "./pushApi.ts";
import { recordPushSignedOut, restorePushOwner } from "./pushOwner.ts";

// The CP's id of this browser's subscription, kept to mark "this device" in the list. Best effort:
// without it the list simply marks nothing. The af prefix makes clearLocalState drop it at sign-out.
const ID_KEY = "af-push-sub-id";

export type PushSupport = "ok" | "unsupported";

export function pushSupport(): PushSupport {
  return "serviceWorker" in navigator && "PushManager" in window && "Notification" in window ? "ok" : "unsupported";
}

async function registration(): Promise<ServiceWorkerRegistration | null> {
  if (pushSupport() !== "ok") return null;
  try {
    return (await navigator.serviceWorker.getRegistration()) ?? null;
  } catch {
    return null;
  }
}

export async function currentSubscription(): Promise<PushSubscription | null> {
  const reg = await registration();
  try {
    return (await reg?.pushManager.getSubscription()) ?? null;
  } catch {
    return null;
  }
}

/** Like currentSubscription, but a failed read rejects instead of reading as "none". */
async function readSubscription(): Promise<PushSubscription | null> {
  if (pushSupport() !== "ok") return null;
  const reg = await navigator.serviceWorker.getRegistration();
  return (await reg?.pushManager.getSubscription()) ?? null;
}

export const thisDeviceId = (): string => {
  try {
    return localStorage.getItem(ID_KEY) || "";
  } catch {
    return "";
  }
};
const storeDeviceId = (id: string) => {
  try {
    localStorage.setItem(ID_KEY, id);
  } catch {
    /* quota / private mode: the list just marks no device */
  }
};
// The release token pushApi keeps beside the id; it ends with the id it belongs to.
const RELEASE_TOKEN_KEY = "af-push-release-token";
// The stored entry itself, not the binding read from it: one whose token was dropped reads as no
// binding, and it still was written by another registration.
const releaseEntry = (): string | null => {
  try {
    return localStorage.getItem(RELEASE_TOKEN_KEY);
  } catch {
    return null;
  }
};
/**
 * `was` is the entry the caller started from: a stored one that differs was written by a
 * registration made since (another tab), and both it and the id are then that one's.
 */
const forgetDeviceId = (was: string | null) => {
  const now = releaseEntry();
  if (now !== null && now !== was) return;
  try {
    localStorage.removeItem(RELEASE_TOKEN_KEY);
    localStorage.removeItem(ID_KEY);
  } catch {
    /* ignore */
  }
};

/**
 * The CP's id for a subscription: the first 8 bytes of SHA-256 over the endpoint, hex (the CP's
 * store.PushSubscriptionID). "" where the browser has no SubtleCrypto.
 */
async function derivedDeviceId(endpoint: string): Promise<string> {
  try {
    const sum = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(endpoint));
    return [...new Uint8Array(sum).slice(0, 8)].map((b) => b.toString(16).padStart(2, "0")).join("");
  } catch {
    return "";
  }
}

/**
 * The CP row id of this browser's subscription, "" when it can be told by neither means. Derived from the endpoint rather than read from
 * localStorage alone: the stored id is lost with the storage (cleared site data, another profile
 * mode) while the subscription and its CP row live on.
 */
export async function deviceIdFor(sub: PushSubscription): Promise<string> {
  return (await derivedDeviceId(sub.endpoint)) || thisDeviceId();
}

function b64urlToBytes(s: string): Uint8Array<ArrayBuffer> {
  const pad = "=".repeat((4 - (s.length % 4)) % 4);
  const bin = atob((s + pad).replace(/-/g, "+").replace(/_/g, "/"));
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function bytesToB64url(buf: ArrayBuffer | null | undefined): string {
  if (!buf) return "";
  let bin = "";
  for (const b of new Uint8Array(buf)) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/** Whether the browser's subscription was made with the CP's current key (false after a key rotation). */
export function subscriptionMatchesKey(sub: PushSubscription, key: string): boolean {
  return bytesToB64url(sub.options?.applicationServerKey) === key.replace(/=+$/, "");
}

// "cancelled": the member signed out while the enable was running; nothing is left registered.
export type EnableResult = "ok" | "denied" | "unsupported" | "unavailable" | "cancelled";

// A sign-out stops the enables that are running (epoch) and keeps new ones from starting for a
// window (blockedUntil): a subscription made after the release read would be registered under the
// account that is leaving and reach whoever signs in next. The block is a window, not a latch,
// because a sign-out can be called off after it started (the browser's "leave this page?" prompt
// on a terminal pane): the person then stays and must be able to turn push on again.
let epoch = 0;
let blockedUntil = 0;
const SIGN_OUT_BLOCK_EXTRA_MS = 5_000;
// Enables that have started changing something; the sign-out waits for them (inside its own
// deadline) so that what they take back is done before the page goes. One that is still asking for
// permission or reading the key has changed nothing and is not waited for.
const running = new Set<Promise<unknown>>();

const KEY_READ_TIMEOUT_MS = 5_000;
const RELEASE_TIMEOUT_MS = 10_000;

// The subscription and the release binding are shared by every tab of this browser, so the steps
// that change them run one tab at a time: otherwise a late answer of an older registration
// overwrites a newer one's binding, and taking back a failed one removes the row another tab just
// made. The wait is bounded because a holder can be stuck (a browser call that never settles, a
// suspended tab); running unordered then beats never running. It outlasts one holder whose requests
// all run to their limits (release, add, take-back). Adds that overlap anyway cannot leave a wrong
// release token behind (pushApi's storeReleaseBinding).
const LOCK_NAME = "af-push-registration";
const LOCK_WAIT_MS = 60_000;

async function oneTabAtATime<T>(fn: () => Promise<T>): Promise<T> {
  const locks = navigator.locks;
  if (!locks) return fn();
  const wait = new AbortController();
  const timer = setTimeout(() => wait.abort(), LOCK_WAIT_MS);
  let granted = false;
  try {
    return await locks.request(LOCK_NAME, { signal: wait.signal }, () => {
      granted = true;
      clearTimeout(timer);
      return fn();
    });
  } catch (e) {
    if (granted) throw e;
    return fn();
  } finally {
    clearTimeout(timer);
  }
}

const READY_TIMEOUT_MS = 10_000;
// serviceWorker.ready never settles when the worker failed to register; bound it so the UI recovers.
function swReady(): Promise<ServiceWorkerRegistration> {
  return Promise.race([
    navigator.serviceWorker.ready,
    new Promise<never>((_, rej) => setTimeout(() => rej(new Error("service worker not ready")), READY_TIMEOUT_MS)),
  ]);
}

/**
 * Asks permission, subscribes and registers this browser with the CP. `key` is the CP's public key
 * as the screen last saw it, loaded before the click: requestPermission is the first await so it
 * still runs inside the user's tap (iOS refuses the prompt once the activation has lapsed). The key
 * is read again right after the prompt, since the CP may have rotated it while the screen was open;
 * the screen's copy is used only when that read fails or takes too long. Throws the CP's message on
 * refusal. Resolves "cancelled" (never an error) once a sign-out has started.
 */
export function enablePush(key: string | null, onKey?: (used: string) => void): Promise<EnableResult> {
  let p: Promise<EnableResult>;
  const begin = () => {
    running.add(p);
    const done = () => void running.delete(p);
    p.then(done, done);
  };
  p = doEnable(key, begin, onKey);
  return p;
}

async function doEnable(key: string | null, begin: () => void, onKey?: (used: string) => void): Promise<EnableResult> {
  if (Date.now() < blockedUntil) return "cancelled";
  const mine = epoch;
  const gone = () => epoch !== mine;
  if (pushSupport() !== "ok") return "unsupported";
  if (!key) return "unavailable";
  try {
    const perm = Notification.permission === "default" ? await Notification.requestPermission() : Notification.permission;
    if (gone()) return "cancelled"; // an answer that arrives while the page is leaving says nothing worth showing
    if (perm !== "granted") return "denied";
    const fresh = await readKey(key);
    if (gone()) return "cancelled";
    if (!fresh) return "unavailable";
    onKey?.(fresh);
    const reg = await swReady();
    if (gone()) return "cancelled";
    // The subscription is read inside the turn: another tab's enable may replace or end it.
    return await oneTabAtATime(() => register(reg, fresh, gone, begin));
  } catch (e) {
    // A failure on the way out (a permission or key read, a worker that is gone) is not news.
    if (gone()) return "cancelled";
    throw e;
  }
}

/** The part of an enable that changes the subscription or its CP row. */
async function register(reg: ServiceWorkerRegistration, fresh: string, gone: () => boolean, begin: () => void): Promise<EnableResult> {
  if (gone()) return "cancelled"; // signed out while waiting for another tab's turn
  let created: PushSubscription | null = null;
  try {
    let sub = await reg.pushManager.getSubscription();
    if (gone()) return "cancelled";
    begin();
    if (sub && !subscriptionMatchesKey(sub, fresh)) {
      // Made with a key the CP no longer sends with (rotation): its pushes would be refused, so end
      // it on both sides first (the old row also frees a slot at the device cap) and start over.
      // The CP row goes first and its failure stops the swap: the old keys are needed to retry.
      const entry = releaseEntry();
      await releasePushEndpoint(sub.toJSON(), AbortSignal.timeout(RELEASE_TIMEOUT_MS), snapshotReleaseBinding());
      if (gone()) return "cancelled";
      await sub.unsubscribe().catch(() => {});
      forgetDeviceId(entry);
      sub = null;
    }
    if (gone()) return "cancelled";
    // Only a subscription this call made is taken back on a failure: one that was already there
    // belongs to an earlier enable and is not this call's to end.
    if (!sub) {
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64urlToBytes(fresh) });
      created = sub;
    }
    if (gone()) {
      if (created) await created.unsubscribe().catch(() => {});
      return "cancelled";
    }
    // The endpoint and keys are taken before the POST: whatever the POST's fate, a sign-out that
    // started meanwhile can still release this exact subscription.
    const json = sub.toJSON();
    const before = releaseEntry();
    let added: Awaited<ReturnType<typeof addPushDevice>>;
    try {
      added = await addPushDevice(json, () => !gone());
    } catch (e) {
      // A subscription the CP does not know would be a device that silently gets nothing. When the
      // answer was lost the CP may have the row anyway, so a sign-out also releases it. By the keys
      // alone: the token of a lost answer is unknown, and a stored one belongs to an earlier add.
      if (gone()) {
        await takeBack(json, sub, null, before);
        return "cancelled";
      }
      if (created) await created.unsubscribe().catch(() => {});
      if (gone()) {
        // The sign-out started while the local end was being ended: its own read found nothing,
        // so the CP row (if the lost answer hid one) is released here with the keys taken above.
        await releasePushEndpoint(json, AbortSignal.timeout(RELEASE_TIMEOUT_MS), null).catch(() => {});
        return "cancelled";
      }
      throw e;
    }
    if (gone()) {
      // The CP accepted it after the sign-out released this browser: take it off again.
      await takeBack(json, sub, added.binding, before);
      return "cancelled";
    }
    storeDeviceId(added.id);
    // Not waited for: a record that is slow to write must not hold the switch.
    void restorePushOwner();
    return "ok";
  } catch (e) {
    // Ended inside the turn, so the next tab does not register a subscription that is about to go.
    if (gone()) {
      if (created) await created.unsubscribe().catch(() => {});
      return "cancelled";
    }
    throw e;
  }
}

/** The CP's key now; `cached` when the read fails or does not answer in time (a hung request must not hold the switch). */
async function readKey(cached: string): Promise<string | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      probePushKey(),
      new Promise<string>((res) => (timer = setTimeout(() => res(cached), KEY_READ_TIMEOUT_MS))),
    ]);
  } catch {
    return cached;
  } finally {
    clearTimeout(timer);
  }
}

/** Ends a subscription on both sides at once; neither half waits for the other. */
async function takeBack(json: PushSubscriptionJSON, sub: PushSubscription, release: ReleaseBinding | null, was: string | null): Promise<void> {
  await Promise.allSettled([releasePushEndpoint(json, AbortSignal.timeout(RELEASE_TIMEOUT_MS), release), sub.unsubscribe()]);
  forgetDeviceId(was);
}

/**
 * Drops this browser's own subscription after its CP row is already gone (the device list's
 * "remove" on this very device): nothing more to tell the CP.
 */
export async function dropLocalSubscription(endpoint: string): Promise<void> {
  const sub = await currentSubscription();
  // Another subscription may have replaced the one whose row was removed while the CP was
  // answering; that one is a different device registration and stays. The endpoint is the one the
  // screen showed for this device (no hashing here: nothing after the CP's answer may wait).
  if (!sub || !endpoint || sub.endpoint !== endpoint) return;
  // Unconditional: the subscription ends here, so any binding stored for it is dead.
  forgetDeviceId(releaseEntry());
  await sub?.unsubscribe().catch(() => {});
}

/** Removes this browser's subscription from the CP and the push service. */
export async function disablePush(): Promise<void> {
  await oneTabAtATime(async () => {
    const sub = await currentSubscription();
    if (!sub) return;
    const entry = releaseEntry();
    // Server first: if it fails the browser keeps the subscription and the UI still shows the device.
    const id = thisDeviceId();
    if (id) await removePushDevice(id, AbortSignal.timeout(RELEASE_TIMEOUT_MS));
    else await releasePushEndpoint(sub.toJSON(), AbortSignal.timeout(RELEASE_TIMEOUT_MS), snapshotReleaseBinding());
    forgetDeviceId(entry);
    await sub.unsubscribe().catch(() => {});
  });
}

/**
 * Sign-out: the CP stops pushing to this browser before the session ends. The whole call is bounded
 * (a slow network or a push service that never answers must not hold the sign-out); whatever is
 * still pending at the deadline is left to finish on its own, and the CP prunes on the next 410.
 */
export async function releasePushForSignOut(timeoutMs = 2500): Promise<void> {
  epoch++;
  // Fixed before the subscription is read: a registration another tab makes while this waits is not
  // the one this sign-out is about.
  const binding = snapshotReleaseBinding();
  blockedUntil = Date.now() + timeoutMs + SIGN_OUT_BLOCK_EXTRA_MS;
  const ctl = new AbortController();
  // Started first and next to the release: a push that is already on its way arrives whether or not
  // the release succeeds.
  const owner = recordPushSignedOut(timeoutMs + SIGN_OUT_BLOCK_EXTRA_MS);
  const release = (async () => {
    // Enables already running take back what they made; waiting for them also keeps the page here
    // until they have (the deadline below still bounds all of it).
    const pending = Promise.allSettled([...running]);
    // One retry for a read that failed: reading nothing must not be taken for "no subscription".
    const sub = (await readSubscription().catch(() => readSubscription().catch(() => undefined))) ?? null;
    if (!sub) return void (await pending);
    // The subscription read is not the one this sign-out was decided for (another tab replaced it
    // meanwhile): it is that tab's registration, not ours to release or end.
    if (binding && binding.endpoint !== sub.toJSON().endpoint) return void (await pending);
    // Both start now, side by side: a CP call that outlasts the deadline must not postpone ending
    // the browser's own subscription until after the page has navigated away.
    const json = sub.toJSON();
    await Promise.allSettled([releasePushEndpoint(json, ctl.signal, binding), sub.unsubscribe(), pending]);
  })();
  const work = Promise.all([release, owner]);
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<void>((res) => {
    timer = setTimeout(() => {
      ctl.abort();
      res();
    }, timeoutMs);
  });
  try {
    await Promise.race([work, deadline]);
  } finally {
    clearTimeout(timer);
  }
}
