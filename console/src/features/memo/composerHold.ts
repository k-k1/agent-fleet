// The holds the memo composer has on its unsent attachments (#5013). The files are in the
// workspace already, but no memo names them, so a sweep asked for by another tab or device
// would take them for orphans. The upload stores each one held; this hook renews the holds
// while a person comes back to the draft and releases them when the draft lets go. A renewal
// also tells which files are gone: the draft of a tenant that is not on screen is not renewed,
// so its hold can expire and a sweep take the file.
import { useCallback, useEffect, useRef } from "react";
import { memoImageHold } from "./api.ts";
import type { MemoAttachment } from "../../types/memo.ts";

/** The least time from a renewal that succeeded to the next; the hold itself lasts days. */
export const HOLD_RENEW_MS = 60 * 60_000;
/** The least time between two tries, while none has succeeded. */
export const HOLD_RETRY_MS = 60_000;

// Each image's hold is in the workspace of the tenant it was uploaded to, and the composer
// keeps every tenant's image draft while the person is on another one, so `images` below is all
// of them: passing only the ones on screen would release the rest on a switch. A lost release is
// only hygiene: the hold expires on its own.
const release = (held: Map<string, string>, names: string[]): void => {
  const byTenant = new Map<string, string[]>();
  for (const n of names) {
    const owner = held.get(n);
    if (owner === undefined) continue;
    held.delete(n);
    byTenant.set(owner, [...(byTenant.get(owner) ?? []), n]);
  }
  for (const [owner, list] of byTenant) void memoImageHold(list, owner, true).catch(() => {});
};

// Renews `names` in the workspace of `tenant` and passes on what it has no file for, which is
// true of that workspace whatever is on screen by then. False: ask again, which includes an
// answer whose body was lost on the way. 204 says nothing is missing, and so does an Agent from
// before the answer existed.
async function ask(
  names: string[],
  tenant: string,
  onMissing: { readonly current: (names: string[], tenant: string) => void },
): Promise<boolean> {
  try {
    const r = await memoImageHold(names, tenant);
    if (r.status !== 200) return r.ok;
    const body: { missing?: unknown; partial?: boolean } | null = await r.json();
    const missing = body?.missing;
    if (!Array.isArray(missing)) return false;
    onMissing.current(names.filter((n) => missing.includes(n)), tenant);
    return !body?.partial;
  } catch {
    return false;
  }
}

/** useComposerHold keeps the draft's images held: an image that leaves `images` (removed, or
 *  taken by the memo just added) is released, and all of them are when the composer unmounts or
 *  the page closes. The list must lose its images only once the memo exists.
 *
 *  Returns adopt(name, tenant), to be called with each held upload before it joins `images`. It
 *  answers false, and releases the image, when the composer is gone.
 *
 *  `onMissing(names, tenant)` is told the images the workspace of `tenant` answered it has no
 *  file for. It can be told of the same one again.
 *
 *  A composer that is only folded away still has its draft and shows the images when it opens
 *  again, so it keeps its holds. */
export function useComposerHold(
  images: MemoAttachment[],
  text: string,
  tenant: string,
  workspaceRunning: boolean,
  onMissing: (names: string[], tenant: string) => void,
): (name: string, owner: string) => boolean {
  const held = useRef(new Map<string, string>());
  // Read when an answer arrives: a new callback must not restart the renewal throttle.
  const missingRef = useRef(onMissing);
  missingRef.current = onMissing;
  // The names the last effect saw in `images`. Only one of them can have left the list: an
  // adopted image may still be waiting to be drawn when the effect of an older list runs.
  const drawn = useRef<string[]>([]);
  const mounted = useRef(false);
  const renewedAt = useRef(0);
  const triedAt = useRef(0);

  useEffect(() => {
    const now = images.map((a) => a.name);
    release(held.current, drawn.current.filter((n) => !now.includes(n)));
    drawn.current = now;
  }, [images]);

  // Renewed when the person is at the tab, never on a timer: the Control Plane counts a POST as
  // activity, so an unattended tab would keep its workspace from stopping when idle.
  const renew = useCallback(() => {
    // An owner of "" was uploaded without naming a tenant: any workspace may be the one with it.
    const names = [...held.current].filter(([, owner]) => !owner || owner === tenant).map(([n]) => n);
    const at = Date.now();
    if (!names.length || !workspaceRunning || document.hidden) return;
    if (at - renewedAt.current < HOLD_RENEW_MS || at - triedAt.current < HOLD_RETRY_MS) return;
    triedAt.current = at;
    void ask(names, tenant, missingRef).then((done) => {
      // Only for the scope it was asked in: the next one starts from nothing.
      if (done && triedAt.current === at) renewedAt.current = at;
    });
  }, [tenant, workspaceRunning]);
  // An upload of unknown owner is asked about as it arrives, since the tenant on screen can have
  // changed while it ran. Alone: the other images keep their renewal times. A ref, for adopt is
  // stable.
  const arrived = useRef((_name: string) => {});
  arrived.current = (name) => {
    if (!tenant) return; // the upload has just landed in the only workspace a request can reach
    // Left to the next renewal when it cannot be asked now, or the answer is not complete.
    const again = () => {
      renewedAt.current = 0;
    };
    if (!workspaceRunning || document.hidden) again();
    else void ask([name], tenant, missingRef).then((done) => done || again());
  };
  useEffect(() => {
    renewedAt.current = 0;
    triedAt.current = 0;
    renew();
    document.addEventListener("visibilitychange", renew);
    window.addEventListener("focus", renew);
    return () => {
      document.removeEventListener("visibilitychange", renew);
      window.removeEventListener("focus", renew);
    };
  }, [renew]);
  // Writing in a tab that never loses focus is being there too.
  useEffect(renew, [text, renew]);

  useEffect(() => {
    mounted.current = true;
    const letGo = () => {
      mounted.current = false; // an upload still on its way is released when it arrives
      release(held.current, [...held.current.keys()]);
    };
    // A page kept for the back button comes back with its draft, so it keeps its holds.
    const pagehide = (e: PageTransitionEvent) => {
      if (!e.persisted) letGo();
    };
    window.addEventListener("pagehide", pagehide);
    return () => {
      window.removeEventListener("pagehide", pagehide);
      letGo();
    };
  }, []);

  return useCallback((name, owner) => {
    held.current.set(name, owner);
    if (!mounted.current) release(held.current, [name]);
    else if (!owner) arrived.current(name);
    return mounted.current;
  }, []);
}
