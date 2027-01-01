import { useCallback, useEffect, useRef, useState } from "react";

/** One read of its own, as the list and the pages of the Connections scope use it. */
export interface Answer<T> {
  /** The last answer, for this tenant and member. Null while there is none. */
  value: T | null;
  /** "ok" once there is an answer, also while it is read again. */
  phase: "checking" | "failed" | "ok";
  /** Set while `value` is not confirmed: it is from before the scope was entered, or a later read failed.
   *  Then it cannot say that something is not there. */
  doubt: "checking" | "failed" | null;
  /** Puts in what is known without a read, such as what a page wrote. Reads that began before count no more. */
  set: (v: T) => void;
  /** A page begins a read of the same thing; `wrote` after a change, which a read from before it must not undo. */
  begin: (wrote?: boolean) => Read<T>;
  again: () => void;
}
/** How a read ends. All reads of one `Answer` are in one order, whichever page, or visit to it, began them: what
 *  ends after a later one has succeeded is dropped, and so is what another tenant or member was asked for. A
 *  success that began before the newest failure does not settle what that one left open. */
export interface Read<T> {
  ok: (v: T) => void;
  failed: () => void;
}

const RETRY_MS = 1200;
const UNCONFIRMED = -1;

/** Reads once `on`, again when `who` changes and when asked to. An answer for another tenant or member is
 *  never shown, and a failed read keeps an answer already there. */
export function useAnswer<T>(on: boolean, who: string, read: () => Promise<T | null>): Answer<T> {
  // `run` is the entry into the scope an answer, or a failure, belongs to. UNCONFIRMED once a read failed, so
  // that the value stays in doubt while it is read again.
  const [got, setGot] = useState<{ who: string; value: T | null; run: number; failedIn: number | null } | null>(null);
  const [n, setN] = useState(0);
  // While rendering, not in an effect: what is kept must be in doubt at the first render that shows it.
  const [entry, setEntry] = useState({ on, who, run: 0 });
  if (entry.on !== on || entry.who !== who) setEntry({ on, who, run: entry.run + 1 });
  const { run } = entry;
  const now = useRef({ who, run });
  now.current = { who, run };
  const mine = got?.who === who ? got : null;
  // Reads are numbered as they begin. `settled` is the newest that succeeded, or the last one before a change,
  // and `failing` the newest that failed.
  const begun = useRef(0);
  const settled = useRef(0);
  const failing = useRef(0);
  const begin = useCallback(
    (wrote = false) => {
      // A page of another tenant or member may still end what it began. Nothing of it counts here.
      if (now.current.who !== who) return { over: () => true, ok: () => {}, failed: () => {} };
      const me = ++begun.current;
      if (wrote) settled.current = me - 1;
      const from = now.current.run;
      const over = () => now.current.who !== who || me <= settled.current;
      // With `from`, what was asked for before the scope was entered again confirms nothing in it.
      const end = (v: { value: T } | null) => {
        if (over()) return;
        if (v) settled.current = me;
        else failing.current = Math.max(failing.current, me);
        const last = me >= failing.current;
        setGot((cur) => {
          const was = cur?.who === who ? cur : null;
          return { who, value: v ? v.value : (was?.value ?? null), run: v && last ? from : UNCONFIRMED, failedIn: !last ? (was?.failedIn ?? null) : v ? null : from };
        });
      };
      return { over, ok: (value: T) => end({ value }), failed: () => end(null) };
    },
    [who],
  );
  useEffect(() => {
    if (!on) return;
    let mine = begin();
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    // An Agent that is still starting answers 502 for a moment.
    const attempt = (left: number) =>
      void read()
        .catch(() => null)
        .then((value) => {
          if (!live || mine.over()) return;
          if (value !== null) mine.ok(value);
          else if (left > 0)
            timer = setTimeout(() => {
              // A change, or another read, has settled it meanwhile. Otherwise the new try is a read of its own.
              if (mine.over()) return;
              mine = begin();
              attempt(left - 1);
            }, RETRY_MS);
          else mine.failed();
        });
    attempt(2);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [on, who, run, n, read, begin]);
  const failed = mine !== null && mine.failedIn === run;
  const known = mine !== null && mine.value !== null;
  return {
    value: mine?.value ?? null,
    phase: known ? "ok" : failed ? "failed" : "checking",
    doubt: !known || mine.run === run ? null : failed ? "failed" : "checking",
    set: useCallback((value: T) => begin(true).ok(value), [begin]),
    begin,
    again: useCallback(() => {
      setGot((cur) => (cur?.failedIn == null ? cur : { ...cur, failedIn: null }));
      setN((x) => x + 1);
    }, []),
  };
}

export interface PageRead<T> {
  /** Whether the page has begun no other read since. Only its newest one may change what it shows. */
  newest: () => boolean;
  /** Tells the list of connections, and answers `newest`. */
  ok: (v: T) => boolean;
  failed: () => boolean;
}

/** The reads a page makes of its own list, which tell the list of connections (`known`) how they ended. They do
 *  also when the page has been left. */
export function usePageReads<T>(known: Pick<Answer<T>, "begin"> | undefined): (wrote?: boolean) => PageRead<T> {
  const latest = useRef(0);
  const share = known?.begin;
  return useCallback(
    (wrote = false) => {
      const me = ++latest.current;
      const shared = share?.(wrote);
      const newest = () => me === latest.current;
      return {
        newest,
        ok: (v) => {
          shared?.ok(v);
          return newest();
        },
        failed: () => {
          // A later read may yet succeed, or be one that does not tell of its failure: a change is not left to it.
          if (newest() || wrote) shared?.failed();
          return newest();
        },
      };
    },
    [share],
  );
}
