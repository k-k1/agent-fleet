import { useCallback, useEffect, useRef, useState } from "react";
import { useReposStore } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { sharedFolders, type SharingCheck } from "./shared.ts";

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;

/** Reads the repositories and says whether the list held here is that new. The answer of a refresh
 *  that a later one overtook is dropped, and until the later one ends the list is still the old
 *  one, so it is asked again. */
async function readRepos(): Promise<boolean> {
  for (let tries = 0; tries < 3; tries++) {
    const ended = await useReposStore.getState().refresh();
    const { loadState } = useReposStore.getState();
    if (ended) return loadState === "ok";
    if (loadState === "unreachable") return false;
  }
  return false;
}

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
    const both = Promise.all([readRepos(), useMySharesStore.getState().refresh()]).then(
      ([repos, read]) => repos && read,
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
