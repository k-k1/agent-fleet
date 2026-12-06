import { useEffect, useState, useSyncExternalStore } from "react";

/** The current time, re-read every `ms` so a relative-time label ("as of 3 min ago") keeps
 *  ageing while the data it describes does not change (a poll whose body is identical
 *  never re-renders). */
export function useNow(ms: number | null): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (ms === null) return;
    setNow(Date.now());
    const id = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(id);
  }, [ms]);
  return now;
}

// One timer for every consumer of useSharedNow(): a grid of a hundred cards that each age a
// label would otherwise hold a hundred intervals. Started with the first subscriber and
// stopped with the last, so a closed list leaves nothing running.
const SHARED_TICK_MS = 30_000;
const sharedListeners = new Set<() => void>();
let sharedTimer: ReturnType<typeof setInterval> | null = null;
let sharedNow = Date.now();

function subscribeShared(fn: () => void): () => void {
  sharedListeners.add(fn);
  if (sharedTimer === null) {
    sharedNow = Date.now();
    sharedTimer = setInterval(() => {
      sharedNow = Date.now();
      sharedListeners.forEach((l) => l());
    }, SHARED_TICK_MS);
  }
  return () => {
    sharedListeners.delete(fn);
    if (sharedListeners.size === 0 && sharedTimer !== null) {
      clearInterval(sharedTimer);
      sharedTimer = null;
    }
  };
}

/** The current time, re-read every 30 s by one timer shared by every caller — for labels in
 *  minutes ("last answer 12m ago") on a list that can hold many of them. */
export function useSharedNow(): number {
  return useSyncExternalStore(subscribeShared, () => sharedNow);
}
