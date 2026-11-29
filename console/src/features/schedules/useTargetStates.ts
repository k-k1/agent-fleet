import { useEffect, useMemo, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { useChatStore } from "../chat/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { readShelf } from "../workitems/sessionRefs.ts";
import type { Session } from "../../types/session.ts";
import { deriveTargetState, targetsToShelve, type ScheduleTarget, type TargetState } from "./target.ts";

// How often the shelf is read again while some target is off the live list. An archived target can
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
function useShelf(missing: string[], enabled: boolean, scope: string): Session[] | null {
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
  return shelf && shelf.scope === scope && shelf.key === key ? shelf.sessions : null;
}

/** The state of each target, by key. `scope` is the tenant whose schedules these targets are, and
 * `ready` is false until that tenant's schedule list has arrived: until then nothing is claimed, so
 * a previous tenant's lists never judge this one's targets.
 *
 * A target missing from the live session list is looked up on the archived shelf. The shelf and the
 * conversation list are not trusted while the workspace is stopped (the shelf cannot answer, and
 * what was read before the stop may have changed), so those targets stay "unknown" rather than
 * being called archived or gone. */
export function useTargetStates(
  targets: ReadonlyMap<string, ScheduleTarget | null>,
  scope: string,
  ready: boolean,
): Map<string, TargetState> {
  const sessions = useSessionsStore((s) => s.sessions);
  const sessionsLoaded = useSessionsStore((s) => s.loaded);
  const convs = useChatStore((s) => s.convs);
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const usable = ready && sessionsLoaded;
  const missing = useMemo(() => (running && usable ? targetsToShelve([...targets.values()], sessions, true) : []), [targets, sessions, usable, running]);
  const archived = useShelf(missing, running && usable, scope);
  return useMemo(() => {
    const out = new Map<string, TargetState>();
    for (const [k, tg] of targets) {
      out.set(k, deriveTargetState(tg, { sessions, sessionsLoaded: usable, archived, running, convs: running && ready ? convs : null }));
    }
    return out;
  }, [targets, sessions, usable, archived, convs, running, ready]);
}
