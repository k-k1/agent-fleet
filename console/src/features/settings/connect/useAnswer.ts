import { useCallback, useEffect, useRef, useState } from "react";

/** One read of its own, as the list and the pages of the Connections scope use it. */
export interface Answer<T> {
  /** The last answer, for this tenant and member. Null while there is none. */
  value: T | null;
  /** "ok" once there is an answer, also while it is read again. */
  phase: "checking" | "failed" | "ok";
  /** Set while `value` is from before the scope was entered and is not confirmed yet, or could not be: then
   *  it cannot say that something is not there. */
  doubt: "checking" | "failed" | null;
  /** Puts in what a page read or wrote itself. Dropped when the tenant or the member has changed since. */
  set: (v: T) => void;
  again: () => void;
}

const RETRY_MS = 1200;

/** Reads once `on`, again when `who` changes and when asked to. An answer for another tenant or member is
 *  never shown, and a failed read keeps an answer already there. */
export function useAnswer<T>(on: boolean, who: string, read: () => Promise<T | null>): Answer<T> {
  // `run` is the entry into the scope an answer, or a failure, belongs to.
  const [got, setGot] = useState<{ who: string; value: T | null; run: number; failedIn: number | null } | null>(null);
  const [n, setN] = useState(0);
  // While rendering, not in an effect: what is kept must be in doubt at the first render that shows it.
  const [entry, setEntry] = useState({ on, who, run: 0 });
  if (entry.on !== on || entry.who !== who) setEntry({ on, who, run: entry.run + 1 });
  const { run } = entry;
  const now = useRef({ who, run });
  now.current = { who, run };
  const mine = got?.who === who ? got : null;
  // The read whose answer counts. A value that was just saved counts more than a read that began before it.
  const latest = useRef(0);
  useEffect(() => {
    if (!on) return;
    const me = ++latest.current;
    let timer: ReturnType<typeof setTimeout> | undefined;
    // An Agent that is still starting answers 502 for a moment.
    const attempt = (left: number) =>
      void read()
        .catch(() => null)
        .then((value) => {
          if (latest.current !== me) return;
          if (value !== null) setGot({ who, value, run, failedIn: null });
          else if (left > 0) timer = setTimeout(() => attempt(left - 1), RETRY_MS);
          else setGot((cur) => (cur?.who === who ? { ...cur, failedIn: run } : { who, value: null, run, failedIn: run }));
        });
    attempt(2);
    return () => {
      if (latest.current === me) latest.current++;
      clearTimeout(timer);
    };
  }, [on, who, run, n, read]);
  const failed = mine !== null && mine.failedIn === run;
  const known = mine !== null && mine.value !== null;
  return {
    value: mine?.value ?? null,
    phase: known ? "ok" : failed ? "failed" : "checking",
    doubt: !known || mine.run === run ? null : failed ? "failed" : "checking",
    set: useCallback(
      (value: T) => {
        if (now.current.who !== who) return;
        latest.current++;
        setGot({ who, value, run: now.current.run, failedIn: null });
      },
      [who],
    ),
    again: useCallback(() => {
      setGot((cur) => (cur?.failedIn == null ? cur : { ...cur, failedIn: null }));
      setN((x) => x + 1);
    }, []),
  };
}
