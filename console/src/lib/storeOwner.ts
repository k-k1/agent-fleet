// Whose the browser's stored texts are. A sign-in can expire and another member's take its place
// with no logout between them, so the store as a whole carries its owner (`af.store-owner`, the
// server's identity key), and a different member finds it cleared.
//
// The owner is written only into a store with nothing of anybody else in it: after a clearing, that
// is by the next page load, so a crash in between leads to another look, never to old texts under
// the new name.
import { hasAttachDrafts } from "./attachDraft.ts";
import { isScopedFold } from "./foldStore.ts";
import {
  DEVICE_SETTINGS, isKeptOnLogout, MEMBER_CACHES, SETTINGS_RECORD_KEY, SHARE_GENERATION_PATH,
  STORE_OWNED_KEY, STORE_OWNER_KEY,
} from "./keptStorageKeys.ts";
import { isStoreStale, leaveStore } from "./memberStore.ts";

export interface SignedIn {
  resolved_user?: unknown;
}

// TEXT FROM BEFORE STORES HAD OWNERS. Nothing stored says whose it is (the owner of the settings
// record is whoever read the settings last, not who typed), so it all goes, once, in a browser that
// has never recorded an owner. These keys are no text of anybody and stay: how the screen is laid
// out. (How it looks stays by the clearing's own rule, DEVICE_SETTINGS.)
const LAYOUT_KEYS = [
  "af.layout2.", "af.popout.", "af-section-", "af-start-section", "af-active-expanded", "af-active-groups-folded", "af-active-groups-opened", "af-files-view",
  "af.memrail-folded", "af.memo-collapsed",
];
const isLayout = (key: string): boolean => LAYOUT_KEYS.some((k) => key.startsWith(k));

/** What a clearing leaves of the settings record is the device's, not a member's. */
function isDeviceOnly(raw: string | null): boolean {
  try {
    return Object.keys(JSON.parse(raw || "{}")).every((k) => (DEVICE_SETTINGS as readonly string[]).includes(k));
  } catch {
    return false;
  }
}

async function holdsMemberText(): Promise<boolean> {
  const stored = [localStorage, sessionStorage].some((store) => {
    for (let i = 0; i < store.length; i++) {
      const k = store.key(i);
      if (!k?.startsWith("af") || isScopedFold(k) || isKeptOnLogout(k) || isLayout(k)) continue;
      if (k !== SETTINGS_RECORD_KEY || !isDeviceOnly(store.getItem(k))) return true;
    }
    return false;
  });
  if (stored || (await hasAttachDrafts())) return true;
  if (typeof globalThis.caches === "undefined") return false;
  try {
    for (const name of MEMBER_CACHES) {
      const entries = await (await globalThis.caches.open(name)).keys();
      if (entries.some((r) => !r.url.includes(SHARE_GENERATION_PATH))) return true;
    }
  } catch {
    /* no cache storage */
  }
  return false;
}

/** True when this page may go on with the store as it is. False: it has been cleared; reload, this
 *  page stores nothing more. Without an identity nothing is judged. */
export async function claimStore(who: SignedIn): Promise<boolean> {
  const member = typeof who.resolved_user === "string" ? who.resolved_user : "";
  if (!member) return true;
  // An answer a page from before a logout is still waiting for says nothing about the store now.
  if (isStoreStale()) return false;
  try {
    const owner = localStorage.getItem(STORE_OWNER_KEY);
    if (owner === member) return true;
    const ownerless = !owner && localStorage.getItem(STORE_OWNED_KEY) === null && (await holdsMemberText());
    if (isStoreStale()) return false;
    if (owner || ownerless) {
      await leaveStore(ownerless ? isLayout : undefined);
      localStorage.setItem(STORE_OWNED_KEY, "1");
      return false;
    }
    try {
      localStorage.setItem(STORE_OWNER_KEY, member);
      localStorage.setItem(STORE_OWNED_KEY, "1");
    } catch {
      // Unrecorded (a full store): the next start must not take what is here for anybody's.
      localStorage.removeItem(STORE_OWNED_KEY);
    }
    return true;
  } catch {
    return true; // no storage at all: there is nothing to keep apart
  }
}
