import { useEffect, useState, useSyncExternalStore } from "react";
import type { ReactNode } from "react";
import type { ConfirmOptions } from "../../ui/ConfirmProvider.tsx";
import { useTenantStore } from "../../core/store/tenant.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";

/** For a dialog that holds a text of the member's: true once another user or tenant came, and
 *  `onLeft` is called then. The dialog draws nothing from that render on, since its host closes it
 *  only after. The scope counts from the moment the member is known: until then it changes under
 *  the same person. */
export function useLeft(onLeft: () => void): boolean {
  const known = useTenantStore((s) => s.resolved);
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  const [mine, setMine] = useState(known ? rev : null);
  if (mine === null && known) setMine(rev);
  const left = mine !== null && mine !== rev;
  useEffect(() => {
    if (left) onLeft();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [left]);
  return left;
}

/** The same test for an action already running, which cannot wait for a render: made when the
 *  action begins and asked after each await, it answers true once another user or tenant came. */
export function watchLeft(): () => boolean {
  let mine = useTenantStore.getState().resolved ? getFoldScopeRev() : null;
  if (mine === null) {
    // Taken while the store is being set, before any render: read at the next ask instead, a
    // change in between would pass for the member's own scope.
    const stop = useTenantStore.subscribe((s) => {
      if (!s.resolved) return;
      mine = getFoldScopeRev();
      stop();
    });
  }
  return () => mine !== null && mine !== getFoldScopeRev();
}

/** For a menu or dialog whose subject is held by its host: draws `children` until another user or
 *  tenant came, and `onLeft` drops the subject there. Mount it when the menu or dialog opens. */
export function UntilLeft({ onLeft, children }: { onLeft: () => void; children: ReactNode }): ReactNode {
  return useLeft(onLeft) ? null : children;
}

/** A confirmation that is taken back on a change of user or tenant: it closes, and the answer is
 *  no, also when the change came after the member had said yes. */
export async function askUntilLeft(
  ask: (opts: ConfirmOptions) => Promise<boolean>,
  opts: Omit<ConfirmOptions, "signal">,
): Promise<boolean> {
  const gone = watchLeft();
  const abort = new AbortController();
  const stop = subscribeFoldScope(() => {
    if (gone()) abort.abort();
  });
  try {
    return (await ask({ ...opts, signal: abort.signal })) && !gone();
  } finally {
    stop();
  }
}
