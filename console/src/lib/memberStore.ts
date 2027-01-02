// What this browser keeps of the signed-in member (every `af` key of both Storages, the drafts in
// IndexedDB and a share still waiting in CacheStorage; the lists are in keptStorageKeys.ts), and
// the one way it goes at a logout, in every tab.
//
// Clearing once is not enough: a tab in the middle of a task still reads what was stored before the
// logout and writes the member's text back, and an idle one does the same at the next keystroke.
// A Web Lock does not close that (measured in Chromium: the holder granted after a locked removal
// still read the old value, 7 of 200), and plain HTTP has none. So a logout leaves a mark, and
//  - every open tab that hears of it stops writing for good and clears again,
//  - the next start clears once more, for a tab that was closed before it heard.
// A logged-out page stores again only once it is reloaded, which its sign-in dialog does.
// Nothing waits on another tab.
import { signalAuthExpired } from "../core/auth/authExpired.ts";
import { clearAllAttachDrafts, sealAttachDrafts } from "./attachDraft.ts";
import { isScopedFold } from "./foldStore.ts";
import {
  DEVICE_SETTINGS, isKeptOnLogout, MEMBER_CACHES, SETTINGS_RECORD_KEY, SIGNED_OUT_KEY, SIGNED_OUT_SWEPT_KEY,
} from "./keptStorageKeys.ts";

const isMemberKey = (k: string): boolean => k.startsWith("af") && !isScopedFold(k) && !isKeptOnLogout(k);

const IDB_WAIT_MS = 2000;

let real: Storage["setItem"] | null = null;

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

function sweep(name: "localStorage" | "sessionStorage"): void {
  try {
    const store = globalThis[name];
    const keys: string[] = [];
    for (let i = 0; i < store.length; i++) {
      const k = store.key(i);
      if (k && isMemberKey(k)) keys.push(k);
    }
    for (const k of keys) {
      const device = k === SETTINGS_RECORD_KEY ? deviceSettings(store.getItem(k)) : "";
      // Past the seal: this is what stays.
      if (device) (real ?? store.setItem).call(store, k, device);
      else store.removeItem(k);
    }
  } catch {
    /* private mode / no storage: best effort */
  }
}

/** The database and the cache. Never longer than IDB_WAIT_MS: a logout must not hang on another
 *  tab's transaction, and what is left goes at the next start. */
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
  return sweepDrafts();
}

const get = (name: "localStorage" | "sessionStorage", key: string): string => {
  try {
    return globalThis[name].getItem(key) ?? "";
  } catch {
    return "";
  }
};
const put = (name: "localStorage" | "sessionStorage", key: string, value: string): void => {
  try {
    globalThis[name].setItem(key, value);
  } catch {
    /* as above */
  }
};

let unseal: (() => void) | null = null;
let sealed = false;
/** The logout this page knows of: its own start's, or the last one it heard. */
let known = "";

/** From here on this page stores nothing of a member: what it still holds in memory is of an ended
 *  sign-in. Patched on the prototype so that no writer, present or later, can be left out. A reload
 *  (the sign-in that follows) is what lifts it. */
function seal(): void {
  sealed = true;
  sealAttachDrafts(true);
  if (unseal || typeof Storage === "undefined") return;
  const set = Storage.prototype.setItem;
  real = set;
  Storage.prototype.setItem = function (this: Storage, key: string, value: string) {
    if (!isMemberKey(String(key))) set.call(this, key, value);
  };
  unseal = () => {
    Storage.prototype.setItem = set;
  };
}


/** The logout of this tab. The Storages are cleared before it returns. */
export function endMemberStore(): Promise<void> {
  known = Math.random().toString(36).slice(2);
  put("localStorage", SIGNED_OUT_KEY, known);
  seal();
  return clearMemberData();
}

/** A logout this page did not make. A tab that slept through it and through a later start clears
 *  only its own sessionStorage: what is in the shared stores by then is the next sign-in's. */
function signedOut(mark: string): void {
  known = mark;
  seal();
  sweep("sessionStorage");
  if (get("localStorage", SIGNED_OUT_KEY) === mark && get("localStorage", SIGNED_OUT_SWEPT_KEY) !== mark) {
    sweep("localStorage");
    void sweepDrafts();
  }
  // The sign-in dialog, whose button (or any dismissal) reloads the page.
  signalAuthExpired();
}

function onStorage(e: StorageEvent): void {
  if (e.key === SIGNED_OUT_KEY && e.newValue) signedOut(e.newValue);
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
  // A tab that was discarded or asleep keeps its sessionStorage across somebody else's logout.
  if (get("sessionStorage", SIGNED_OUT_KEY) !== mark) {
    sweep("sessionStorage");
    put("sessionStorage", SIGNED_OUT_KEY, mark);
  }
  if (get("localStorage", SIGNED_OUT_SWEPT_KEY) !== mark) {
    sweep("localStorage");
    // Queued ahead of every later read of the drafts, on the same connection.
    void sweepDrafts();
    put("localStorage", SIGNED_OUT_SWEPT_KEY, mark);
  }
  if (typeof window !== "undefined") {
    window.addEventListener("storage", onStorage);
    window.addEventListener("pageshow", onPageShow);
  }
}

/** Tests only: a new page. */
export function resetMemberStore(): void {
  unseal?.();
  unseal = null;
  real = null;
  sealed = false;
  sealAttachDrafts(false);
  known = "";
  if (typeof window !== "undefined") {
    window.removeEventListener("storage", onStorage);
    window.removeEventListener("pageshow", onPageShow);
  }
}
