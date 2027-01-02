// What this browser keeps of the signed-in member (every `af` key of both Storages, the drafts in
// IndexedDB and a share still waiting in CacheStorage; the lists are in keptStorageKeys.ts), and
// the one way it goes at a logout, in every tab.
//
// Clearing once is not enough: a tab in the middle of a task still reads what was stored before the
// logout and writes the member's text back, and an idle one does the same at the next keystroke.
// A Web Lock does not close that (measured in Chromium: the holder granted after a locked removal
// still read the old value, 7 of 200), and plain HTTP has none. So a logout leaves a mark, and
//  - every open tab that hears of it neither writes nor removes a member's key again, takes back
//    what it wrote itself, and covers its screen until it is reloaded,
//  - the next start clears once more, for a tab that was closed before it heard,
//  - the drafts database is read by the mark: a record from before it is never shown.
// A tab that hears late never clears the shared stores: its view of them is old, and they may hold
// the next sign-in's by then. Nothing waits on another tab.
import { clearAllAttachDrafts, pruneAttachDrafts, sealAttachDrafts, setDraftGeneration } from "./attachDraft.ts";
import { isScopedFold } from "./foldStore.ts";
import {
  DEVICE_SETTINGS, isKeptOnLogout, MEMBER_CACHES, SETTINGS_RECORD_KEY, SIGNED_OUT_KEY, SIGNED_OUT_SWEPT_KEY,
} from "./keptStorageKeys.ts";

const isMemberKey = (k: string): boolean => k.startsWith("af") && !isScopedFold(k) && !isKeptOnLogout(k);

const IDB_WAIT_MS = 2000;
// Long enough for the writes of other tabs that are already on their way to reach this one.
const OWN_RESIDUE_DELAY_MS = 200;
const CHANNEL = "af.signed-out";

type Name = "localStorage" | "sessionStorage";

let patched: { set: Storage["setItem"]; remove: Storage["removeItem"] } | null = null;
let sealed = false;
/** The logout this page knows of: its own start's, or the last one it heard. */
let known = "";
/** What this page last stored under each member key: all it may take back after a late logout. */
const wrote = new Map<string, string>();
let channel: BroadcastChannel | null = null;
let signedOutHere = false;
const listeners = new Set<() => void>();

const realSet = (store: Storage, k: string, v: string) => (patched?.set ?? store.setItem).call(store, k, v);
const realRemove = (store: Storage, k: string) => (patched?.remove ?? store.removeItem).call(store, k);

const get = (name: Name, key: string): string => {
  try {
    return globalThis[name].getItem(key) ?? "";
  } catch {
    return "";
  }
};
const put = (name: Name, key: string, value: string): boolean => {
  try {
    globalThis[name].setItem(key, value);
    return true;
  } catch {
    return false; // private mode / quota
  }
};

/** The device's part of the settings record, "" when it has none. */
function deviceSettings(raw: string | null): string {
  try {
    const all = JSON.parse(raw || "{}") as Record<string, unknown>;
    const kept = DEVICE_SETTINGS.filter((k) => k in all).map((k) => [k, all[k]]);
    return kept.length ? JSON.stringify(Object.fromEntries(kept)) : "";
  } catch {
    return "";
  }
}

function sweep(name: Name): void {
  try {
    const store = globalThis[name];
    const keys: string[] = [];
    for (let i = 0; i < store.length; i++) {
      const k = store.key(i);
      if (k && isMemberKey(k)) keys.push(k);
    }
    for (const k of keys) {
      const device = k === SETTINGS_RECORD_KEY ? deviceSettings(store.getItem(k)) : "";
      realRemove(store, k);
      try {
        if (device) realSet(store, k, device);
      } catch {
        /* no room: this device's look is lost, nothing else */
      }
    }
  } catch {
    /* private mode / no storage: best effort */
  }
}

/** The database and the cache. Never longer than IDB_WAIT_MS: a logout must not hang on another
 *  tab's transaction; what is left is from before the mark and is never shown. */
function sweepDrafts(): Promise<void> {
  const caches = typeof globalThis.caches === "undefined" ? [] : MEMBER_CACHES.map((c) => globalThis.caches.delete(c));
  return Promise.race([
    Promise.allSettled([clearAllAttachDrafts(), ...caches]).then(() => {}),
    new Promise<void>((done) => setTimeout(done, IDB_WAIT_MS)),
  ]);
}

/** Everything of the member, gone from this tab's and the shared stores; the Storages before it
 *  returns. For a logout, and for any other end of a member's stay. */
export function clearMemberData(): Promise<void> {
  sweep("localStorage");
  sweep("sessionStorage");
  wrote.clear();
  return sweepDrafts();
}

/** On the prototype, so that no writer, present or later, can be left out (a test keeps assignment
 *  and `delete` out of the source). Removal is held as well: a send that succeeds late must not
 *  take away the draft the next sign-in has typed under the same key. */
