// What this browser keeps of the signed-in member (every `af` key of both Storages, the drafts in
// IndexedDB and a share still waiting in CacheStorage; the lists are in keptStorageKeys.ts), and
// the one way it goes at a logout, in every tab.
//
// Clearing once is not enough: a tab in the middle of a task still reads what was stored before the
// logout and writes the member's text back, and an idle one does the same at the next keystroke.
// A Web Lock does not close that (measured in Chromium: the holder granted after a locked removal
// still read the old value, 7 of 200), and plain HTTP has none. So every logout starts a new
// generation (lib/generation.ts), which is part of the stored name of everything shared between
// tabs. A page reads, writes and removes only under the generation it started with, whatever it has
// or has not heard; what is of an older one is never read again and is removed by
//  - the logout itself, and every open tab that hears of it, which also stops writing and covers
//    its screen until it is reloaded,
//  - every later start, for what a tab wrote and then closed before it heard.
// Nothing waits on another tab.
import { clearAllAttachDrafts, pruneAttachDrafts, sealAttachDrafts, setDraftGeneration } from "./attachDraft.ts";
import { isScopedFold } from "./foldStore.ts";
import { compareGeneration, generationName, newestGeneration, splitGeneration } from "./generation.ts";
import {
  DEVICE_SETTINGS, isKeptOnLogout, MEMBER_CACHES, SETTINGS_RECORD_KEY, SHARE_GENERATION_HEADER, SHARE_GENERATION_PATH,
  SIGNED_OUT_KEY, SIGNED_OUT_PREFIX,
} from "./keptStorageKeys.ts";

const isMemberKey = (k: string): boolean => k.startsWith("af") && !isScopedFold(k) && !isKeptOnLogout(k);

const IDB_WAIT_MS = 2000;
const CHANNEL = "af.signed-out";
const KEY_EVENTS = ["keydown", "keypress", "keyup"] as const;

type Name = "localStorage" | "sessionStorage";

interface Native {
  get: Storage["getItem"];
  set: Storage["setItem"];
  remove: Storage["removeItem"];
  key: Storage["key"];
  eventKey?: PropertyDescriptor;
}
let native: Native | null = null;
/** The generation this page started in; its stored names carry it. */
let generation = "";
let sealed = false;
/** The logout this page knows of: its own start's, or the last one it heard. */
let known = "";
let channel: BroadcastChannel | null = null;
let signedOutHere = false;
const listeners = new Set<() => void>();

const isShared = (store: Storage | null): boolean => store !== globalThis.sessionStorage;

/** The logical name of a stored one as this page sees it; "" for another generation's. */
function seen(name: string): string {
  const { key, mark } = splitGeneration(name);
  if (!isMemberKey(key)) return name;
  return mark === generation ? key : "";
}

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

const marks = (): string[] => {
  const found: string[] = [];
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k?.startsWith(SIGNED_OUT_PREFIX)) found.push(k.slice(SIGNED_OUT_PREFIX.length));
    }
  } catch {
    /* no storage */
  }
  return found;
};
const latestMark = (): string => newestGeneration(marks());

/** False when the store refuses it. Older marks go only once this one is there. */
function publish(mark: string): boolean {
  if (!put("localStorage", SIGNED_OUT_PREFIX + mark, "1")) return false;
  for (const m of marks()) {
    if (compareGeneration(m, mark) < 0) localStorage.removeItem(SIGNED_OUT_PREFIX + m);
  }
  return true;
}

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

/** Removes the member's keys of the generations older than `before`, by their stored names; never
 *  a newer one's, which a tab may have written while this one was busy. The device's settings move
 *  on to `before`, and so does what `carry` names (never at a logout). sessionStorage has no
 *  generations: it is one tab's. */
