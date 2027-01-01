import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../../core/api/client.ts";
import { holdScope } from "../../core/store/tenant.ts";
import { useReposStore } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { sharedFolders, type SharingCheck } from "./shared.ts";

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;

type Copies = Parameters<typeof sharedFolders>[0];

/** Which working copy each folder holds now, null when that could not be read. Not the repository
 *  store's refresh: that runs git status in every copy (measured: up to 8 s with 96 of them). */
async function readCopies(): Promise<Copies | null> {
  const held = holdScope();
  const d = await api("api/repos?view=ids").catch(() => null);
  return held() && !d?.error && Array.isArray(d?.repos) ? d.repos : null;
}

/** The shared base working copies, and whether that is known: both lists are read again on mount,
 *  since a clone made and shared elsewhere is in neither of the ones held here. */
export function useSharing(): { shared: Set<string>; sharing: SharingCheck; checkSharing: () => void } {
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const [copies, setCopies] = useState<Copies>([]);
  const [sharing, setSharing] = useState<SharingCheck>("checking");
  // The check whose answer counts; 0 once unmounted.
  const current = useRef(0);
  const asked = useRef(0);

  const checkSharing = useCallback(() => {
    const mine = ++asked.current;
    current.current = mine;
    setSharing("checking");
    const timer = window.setTimeout(() => {
      if (current.current === mine) setSharing("failed");
    }, SHARING_TIMEOUT_MS);
    // An answer after the timeout still counts: it takes the warning away.
    void Promise.all([readCopies(), useMySharesStore.getState().refresh()])
      .catch(() => [null, false] as const)
      .then(([read, sharesRead]) => {
        window.clearTimeout(timer);
        if (current.current !== mine) return;
        if (read) setCopies(read);
        setSharing(read && sharesRead ? "known" : "failed");
      });
  }, []);

  useEffect(() => {
    checkSharing();
    return () => {
      current.current = 0;
    };
  }, [checkSharing]);

  // The store's list too: it can hold a copy made after the check.
  return { shared: sharedFolders([...repos, ...copies], shares), sharing, checkSharing };
}
