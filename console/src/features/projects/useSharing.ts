import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useScopeSwitches } from "../../core/store/tenant.ts";
import { useReposStore, type Repo } from "../repos/store.ts";
import { useMySharesStore, type MyShare } from "../sharing/store.ts";
import { copyShares, sharedFolders, type Copy, type SharingCheck } from "./shared.ts";

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;
/** How many times one check reads the lists while the copies keep changing. */
const MAX_READS = 5;

/** Which working copy each folder holds now, null when that could not be read. Not the repository
 *  store's refresh: that runs git status in every copy (measured: up to 8 s with 96 of them). */
async function readCopies(): Promise<Copy[] | null> {
  const d = await api("api/repos?view=ids").catch(() => null);
  return !d?.error && Array.isArray(d?.repos) ? d.repos : null;
}

const bases = <T extends Copy>(copies: T[]) => copies.filter((c) => !c.worktree);
const rowKey = (c: Copy) => JSON.stringify([c.name, c.workingCopyId || ""]);
const sameCopies = (a: Copy[], b: Copy[]) => a.map(rowKey).sort().join() === b.map(rowKey).sort().join();

/** What the page holds that `copies` cannot place: shares of other copies, other copies in the base
 *  folders. Something new here means that `copies` is out of date. */
function strangers(copies: Copy[], shares: MyShare[], repos: Repo[]): string[] {
  const ids = new Set(copies.map((c) => c.workingCopyId));
  const rows = new Set(copies.map(rowKey));
  return [...[...copyShares(shares)].filter((id) => !ids.has(id)), ...bases(repos).map(rowKey).filter((k) => !rows.has(k))];
}

/** The base rows that both lists have. One that leaves the page's list was deleted or made again. */
function agreed(copies: Copy[], repos: Repo[]): string[] {
  const rows = new Set(bases(repos).map(rowKey));
  return bases(copies).map(rowKey).filter((k) => rows.has(k));
}

/** What can be picked and launched comes from the repository store, which is read again only when it
 *  is behind. Twice at most: a read that was out already may have begun too early. */
async function catchUp(copies: Copy[], counts: () => boolean): Promise<void> {
  for (let i = 0; i < 2 && counts() && !sameCopies(bases(copies), bases(useReposStore.getState().repos)); i++) await useReposStore.getState().settle();
}

interface Answer {
  /** The tenant and account it was asked in, as useScopeSwitches counts them. */
  scope: number;
  sharing: SharingCheck;
  copies: Copy[];
  strangers: string[];
  agreed: string[];
}

/** The shared base working copies, and whether that is known: both lists are read again on mount,
 *  since a clone made and shared elsewhere is in neither of the ones held here. */
export function useSharing(): { shared: Set<string>; sharing: SharingCheck; checkSharing: () => void } {
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const scope = useScopeSwitches((s) => s.n);
  const [answer, setAnswer] = useState<Answer>({ scope, sharing: "checking", copies: [], strangers: [], agreed: [] });
  // The check whose answer counts; 0 once unmounted.
  const current = useRef(0);
  const asked = useRef(0);

  const check = useCallback(async () => {
    const mine = ++asked.current;
    current.current = mine;
    const from = useScopeSwitches.getState().n;
    const counts = () => current.current === mine && useScopeSwitches.getState().n === from;
    const mark = (sharing: SharingCheck) => setAnswer((a) => (a.scope === from ? { ...a, sharing } : { scope: from, sharing, copies: [], strangers: [], agreed: [] }));
    mark("checking");
    // The shares are only good for the copies that were there before and after they were read.
    let copies = await readCopies();
    let settled = false;
    let shares: MyShare[] = [];
    let repos: Repo[] = [];
    for (let i = 0; copies && !settled && i < MAX_READS; i++) {
      const read: boolean = counts() && (await useMySharesStore.getState().refresh().catch(() => false));
      shares = useMySharesStore.getState().shares;
      repos = useReposStore.getState().repos;
      const after: Copy[] | null = read && counts() ? await readCopies() : null;
      settled = !!after && sameCopies(bases(copies), bases(after));
      copies = after;
    }
    if (!counts()) return;
    if (!copies || !settled) return mark("failed");
    // Of what the page held before the last read only: what came during it may be newer than the
    // ids, and has to ask again.
    const unplaced = strangers(copies, shares, repos);
    // A copy whose id cannot be read may be the one that a share names.
    const ids = copyShares(shares);
    const unsure = copies.some((c) => !c.workingCopyId) && unplaced.some((s) => ids.has(s));
    setAnswer({ scope: from, sharing: unsure ? "failed" : "known", copies, strangers: unplaced, agreed: agreed(copies, repos) });
    void catchUp(copies, counts);
  }, []);

  useEffect(() => {
    void check();
    return () => {
      current.current = 0;
    };
  }, [check, scope]);

  const ours = answer.scope === scope;
  const outdated =
    ours &&
    answer.sharing === "known" &&
    (strangers(answer.copies, shares, repos).some((s) => !answer.strangers.includes(s)) || agreed(answer.copies, repos).length < answer.agreed.length);
  useEffect(() => {
    if (outdated) void check();
  }, [outdated, check]);

  // Counted over the checks that follow each other, not per check: a save never waits longer. An
  // answer that comes later still takes the warning away.
  const settled = !ours || outdated ? "checking" : answer.sharing;
  const [late, setLate] = useState(false);
  const [tries, setTries] = useState(0);
  useEffect(() => {
    setLate(false);
    if (settled !== "checking") return;
    const timer = window.setTimeout(() => setLate(true), SHARING_TIMEOUT_MS);
    return () => window.clearTimeout(timer);
  }, [settled, scope, tries]);
  const checkSharing = useCallback(() => {
    setTries((n) => n + 1);
    void check();
  }, [check]);

  const sharing = settled === "checking" && late ? "failed" : settled;
  // Both lists count, also once it is known: a copy that one of them missed is still warned about.
  // The price is a warning for a copy made again until catchUp has read the store's list.
  const copies = [...repos, ...(ours ? answer.copies : [])];
  return { shared: sharedFolders(copies, shares), sharing, checkSharing };
}