function sweep(name: Name, before: string, carry: (key: string) => boolean = () => false): void {
  try {
    const store = globalThis[name];
    const key = native?.key ?? store.key;
    const read = native?.get ?? store.getItem;
    const write = native?.set ?? store.setItem;
    const remove = native?.remove ?? store.removeItem;
    const shared = name === "localStorage";
    const old: string[] = [];
    for (let i = 0; i < store.length; i++) {
      const k = key.call(store, i);
      if (!k) continue;
      const of = splitGeneration(k);
      if (isMemberKey(of.key) && (!shared || compareGeneration(of.mark, before) < 0)) old.push(k);
    }
    for (const k of old) {
      const { key: logical } = splitGeneration(k);
      const value =
        logical === SETTINGS_RECORD_KEY
          ? deviceSettings(read.call(store, k))
          : carry(logical) ? (read.call(store, k) ?? "") : "";
      remove.call(store, k);
      const next = generationName(logical, shared ? before : "");
      try {
        if (value && read.call(store, next) === null) write.call(store, next, value);
      } catch {
        /* no room: this device's look is lost, nothing else */
      }
    }
  } catch {
    /* private mode / no storage: best effort */
  }
}

/** Tells the service worker the generation (it cannot read localStorage) and removes the shares
 *  handed over in older ones. */
async function sweepShares(mark: string): Promise<void> {
  if (typeof globalThis.caches === "undefined") return;
  const pointers = `${location.origin}${SHARE_GENERATION_PATH}`;
  for (const name of MEMBER_CACHES) {
    const cache = await globalThis.caches.open(name);
    await cache.put(pointers + mark, new Response(""));
    for (const req of await cache.keys()) {
      const of = req.url.startsWith(pointers)
        ? req.url.slice(pointers.length)
        : ((await cache.match(req))?.headers.get(SHARE_GENERATION_HEADER) ?? "");
      if (compareGeneration(of, mark) < 0) await cache.delete(req);
    }
  }
}

/** The database and the cache. Never longer than IDB_WAIT_MS: a logout must not hang on another
 *  tab's transaction; what is left is of an ended generation and goes at a later start. */
function sweepDrafts(before: string): Promise<void> {
  return Promise.race([
    Promise.allSettled([clearAllAttachDrafts(before), sweepShares(before)]).then(() => {}),
    new Promise<void>((done) => setTimeout(done, IDB_WAIT_MS)),
  ]);
}

/** What is of the member and older than the logout `mark`: the Storages before it returns. */
function clearBefore(mark: string, carry?: (key: string) => boolean): Promise<void> {
  sweep("localStorage", mark, carry);
  sweep("sessionStorage", mark, carry);
  return sweepDrafts(mark);
}

/** On the prototypes, so that no reader or writer, present or later, can be left out (a test keeps
 *  the other ways in, property access and enumeration, out of the source). */
function patch(): void {
  if (native || typeof Storage === "undefined") return;
  const { getItem: read, setItem: set, removeItem: remove, key } = Storage.prototype;
  const eventKey = typeof StorageEvent === "undefined" ? undefined : Object.getOwnPropertyDescriptor(StorageEvent.prototype, "key");
  native = { get: read, set, remove, key, eventKey };
  const stored = (store: Storage, k: string) => (isShared(store) && isMemberKey(k) ? generationName(k, generation) : k);
  Storage.prototype.getItem = function (this: Storage, k: string) {
    return read.call(this, stored(this, String(k)));
  };
  Storage.prototype.setItem = function (this: Storage, k: string, value: string) {
    const name = String(k);
    if (sealed && isMemberKey(name)) return;
    set.call(this, stored(this, name), value);
  };
  Storage.prototype.removeItem = function (this: Storage, k: string) {
    const name = String(k);
    if (sealed && isMemberKey(name)) return;
    remove.call(this, stored(this, name));
  };
  Storage.prototype.key = function (this: Storage, i: number) {
    const name = key.call(this, i);
    return name === null || !isShared(this) ? name : seen(name);
  };
  if (eventKey?.get) {
    Object.defineProperty(StorageEvent.prototype, "key", {
      ...eventKey,
      get(this: StorageEvent) {
        const name = eventKey.get!.call(this) as string | null;
        return name === null || !isShared(this.storageArea) ? name : seen(name);
      },
    });
  }
}

/** From here on this page stores nothing of a member: what it still holds in memory is of an ended
 *  sign-in. A reload is what lifts it. */
