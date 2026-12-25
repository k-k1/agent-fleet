// Which account this browser is signed in as, kept where the service worker can read it
// (public/sw.js, ownedByAnother). A push already on its way cannot be called back when the browser
// moves to another member or signs out, so the worker compares the account a push names with this
// record and shows no content when they differ. CacheStorage because a worker cannot read
// localStorage. Best effort: with no record the worker shows every push in full.
const CACHE = "af-push-owner-v1";
// Under the mount, not the origin: two Consoles on one origin have their own workers and accounts.
const recordKey = () => new URL("__afpush__/owner", document.baseURI).toString();

// The last account the CP named; null until it has. "" is somebody with no account here.
let account: string | null = null;
let signedOutUntil = 0;
// One write at a time, so the record ends as the last call left it.
let writes: Promise<void> = Promise.resolve();

function write(id: string): Promise<void> {
  if (typeof caches === "undefined") return Promise.resolve();
  writes = writes.then(async () => {
    try {
      await (await caches.open(CACHE)).put(recordKey(), new Response(id));
    } catch {
      // The old record may name somebody else, which would hide this account's own pushes.
      await caches.delete(CACHE).catch(() => {});
    }
  });
  return writes;
}

/** The CP's answer about who is signed in; "" when that person has no account here. */
export function recordPushOwner(id: string): Promise<void> {
  account = id;
  // An answer that arrives while the page is signing out describes the account that is leaving.
  if (Date.now() < signedOutUntil) return Promise.resolve();
  return write(id);
}

/** Sign-out: nobody is signed in here from now on. Answers of the next `holdMs` do not undo it. */
export function recordPushSignedOut(holdMs: number): Promise<void> {
  signedOutUntil = Date.now() + holdMs;
  return write("");
}

/** Records the known account again: the member turned push on after a sign-out that was called off. */
export function restorePushOwner(): Promise<void> {
  return account === null ? Promise.resolve() : recordPushOwner(account);
}