function patch(): void {
  if (patched || typeof Storage === "undefined") return;
  const { setItem: set, removeItem: remove } = Storage.prototype;
  patched = { set, remove };
  const isLocal = (s: Storage) => s === globalThis.localStorage;
  Storage.prototype.setItem = function (this: Storage, key: string, value: string) {
    const k = String(key);
    const member = isMemberKey(k);
    if (member && sealed) return;
    set.call(this, k, value);
    if (member && isLocal(this)) wrote.set(k, String(value));
  };
  Storage.prototype.removeItem = function (this: Storage, key: string) {
    const k = String(key);
    if (isMemberKey(k) && sealed) return;
    remove.call(this, k);
    if (isLocal(this)) wrote.delete(k);
  };
}

/** From here on this page stores nothing of a member: what it still holds in memory is of an ended
 *  sign-in. A reload is what lifts it. */
function seal(): void {
  sealed = true;
  sealAttachDrafts(true);
  patch();
}

// A key still holding what this page wrote is its own write over the logout's clearing.
function takeBackOwn(): void {
  for (const [k, v] of wrote) {
    try {
      if (localStorage.getItem(k) === v) realRemove(localStorage, k);
    } catch {
      /* best effort */
    }
  }
  wrote.clear();
}

/** True once another tab, or "back" into this one, has found this page's sign-in ended. */
export const isSignedOutElsewhere = (): boolean => signedOutHere;
export function subscribeSignedOutElsewhere(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function showSignedOut(): void {
  if (signedOutHere) return;
  signedOutHere = true;
  for (const fn of listeners) fn();
}

/** The logout of this tab. The Storages are cleared before it returns. */
export function endMemberStore(): Promise<void> {
  // The time is for what cannot be cleared for good, a share the worker is still writing.
  known = `${Date.now()}.${Math.random().toString(36).slice(2)}`;
  seal();
  const marked = put("localStorage", SIGNED_OUT_KEY, known);
  const cleared = clearMemberData();
  // A full store refuses the mark; clearing has just made room.
  if (!marked) put("localStorage", SIGNED_OUT_KEY, known);
  // Reaches the other tabs also when no mark can be stored at all.
  channel?.postMessage(known);
  return cleared;
}

/** A logout this page did not make. */
function signedOut(mark: string): void {
  known = mark;
  seal();
  sweep("sessionStorage");
  setTimeout(takeBackOwn, OWN_RESIDUE_DELAY_MS);
  showSignedOut();
}

function onStorage(e: StorageEvent): void {
  if (e.key === SIGNED_OUT_KEY && e.newValue && e.newValue !== known) signedOut(e.newValue);
}

// A page back from the back/forward cache was sent no events while it was there.
function onPageShow(e: PageTransitionEvent): void {
  const mark = get("localStorage", SIGNED_OUT_KEY);
  // `sealed`: this page made the logout itself and "back" has returned to it.
  if (e.persisted && (mark !== known || sealed)) signedOut(mark);
}

/** Run before anything reads a store (see memberStoreBoot.ts). */
export function startMemberStore(): void {
  const mark = get("localStorage", SIGNED_OUT_KEY);
  known = mark;
  patch();
  setDraftGeneration(mark);
  // A tab that was discarded or asleep keeps its sessionStorage across somebody else's logout.
  if (get("sessionStorage", SIGNED_OUT_KEY) !== mark) {
    sweep("sessionStorage");
    put("sessionStorage", SIGNED_OUT_KEY, mark);
  }
  if (get("localStorage", SIGNED_OUT_SWEPT_KEY) !== mark) {
    sweep("localStorage");
    put("localStorage", SIGNED_OUT_SWEPT_KEY, mark);
  }
  // Every start: drafts from before the mark, whenever they were written.
  if (mark) void pruneAttachDrafts();
  if (typeof window !== "undefined") {
    window.addEventListener("storage", onStorage);
    window.addEventListener("pageshow", onPageShow);
  }
  if (typeof BroadcastChannel !== "undefined") {
    channel = new BroadcastChannel(CHANNEL);
    channel.onmessage = (e: MessageEvent) => {
      if (typeof e.data === "string" && e.data !== known) signedOut(e.data);
    };
  }
}

/** Tests only: a new page. */
export function resetMemberStore(): void {
  if (patched) {
    Storage.prototype.setItem = patched.set;
    Storage.prototype.removeItem = patched.remove;
    patched = null;
  }
  sealed = false;
  sealAttachDrafts(false);
  setDraftGeneration("");
  signedOutHere = false;
  known = "";
  wrote.clear();
  channel?.close();
  channel = null;
  if (typeof window !== "undefined") {
    window.removeEventListener("storage", onStorage);
    window.removeEventListener("pageshow", onPageShow);
  }
}
