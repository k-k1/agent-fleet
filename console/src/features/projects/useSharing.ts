import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useScopeSwitches } from "../../core/store/tenant.ts";
import { useReposStore, type Repo } from "../repos/store.ts";
import { useMySharesStore, type MyShare } from "../sharing/store.ts";
import { copyShares, sharedFolders, type Copy, type SharingCheck } from "./shared.ts";

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;

/** Which working copy each folder holds now, null when that could not be read. Not the repository
 *  store's refresh: that runs git status in every copy (measured: up to 8 s with 96 of them). */
async function readCopies(): Promise<Copy[] | null> {
  const d = await api("api/repos?view=ids").catch(() => null);
  return !d?.error && Array.isArray(d?.repos) ? d.repos : null;
}

/** What an answer was given for. Another share, or another copy in a base folder, asks again. */
const inputsOf = (repos: Repo[], shares: MyShare[]) =>
  JSON.stringify([[...copyShares(shares)].sort(), repos.filter((r) => !r.worktree).map((r) => [r.name, r.workingCopyId]).sort()]);
const inputsNow = () => inputsOf(useReposStore.getState().repos, useMySharesStore.getState().shares);

/** A copy whose id cannot be read may be the one a share names, when no other copy is. */
function unsettled(copies: Copy[]): boolean {
  const ids = new Set(copies.map((c) => c.workingCopyId));
  return copies.some((c) => !c.workingCopyId) && [...copyShares(useMySharesStore.getState().shares)].some((id) => !ids.has(id));
}

/** The shared base working copies, and whether that is known: both lists are read again on mount,
 *  since a clone made and shared elsewhere is in neither of the ones held here. */
export function useSharing(): { shared: Set<string>; sharing: SharingCheck; checkSharing: () => void } {
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const scope = useScopeSwitches((s) => s.n);
  const [answer, setAnswer] = useState<{ scope: number; sharing: SharingCheck; copies: Copy[]; inputs: string }>({ scope, sharing: "checking", copies: [], inputs: "" });
  // The check whose answer counts; 0 once unmounted.
  const current = useRef(0);
  const asked = useRef(0);

  const check = useCallback(async () => {
    const mine = ++asked.current;
    current.current = mine;
    // An answer for a scope that was left is kept under that scope, and not shown.
    const from = useScopeSwitches.getState().n;
    const counts = () => current.current === mine;
    const say = (sharing: SharingCheck) => setAnswer((a) => ({ ...a, copies: a.scope === from ? a.copies : [], scope: from, sharing }));
    say("checking");
    const timer = window.setTimeout(() => counts() && say("failed"), SHARING_TIMEOUT_MS);
    // The ids after the shares: a copy made again and shared in between would match neither answer.
    // An answer after the timeout still counts: it takes the warning away.
    const sharesRead = await useMySharesStore.getState().refresh().catch(() => false);
    const inputs = inputsNow();
    const copies = sharesRead && counts() ? await readCopies() : null;
    window.clearTimeout(timer);
    if (!counts()) return;
    if (!copies) return say("failed");
    setAnswer({ scope: from, sharing: unsettled(copies) ? "failed" : "known", copies, inputs });
    // What can be picked and launched comes from the store: it reads again only when it is behind.
    const store = useReposStore.getState();
    const held = new Map(store.repos.map((r) => [r.name, r.workingCopyId || ""]));
    if (store.loadState !== "loading" && copies.some((c) => held.get(c.name) !== (c.workingCopyId || ""))) void store.refresh();
  }, []);
  const checkSharing = useCallback(() => void check(), [check]);

  useEffect(() => {
    checkSharing();
    return () => {
      current.current = 0;
    };
  }, [checkSharing, scope]);

  const ours = answer.scope === scope;
  const outdated = ours && answer.sharing === "known" && answer.inputs !== inputsOf(repos, shares);
  useEffect(() => {
    if (outdated) checkSharing();
  }, [outdated, checkSharing]);

  const sharing = !ours || outdated ? "checking" : answer.sharing;
  // Until it is known, the store's list counts too: better one warning too many.
  const copies = [...(sharing === "known" ? [] : repos), ...(ours ? answer.copies : [])];
  return { shared: sharedFolders(copies, shares, repos), sharing, checkSharing };
}
