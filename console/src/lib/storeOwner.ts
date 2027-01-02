// Whose the browser's stored texts are. A sign-in can expire and another member's take its place
// with no logout between them, so the store as a whole carries its owner (`af.store-owner`, the
// server's identity key), and a different member finds it cleared.
//
// The owner is written only into a store with nothing of anybody else in it: after a clearing, that
// is by the next page load, so a crash in between leads to another look, never to old texts under
// the new name.
import { isScopedFold } from "./foldStore.ts";
import { isKeptOnLogout, SETTINGS_OWNER_KEY, STORE_OWNED_KEY, STORE_OWNER_KEY } from "./keptStorageKeys.ts";
import { leaveStore } from "./memberStore.ts";

export interface SignedIn {
  resolved_user?: unknown;
  email?: string;
  user?: string;
  auth_mode?: string;
}

/** Text from before stores had owners is kept only if the settings copy, which did record one as
 *  "tenant|name", names this member. */
function namedBySettings(who: SignedIn): boolean {
  const name = who.email || who.user || (who.auth_mode === "dev" ? String(who.resolved_user) : "");
  const owner = localStorage.getItem(SETTINGS_OWNER_KEY) ?? "";
  return !!name && owner.slice(owner.indexOf("|") + 1) === name;
}

function holdsMemberText(): boolean {
  return [localStorage, sessionStorage].some((store) => {
    for (let i = 0; i < store.length; i++) {
      const k = store.key(i);
      if (k?.startsWith("af") && !isScopedFold(k) && !isKeptOnLogout(k)) return true;
    }
    return false;
  });
}

/** True when this page may go on with the store as it is. False: it was another member's and has
 *  been cleared; reload, this page stores nothing more. Without an identity nothing is judged. */
export async function claimStore(who: SignedIn): Promise<boolean> {
  const member = typeof who.resolved_user === "string" ? who.resolved_user : "";
  if (!member) return true;
  try {
    const owner = localStorage.getItem(STORE_OWNER_KEY);
    if (owner === member) return true;
    // `owned` once this browser has had owners: nothing ownerless of an earlier member can be left.
    const owned = localStorage.getItem(STORE_OWNED_KEY) !== null;
    if (!owner && (owned || namedBySettings(who) || !holdsMemberText())) {
      localStorage.setItem(STORE_OWNER_KEY, member);
      localStorage.setItem(STORE_OWNED_KEY, "1");
      return true;
    }
    await leaveStore();
    localStorage.setItem(STORE_OWNED_KEY, "1");
    return false;
  } catch {
    return true; // a store that refuses writes has nothing new to keep apart
  }
}
