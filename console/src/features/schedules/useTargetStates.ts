import { useMemo } from "react";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { useChatStore } from "../chat/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useArchivedFor } from "../workitems/sessionRefs.ts";
import { deriveTargetState, targetsToShelve, type ScheduleTarget, type TargetState } from "./target.ts";

/** The state of each schedule's target, by schedule id. A target missing from the live session list
 * is looked up on the archived shelf (useArchivedFor reads it once per set of missing names). The
 * shelf is not asked for while the workspace is stopped: it cannot answer then, and the targets stay
 * "unknown" rather than being called archived or gone. Starting the workspace changes the set asked
 * about, which is what triggers the read. */
export function useTargetStates(targets: ReadonlyMap<string, ScheduleTarget | null>): Map<string, TargetState> {
  const sessions = useSessionsStore((s) => s.sessions);
  const sessionsLoaded = useSessionsStore((s) => s.loaded);
  const convs = useChatStore((s) => s.convs);
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const missing = useMemo(
    () => (running ? targetsToShelve([...targets.values()], sessions, sessionsLoaded) : []),
    [targets, sessions, sessionsLoaded, running],
  );
  const archived = useArchivedFor(missing);
  return useMemo(() => {
    const convSlugs = convs ? convs.flatMap((c) => (c.slug ? [c.slug] : [])) : null;
    const out = new Map<string, TargetState>();
    for (const [id, tg] of targets) out.set(id, deriveTargetState(tg, { sessions, sessionsLoaded, archived, convSlugs }));
    return out;
  }, [targets, sessions, sessionsLoaded, archived, convs]);
}
