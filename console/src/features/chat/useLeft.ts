import { useEffect, useState, useSyncExternalStore } from "react";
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
