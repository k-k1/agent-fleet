// Which account this browser is signed in as, kept where the service worker can read it
// (public/sw.js, ownedByAnother). A push already on its way cannot be called back when the browser
// moves to another member or signs out, so the worker compares the account a push names with this
// record and shows no content when they differ. CacheStorage because a worker cannot read
// localStorage. Best effort: with no record the worker shows every push in full.
const CACHE = "af-push-owner-v1";
// Under the mount, not the origin: two Consoles on one origin have their own workers and accounts.
const recordKey = () => new URL("__afpush__/owner", document.baseURI).toString();

// The last account the CP named; null when it has named none. "" is somebody with no account here.
let account: string | null = null;
// Set by a sign-out in this tab. Not shared: another tab whose /api/tenants answer is in flight
// during the sign-out can still write the leaving account back, and its pushes then show in full,
// until the next sign-in's own answer replaces it.
let signedOutUntil = 0;
// One change at a time, so the record ends as the last call left it.
let changes: Promise<void> = Promise.resolve();

function change(fn: (cache: Cache) => Promise<unknown>): Promise<void> {
  if (typeof caches === "undefined") return Promise.resolve();
  changes = changes.then(async () => {
    try {
      const cache = await caches.open(CACHE);
      try {
        await fn(cache);
      } catch {
        // The old record may name somebody else, which would hide this account's own pushes.
        await cache.delete(recordKey());
      }
    } catch {
      await caches.delete(CACHE).catch(() => {});
    }
  });
  return changes;
}
const write = (id: string) => change((cache) => cache.put(recordKey(), new Response(id)));

/** The CP's answer about who is signed in; "" when that person has no account here. */
export function recordPushOwner(id: string): Promise<void> {
  account = id;
  // An answer that arrives while the page is signing out describes the account that is leaving.
  if (Date.now() < signedOutUntil) return Promise.resolve();
  return write(id);
}

/**
 * The CP answered without naming the account (one from before it did, e.g. during a rolling
 * update). An earlier record may be another account's or a sign-out's, so none is kept.
 */
export function forgetPushOwner(): Promise<void> {
  account = null;
  if (Date.now() < signedOutUntil) return Promise.resolve();
  return change((cache) => cache.delete(recordKey()));
}

/** Sign-out: nobody is signed in here from now on. Answers of the next `holdMs` do not undo it. */
export function recordPushSignedOut(holdMs: number): Promise<void> {
  signedOutUntil = Date.now() + holdMs;
  return write("");
}

/**
 * Records the known account again: the member turned push on after a sign-out in this tab was called
 * off. Only over that sign-out's own record: a tab left open across a sign-in elsewhere still knows
 * the earlier account, and must not put it over the one signed in now.
 */
export function restorePushOwner(): Promise<void> {
  const id = account;
  if (!id || !signedOutUntil) return Promise.resolve();
  return change(async (cache) => {
    const now = await cache.match(recordKey());
    if (now && (await now.text()) === "") await cache.put(recordKey(), new Response(id));
  });
}
