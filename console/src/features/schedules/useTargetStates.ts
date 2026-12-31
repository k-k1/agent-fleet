import { useMemo } from "react";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { useChatStore } from "../chat/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useShelf } from "../sessions/useShelf.ts";
import { deriveTargetState, targetsToShelve, type ScheduleTarget, type TargetState } from "./target.ts";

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
