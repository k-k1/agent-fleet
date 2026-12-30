import { useCallback, useEffect, useRef, useState } from "react";
import { useReposStore } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { sharedFolders, type SharingCheck } from "./shared.ts";

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;

/** The shared base working copies, and whether that is known: both lists are read again on mount,
 *  since a clone made and shared elsewhere is in neither of the ones held here. */
export function useSharing(): { shared: Set<string>; sharing: SharingCheck; checkSharing: () => void } {
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const [sharing, setSharing] = useState<SharingCheck>("checking");
  const live = useRef(true);

  const check = useCallback(async () => {
    setSharing("checking");
    let timer = 0;
    const late = new Promise<boolean>((done) => {
      timer = window.setTimeout(() => done(false), SHARING_TIMEOUT_MS);
    });
    const both = Promise.all([useReposStore.getState().refresh(), useMySharesStore.getState().refresh()]).then(
      // The repositories' refresh answers false when a later one replaced it, so its state is read.
      ([, read]) => read && useReposStore.getState().loadState === "ok",
      () => false,
    );
    const known = await Promise.race([both, late]);
    window.clearTimeout(timer);
    if (live.current) setSharing(known ? "known" : "failed");
  }, []);
  const checkSharing = useCallback(() => void check(), [check]);

  useEffect(() => {
    live.current = true;
    checkSharing();
    return () => {
      live.current = false;
    };
  }, [checkSharing]);

  return { shared: sharedFolders(repos, shares), sharing, checkSharing };
}
