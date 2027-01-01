// The sessions schedules started, listed in the Schedules view (they are not in the repository
// tree). Live runs first with their spawned sessions one level under; finished runs fold into
// "Finished N". A click opens the session; the session menu and the fold's bulk archives are on the
// right-click (useMenuTrigger).
import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useReposStore } from "../repos/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { openSessionChat, openSessionTerminal } from "../sessions/open.ts";
import { agentOf } from "../../agents/registry.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { SessionLinkMenuHost, useSessionLinkMenu } from "../sessions/SessionLinkMenu.tsx";
import { EndedRunsMenu, type EndedMenuAt } from "./EndedRunsMenu.tsx";
import { useMenuTrigger } from "./useMenuTrigger.ts";
import { waitsForMember } from "../autorun/runs.ts";
import type { Session } from "../../types/session.ts";
import { buildScheduledRuns, type ScheduledRun } from "./scheduledSessions.ts";

const open = (s: Session) => (agentOf(s.kind).caps.chat ? openSessionChat : openSessionTerminal)(s.name);
const dotClass = (st: string) => (st === "running" ? "run-live" : st === "waiting" ? "run-wait" : "");
const stateOf = (s: Session) => (waitsForMember(s) ? "waiting" : s.alive ? "running" : "ended");

function SessionButton({ session }: { session: Session }) {
  const tr = useT();
  const openMenu = useSessionLinkMenu();
  // The menu's actions need the Agent, as on every read-only row of a stopped workspace.
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const trigger = useMenuTrigger();
  return (
    <button
      type="button"
      className="sched-sess-main"
      data-rail-row=""
      title={tr("sched.open_session", { name: session.name })}
      {...(running && openMenu ? trigger((x, y, anchor) => openMenu(session.name, x, y, anchor), () => open(session)) : { onClick: () => open(session) })}
    >
      <span className={"sched-sess-dot " + dotClass(stateOf(session))} aria-hidden="true" />
      <span className="sched-sess-title">{displayName(session)}</span>
    </button>
  );
}

function Item({ run }: { run: ScheduledRun }) {
  return (
    <li className="sched-sess" data-sched-session={run.root.name}>
      {run.rootShown ? (
        <SessionButton session={run.root} />
      ) : (
        // Outside the working set: only the heading of the children that are in it.
        <div className="sched-sess-anchor">
          <span className="sched-sess-title">{displayName(run.root)}</span>
        </div>
      )}
      {run.children.length > 0 && (
        <ul className="sched-sess-kids">
          {run.children.map((c) => (
            <li key={c.name}>
              <SessionButton session={c} />
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

/** The runs the Schedules view shows, newest first, narrowed by the active working set. */
export function useScheduledRuns(): ScheduledRun[] {
  const sessions = useSessionsStore((s) => s.sessions);
  const wset = useActiveWorkingSet();
  const repos = useReposStore((s) => s.repos);
  return useMemo(() => buildScheduledRuns(sessions, wset, repos), [sessions, wset, repos]);
}

/** Live runs, then the finished ones folded under "Finished N". */
export function ScheduledRunList({
  runs,
  endedOpen,
  onEndedOpenChange,
}: {
  runs: ScheduledRun[];
  /** Controlled fold state; the owner lifts it so the fold survives the list moving to another group. */
  endedOpen?: boolean;
  onEndedOpenChange?: (open: boolean) => void;
}) {
  const tr = useT();
  const [localEnded, setLocalEnded] = useState(false);
  const showEnded = endedOpen ?? localEnded;
  const setShowEnded = (f: (v: boolean) => boolean) => {
    const next = f(showEnded);
    setLocalEnded(next);
    onEndedOpenChange?.(next);
  };
  const running = wsRunning(useWorkspaceStore((s) => s.state));
  const trigger = useMenuTrigger();
  const [menu, setMenu] = useState<EndedMenuAt | null>(null);
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  useEffect(() => setMenu(null), [running, rev]);
  useEffect(() => {
    if (menu && !menu.anchor.isConnected) setMenu(null);
  });
  if (runs.length === 0) return null;
  const live = runs.filter((r) => r.live);
  const ended = runs.filter((r) => !r.live);
  const toggle = () => setShowEnded((v) => !v);
  return (
    <SessionLinkMenuHost resetKey={`${rev}:${running}`}>
      <ul className="sched-sess-list">
        {live.map((r) => (
          <Item key={r.root.name} run={r} />
        ))}
      </ul>
      {ended.length > 0 && (
        <>
          <button
            type="button"
            className="sched-sess-ended"
            data-rail-row=""
            aria-expanded={showEnded}
            {...(running ? trigger((x, y, anchor) => setMenu({ x, y, anchor }), toggle) : { onClick: toggle })}
          >
            <Icon name={showEnded ? "chevron-down" : "chevron-right"} />
            {tr("sched.sessions_ended", { n: ended.length })}
          </button>
          {showEnded && (
            <ul className="sched-sess-list">
              {ended.map((r) => (
                <Item key={r.root.name} run={r} />
              ))}
            </ul>
          )}
          {menu && running && <EndedRunsMenu runs={runs} at={menu} onClose={() => setMenu(null)} />}
        </>
      )}
    </SessionLinkMenuHost>
  );
}

/** The runs that belong under no listed schedule: a deleted or hidden one, or a session that
 *  carries no schedule id. */
export function ScheduledSessions({
  runs,
  endedOpen,
  onEndedOpenChange,
}: {
  runs: ScheduledRun[];
  endedOpen?: boolean;
  onEndedOpenChange?: (open: boolean) => void;
}) {
  const tr = useT();
  if (runs.length === 0) return null;
  return (
    <section className="sched-sess-group" data-sched-sessions="">
      <h3 className="sched-sess-head">{tr("sched.sessions")}</h3>
      <ScheduledRunList runs={runs} endedOpen={endedOpen} onEndedOpenChange={onEndedOpenChange} />
    </section>
  );
}
