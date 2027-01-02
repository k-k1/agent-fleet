// ProjectView — a project's own pane (ADR 0158 decision 12): the conversation with its coordinator,
// and its other sessions by the state the Console shows for them. A project without a coordinator
// has the sessions alone.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { Button } from "../../ui/Button.tsx";
import { EmptyState } from "../../ui/EmptyState.tsx";
import { ViewHead } from "../../ui/ViewHead.tsx";
import { cx } from "../../ui/cx.ts";
import { useT } from "../../lib/i18n/index.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { mobileMatches, useIsMobile } from "../../lib/device.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { sessionPanes } from "../../layout/badges.ts";
import { allCells } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { isManagedSession } from "../../types/session.ts";
import type { Session } from "../../types/session.ts";
import { MirrorView } from "../mirror/MirrorView.tsx";
import { useNotificationStore } from "../notifications/store.ts";
import { SessionCard } from "../overview/SessionCard.tsx";
import { openSessionTerminalSplit } from "../sessions/open.ts";
import { waitingAtFromNotifications } from "../sessions/order.ts";
import { ownCell } from "../sessions/shown.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { observedWaitingAt } from "../sessions/waiting.ts";
import { CoordinatorStart } from "./CoordinatorStart.tsx";
import { projectMembers } from "./members.ts";
import { isPaused } from "./api.ts";
import { PauseButton, PausePanel } from "./ProjectPause.tsx";
import { ResetConversationButton } from "./ResetConversation.tsx";
import type { ProjectGroup } from "./members.ts";
import { useProjects, useProjectsStore } from "./store.ts";
import "../overview/overview.css";
import "./projects.css";

const GROUP_LABEL: Record<ProjectGroup, MsgKey> = {
  attention: "pjx.group_attention",
  working: "pjx.group_working",
  limited: "state.rate_limited",
  idle: "pjx.group_idle",
  stopped: "pjx.group_stopped",
};

/** Up to this width the conversation and the sessions take turns. */
const NARROW_PX = 860;

