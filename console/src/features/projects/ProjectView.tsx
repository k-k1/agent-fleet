// ProjectView — a project's own pane (ADR 0158 decision 12): the conversation with its coordinator,
// and its other sessions by the state the Console shows for them. A project without a coordinator
// has the sessions alone.
import { useEffect, useState } from "react";
import type { ReactNode } from "react";
import { Button } from "../../ui/Button.tsx";
import { EmptyState } from "../../ui/EmptyState.tsx";
import { ViewHead } from "../../ui/ViewHead.tsx";
import { cx } from "../../ui/cx.ts";
import { useT } from "../../lib/i18n/index.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { useIsMobile } from "../../lib/device.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { sessionPanes } from "../../layout/badges.ts";
import { allCells, selectedView } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import type { Layout } from "../../layout/types.ts";
import { isManagedSession } from "../../types/session.ts";
import type { Session } from "../../types/session.ts";
import { MirrorView } from "../mirror/MirrorView.tsx";
import { useNotificationStore } from "../notifications/store.ts";
import { SessionCard } from "../overview/SessionCard.tsx";
import { openSessionTerminalSplit } from "../sessions/open.ts";
import { waitingAtFromNotifications } from "../sessions/order.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { observedWaitingAt } from "../sessions/waiting.ts";
import { projectMembers } from "./members.ts";
import type { ProjectGroup } from "./members.ts";
import { currentProjects, useProjectsStore } from "./store.ts";
import "../overview/overview.css";
import "./projects.css";

const GROUP_LABEL: Record<ProjectGroup, MsgKey> = {
  attention: "pjx.group_attention",
  working: "pjx.group_working",
  idle: "pjx.group_idle",
  stopped: "pjx.group_stopped",
};

/** The cell that has a session's own view on screen, "" for none. */
const cellShowing = (layout: Layout, session: string): string =>
  allCells(layout).find((c) => {
    const v = selectedView(c);
    return v?.content.kind === "terminal" && v.session === session;
  })?.id ?? "";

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
  const tenant = useTenantStore((s) => s.tenant);
  const identityRev = useTenantStore((s) => s.identityRev);
  const projects = useProjectsStore(currentProjects);
  const error = useProjectsStore((s) => s.error);
  const load = useProjectsStore((s) => s.load);
  const sessions = useSessionsStore((s) => s.sessions);
  const loaded = useSessionsStore((s) => s.loaded);
  const setPaneTarget = useLayoutStore((s) => s.setPaneTarget);
  const layout = useLayoutStore((s) => s.layout);
  const actions = useSessionActions();
  const beside = !useIsMobile();
  const fromNotifications = waitingAtFromNotifications(useNotificationStore((s) => s.items));

  useEffect(() => {
    if (running) void load();
  }, [running, tenant, identityRev, load]);

  const project = projects?.find((p) => p.id === projectId);
  const { coordinator, groups } = projectMembers(sessions, projectId);
  const panes = sessionPanes(layout);
  const show = (list: boolean) => setPaneTarget(paneId, { content: { kind: "project", projectId, ...(list ? { showList: true } : {}) } });

  return (
    <div className={cx("pjv", coordinator && "pjv--talk", showList && "pjv--list")}>
      <ViewHead actions={headerActions}>
        <strong className="pjv-name">{project?.name ?? tr("pane.kind.project")}</strong>
        {coordinator && (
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
        {coordinator && (
          <section className="pjv-talk" aria-label={tr("pjx.view_talk")}>
            <Conversation key={coordinator.name} paneId={paneId} session={coordinator} active={active} elsewhere={cellShowing(layout, coordinator.name)} />
          </section>
        )}
        <section className="pjv-sessions" aria-label={tr("pjx.view_sessions")}>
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
        </section>
      </div>
    </div>
  );
}

/** The coordinator's conversation. Two views of one session overwrite each other's draft,
 *  attachments and send echo, so this one gives way while the session's own is on screen. */
function Conversation({ paneId, session, active, elsewhere }: { paneId: string; session: Session; active: boolean; elsewhere: string }) {
  const tr = useT();
  const start = useSessionsStore((s) => s.start);
  const setActive = useLayoutStore((s) => s.setActive);
  const [attached, setAttached] = useState(session.alive === true);
  useEffect(() => setAttached(session.alive === true), [session.alive]);
  if (elsewhere) {
    return (
      <EmptyState icon="split-horizontal" title={tr("pjx.view_elsewhere")}>
        <Button onClick={() => setActive(elsewhere)}>{tr("pjx.view_elsewhere_go")}</Button>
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
