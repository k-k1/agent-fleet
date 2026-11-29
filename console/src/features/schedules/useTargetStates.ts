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
 * another one is never shown, and the read in flight for it is dropped. */
function useShelf(missing: string[], enabled: boolean, scope: string): Session[] | null {
  const [shelf, setShelf] = useState<{ scope: string; key: string; sessions: Session[] | null } | null>(null);
  const [tick, setTick] = useState(0);
  const key = [...missing].sort().join(" ");
  const active = enabled && key !== "";
  useEffect(() => {
    if (!active) return;
    let cancelled = false;
    const done = (sessions: Session[] | null) => {
      if (!cancelled) setShelf({ scope, key, sessions });
    };
    void api("api/sessions/archived")
      .then((d) => done(readShelf(d)))
      .catch(() => done(null));
    return () => {
      cancelled = true;
    };
  }, [active, key, scope, tick]);
  useEffect(() => {
    if (!active) return;
    const id = setInterval(() => setTick((n) => n + 1), SHELF_REFRESH_MS);
    return () => clearInterval(id);
  }, [active]);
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
      out.set(k, deriveTargetState(tg, { sessions, sessionsLoaded: usable, archived, convs: running && ready ? convs : null }));
    }
    return out;
  }, [targets, sessions, usable, archived, convs, running, ready]);
}