export function ProjectView({ paneId, projectId, showList = false, active, headerActions }: {
  paneId: string;
  projectId: string;
  /** In a narrow pane: the sessions are showing, not the conversation. */
  showList?: boolean;
  active: boolean;
  headerActions?: ReactNode;
}) {
  const tr = useT();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects, error, scope } = useProjects();
  const load = useProjectsStore((s) => s.load);
  // Right after a switch of member or tenant the list is still the previous one's.
  const listCurrent = useSessionListIsCurrent();
  const all = useSessionsStore((s) => s.sessions);
  const sessions = listCurrent ? all : [];
  const loaded = useSessionsStore((s) => s.loaded) && listCurrent;
  const setPaneTarget = useLayoutStore((s) => s.setPaneTarget);
  const layout = useLayoutStore((s) => s.layout);
  const actions = useSessionActions();
  const beside = !useIsMobile();
  const fromNotifications = waitingAtFromNotifications(useNotificationStore((s) => s.items));

  useEffect(() => {
    if (running) void load();
  }, [running, scope, load]);

  const root = useRef<HTMLDivElement>(null);
  const [narrow, setNarrow] = useState(false);
  const [offScreen, setOffScreen] = useState(false); // a phone keeps the columns after the first mounted
  useLayoutEffect(() => {
    const el = root.current!;
    const measure = () => {
      setOffScreen(!el.clientWidth);
      if (el.clientWidth) setNarrow(el.clientWidth <= NARROW_PX);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const project = projects?.find((p) => p.id === projectId);
  const { coordinator, groups } = projectMembers(sessions, projectId);
  // Taken away and not only hidden: a conversation off the screen would still be read aloud.
  const showTalk = !!coordinator && !offScreen && !(narrow && showList);
  const panes = sessionPanes(layout);
  // In a narrow pane the header has no room for it beside the name: it heads the sessions instead.
  const reset = running && loaded && project && coordinator
    ? <ResetConversationButton key={`${scope} reset ${coordinator.name}`} session={coordinator.name} />
    : null;
  const show = (list: boolean) => setPaneTarget(paneId, { content: { kind: "project", projectId, ...(list ? { showList: true } : {}) } });

  return (
    <div ref={root} className={cx("pjv", showTalk && !narrow && "pjv--both")} data-project-view={projectId} tabIndex={-1}>
      <ViewHead actions={headerActions}>
        <strong className="pjv-name">{project?.name ?? tr("pane.kind.project")}</strong>
        {running && loaded && project && !isPaused(project) && <CoordinatorStart key={scope} project={project} current={coordinator ?? undefined} />}
        {!narrow && reset}
        {running && project && <PauseButton key={`${scope} pause`} project={project} />}
        {coordinator && narrow && (
          <span className="pjv-switch" role="group" aria-label={tr("pjx.view_switch")}>
            <Button small variant="ghost" aria-pressed={!showList} onClick={() => show(false)}>{tr("pjx.view_talk")}</Button>
            <Button small variant="ghost" aria-pressed={showList} onClick={() => show(true)}>{tr("pjx.view_sessions")}</Button>
          </span>
        )}
      </ViewHead>
      {running && error && (
        <p className="pjx-error pjv-note" role="alert">
          {error} <Button small onClick={() => void load()}>{tr("pjx.retry")}</Button>
        </p>
      )}
      {projects && !project && <p className="pjx-warn pjv-note" role="status">{tr("pjx.view_gone")}</p>}
      <div className="pjv-body">
        {showTalk && (
          <section className="pjv-talk" aria-label={tr("pjx.view_talk")}>
            <Conversation key={coordinator.name} paneId={paneId} session={coordinator} active={active} elsewhere={ownCell(layout, coordinator.name, isManagedSession(coordinator))} />
          </section>
        )}
        {(!showTalk || !narrow) && <section className="pjv-sessions" aria-label={tr("pjx.view_sessions")}>
          {narrow && reset && <div className="pjv-reset">{reset}</div>}
          {running && loaded && project && <PausePanel key={scope} project={project} sessions={sessions} />}
          {groups.map(({ group, sessions: rows }) => (
            <div key={group}>
              <h3 className="ovw-gtitle">
                <span className="ovw-gname">{tr(GROUP_LABEL[group])}</span>
                <span className="ovw-gcount">{rows.length}</span>
              </h3>
              <div className="pjv-cards" role="list">
                {rows.map((s) => (
                  <SessionCard
                    key={s.name}
                    s={s}
                    opens={panes.get(s.name) || []}
                    beside={beside}
                    running={running}
                    waitingAt={Math.max(fromNotifications[s.name] || 0, observedWaitingAt(s.name))}
                    actions={actions}
                  />
                ))}
              </div>
            </div>
          ))}
          {groups.length === 0 &&
            (loaded ? <EmptyState icon="project" title={tr("pjx.view_empty")} hint={tr("pjx.view_empty_hint")} /> : <p className="muted">{tr("common.loading")}</p>)}
        </section>}
      </div>
    </div>
  );
}

/** The coordinator's conversation. Two views of one session overwrite each other's draft,
 *  attachments and send echo, so this one gives way while the session's own is on screen. */
function Conversation({ paneId, session, active, elsewhere }: { paneId: string; session: Session; active: boolean; elsewhere: string }) {
  const tr = useT();
  const start = useSessionsStore((s) => s.start);
  const goTo = () => {
    const { layout, setActive, swapPanes } = useLayoutStore.getState();
    // A phone shows the first column only: what is in another one comes here instead.
    const here = allCells(layout).find((c) => c.views.some((v) => v.id === paneId))?.id;
    if (here && mobileMatches() && !layout.cols[0].cells.some((c) => c.id === elsewhere)) swapPanes(elsewhere, here);
    setActive(elsewhere);
  };
  const [attached, setAttached] = useState(session.alive === true);
  useEffect(() => setAttached(session.alive === true), [session.alive]);
  if (elsewhere) {
    return (
      <EmptyState icon="split-horizontal" title={tr("pjx.view_elsewhere")}>
        <Button onClick={goTo}>{tr("pjx.view_elsewhere_go")}</Button>
      </EmptyState>
    );
  }
  return (
    <MirrorView
      paneId={paneId}
      session={session.name}
      sessionMeta={session}
      active={active}
      mirror
      // This pane has no terminal of its own.
      onToggleMirror={(toChat) => {
        if (!toChat && !isManagedSession(session)) openSessionTerminalSplit(session.name);
      }}
      readOnly={!attached}
      onResume={() => {
        void (async () => {
          if (session.alive || (await start(session.name))) setAttached(true);
        })();
      }}
    />
  );
}
