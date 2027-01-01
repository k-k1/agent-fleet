// ProjectsSection — the top of the Sessions view: every project with its coordinator's state, and
// a click opens the project's pane (ADR 0158 decision 12). The working sessions stay under their
// working copies below; this view says which worktree is in use.
import { memo } from "react";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { stateClass, stateInfo } from "../../lib/sessionview.ts";
import { useRailRoving } from "../project/useRailRoving.ts";
import { isWaiting } from "../sessions/waiting.ts";
import { useUnreadSessions } from "../notifications/unread.ts";
import { isPaused } from "./api.ts";
import { openProjectFromRail } from "./open.ts";
import { useProjectRows } from "./useProjectRows.ts";
import { useLoadLeftProjects } from "./useLeftProjects.ts";
import "./projects.css";

export const ProjectsSection = memo(function ProjectsSection() {
  const tr = useT();
  useLoadLeftProjects();
  const rows = useProjectRows();
  const unreadSessions = useUnreadSessions();
  const rail = useRailRoving();
  if (rows.length === 0) return null;
  const unread = rows.some((r) => r.coordinator && unreadSessions.has(r.coordinator.name));

  return (
    <Section id="projects" title={tr("pjx.title")} icon="project" count={rows.length} unread={unread}>
      <ul className="sess-list pjx-rail" ref={rail.ref} aria-label={tr("pjx.title")} onKeyDown={rail.onKeyDown}>
        {rows.map(({ p, label, coordinator }) => {
          const st = coordinator ? stateInfo(coordinator) : null;
          const paused = isPaused(p);
          const waiting = !!coordinator && isWaiting(coordinator);
          return (
            <li key={p.id} className={"pjx-rail-item" + (waiting ? " pjx-rail-item--waiting" : "")} data-project={p.id}>
              <button
                type="button"
                className="pjx-rail-btn"
                data-rail-row=""
                title={[label, st ? tr("pjx.coordinator_state", { state: st.text }) : tr("pjx.no_coordinator"), paused ? tr("pjx.paused_chip") : ""].filter(Boolean).join("\n")}
                // detail 0: pressed from the keyboard, so the focus follows to the pane.
                onClick={(e) => openProjectFromRail(p.id, e.detail === 0)}
              >
                <span className="sess-kic-wrap">
                  <Icon name="project" />
                  {coordinator && unreadSessions.has(coordinator.name) && <span className="unread-dot" role="img" aria-label={tr("noti.unread_session")} />}
                </span>
                <span className="sess-l1">{label}</span>
                {paused && <span className="ui-badge pjx-paused">{tr("pjx.paused_chip")}</span>}
                {st ? (
                  <span className={stateClass("session-state", st.cls)} title={st.text}>
                    <StateIcon state={st} seed={coordinator!.name} />
                    <span className="pjx-rail-state">{st.text}</span>
                  </span>
                ) : (
                  <span className="muted pjx-rail-none">{tr("pjx.no_coordinator")}</span>
                )}
              </button>
            </li>
          );
        })}
      </ul>
    </Section>
  );
});