function seal(): void {
  sealed = true;
  sealAttachDrafts(true);
  patch();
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

// The screen behind the cover stays mounted with its shortcuts. Registered before anything else
// (memberStoreBoot.ts), so it is first; the cover's button still gets its default action.
function holdKeys(e: Event): void {
  if (signedOutHere) e.stopImmediatePropagation();
}

/** The logout of this tab, and any other end of a member's stay: reload afterwards, it stores no
 *  more. The Storages are cleared before it returns. */
export function endMemberStore(carry?: (key: string) => boolean): Promise<void> {
  // Larger than the last one also when the device's clock has gone back.
  const last = parseInt(latestMark(), 10) || 0;
  known = `${Math.max(Date.now(), last + 1)}.${Math.random().toString(36).slice(2)}`;
  seal();
  const marked = publish(known);
  const cleared = clearBefore(known, carry);
  // Or the next start of this tab takes what was carried for an ended sign-in's.
  if (carry) put("sessionStorage", SIGNED_OUT_KEY, known);
  // A full store refuses the mark; clearing has just made room.
  if (!marked) publish(known);
  // Reaches the other tabs also when no mark can be stored at all.
  channel?.postMessage(known);
  return cleared;
}

/** True for a page whose sign-in has ended: a logout since it started, heard or not. It must not
 *  judge or clear what is stored now. */
export const isStoreStale = (): boolean => sealed || latestMark() !== generation;

/** Another member is signed in than the one this page was opened for: as a logout, here too. */
export function leaveStore(carry?: (key: string) => boolean): Promise<void> {
  const cleared = endMemberStore(carry);
  showSignedOut();
  return cleared;
}

/** A logout this page did not make. One that is not newer than what it knows changes nothing. */
function signedOut(mark: string): void {
  if (compareGeneration(mark, known) <= 0) return;
  known = mark;
  seal();
  void clearBefore(mark);
  showSignedOut();
}

function onStorage(e: StorageEvent): void {
  if (e.key?.startsWith(SIGNED_OUT_PREFIX) && e.newValue !== null) signedOut(e.key.slice(SIGNED_OUT_PREFIX.length));
}

// A page back from the back/forward cache was sent no events while it was there.
function onPageShow(e: PageTransitionEvent): void {
  if (!e.persisted) return;
  signedOut(latestMark());
  // This page made the logout itself and "back" has returned to it.
  if (sealed) showSignedOut();
}

/** Run before anything reads a store (see memberStoreBoot.ts). */
export function startMemberStore(): void {
  const mark = latestMark();
  known = generation = mark;
  patch();
  setDraftGeneration(mark);
  // A tab that was discarded or asleep keeps its sessionStorage across somebody else's logout.
  if (get("sessionStorage", SIGNED_OUT_KEY) !== mark) {
    sweep("sessionStorage", mark);
    put("sessionStorage", SIGNED_OUT_KEY, mark);
  }
  if (mark) {
    sweep("localStorage", mark);
    void pruneAttachDrafts();
    void sweepShares(mark).catch(() => {});
  }
  if (typeof window !== "undefined") {
    window.addEventListener("storage", onStorage);
    window.addEventListener("pageshow", onPageShow);
    for (const type of KEY_EVENTS) window.addEventListener(type, holdKeys, true);
  }
  if (typeof BroadcastChannel !== "undefined") {
    channel = new BroadcastChannel(CHANNEL);
    channel.onmessage = (e: MessageEvent) => {
      if (typeof e.data === "string") signedOut(e.data);
    };
  }
}

/** Tests only: a new page. */
export function resetMemberStore(): void {
  if (native) {
    Storage.prototype.getItem = native.get;
    Storage.prototype.setItem = native.set;
    Storage.prototype.removeItem = native.remove;
    Storage.prototype.key = native.key;
    if (native.eventKey) Object.defineProperty(StorageEvent.prototype, "key", native.eventKey);
    native = null;
  }
  sealed = false;
  sealAttachDrafts(false);
  setDraftGeneration("");
  generation = known = "";
  signedOutHere = false;
  channel?.close();
  channel = null;
  if (typeof window !== "undefined") {
    window.removeEventListener("storage", onStorage);
    window.removeEventListener("pageshow", onPageShow);
    for (const type of KEY_EVENTS) window.removeEventListener(type, holdKeys, true);
  }
}
