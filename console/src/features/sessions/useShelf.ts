import { useEffect, useState } from "react";
import { api } from "../../core/api/client.ts";
import { readShelf } from "../workitems/sessionRefs.ts";
import type { Session } from "../../types/session.ts";

// How often the shelf is read again while some session asked about is off the live list. An archived one can
// be deleted from the shelf, and a read that failed has to be retried; nothing else changes the
// set of names asked about. An archive listing reads every archived session's metadata, so this is
// slow on purpose.
const SHELF_REFRESH_MS = 60_000;

/** The archived shelf as of the last read, or null while it has not been read for this scope and
 * these names, the read failed, or nothing is asked. `scope` is the tenant: an answer read under
 * another one is never shown, and a read in flight for it is dropped.
 *
 * The periodic re-read does not cancel the one before it: a read slower than the period still lands
 * (the newest answer wins, an older one that arrives late is dropped). Only a change of names, scope
 * or whether to ask at all starts afresh, and nothing is carried across it — an answer from before a
 * stop is never shown for the same names once the workspace is back. */
export function useShelf(missing: string[], enabled: boolean, scope: string): Session[] | null {
  return useShelfRead(missing, enabled, scope).sessions;
}

/** useShelf that also says whether an answer is still to come: `pending` is false once the read has
 * answered, a failed one included, and when nothing is asked. */
export function useShelfRead(missing: string[], enabled: boolean, scope: string): { sessions: Session[] | null; pending: boolean } {
  const [shelf, setShelf] = useState<{ scope: string; key: string; sessions: Session[] | null } | null>(null);
  const key = [...missing].sort().join(" ");
  const active = enabled && key !== "";
  useEffect(() => {
    if (!active) return;
    let live = true;
    let asked = 0;
    let applied = 0;
    const read = () => {
      const seq = ++asked;
      const done = (sessions: Session[] | null) => {
        if (!live || seq < applied) return;
        applied = seq;
        setShelf({ scope, key, sessions });
      };
      void api("api/sessions/archived")
        .then((d) => done(readShelf(d)))
        .catch(() => done(null));
    };
    read();
    const id = setInterval(read, SHELF_REFRESH_MS);
    return () => {
      live = false;
      clearInterval(id);
      setShelf(null);
    };
  }, [active, key, scope]);
  const answered = !!shelf && shelf.scope === scope && shelf.key === key;
  return { sessions: answered ? shelf.sessions : null, pending: active && !answered };
}
