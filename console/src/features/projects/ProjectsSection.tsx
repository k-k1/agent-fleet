// ProjectsSection — the top of the Sessions view: every project with its coordinator's state, and
// a click opens the project's pane (ADR 0158 decision 12). The working sessions stay under their
// working copies below; this view says which worktree is in use.
import { memo } from "react";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { parseSearchQuery, matchesSearchText } from "../../lib/searchQuery.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { stateClass, stateInfo } from "../../lib/sessionview.ts";
import { useProjectFilter } from "../project/filter.ts";
import { useRailRoving } from "../project/useRailRoving.ts";
import { useReposStore } from "../repos/store.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { isWaiting } from "../sessions/waiting.ts";
import { useUnreadSessions } from "../notifications/unread.ts";
import { isPaused } from "./api.ts";
import { openProject } from "./open.ts";
import { useLeftProjects, useLoadLeftProjects } from "./useLeftProjects.ts";
import "./projects.css";

export const ProjectsSection = memo(function ProjectsSection() {
  const tr = useT();
  useLoadLeftProjects();
  const { projects, labels } = useLeftProjects();
  const listCurrent = useSessionListIsCurrent();
  const all = useSessionsStore((s) => s.sessions);
  const sessions = listCurrent ? all : [];
  const repos = useReposStore((s) => s.repos);
  const wset = useActiveWorkingSet();
  const terms = parseSearchQuery(useProjectFilter((f) => f.q));
  const unreadSessions = useUnreadSessions();
  const rail = useRailRoving();
  // A working set holds a project by one of its repositories or by one of its sessions.
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const rows = projects
    .filter((p) => !wset || p.repos.some((r) => wset.repos.includes(r.folder)) || sessions.some((s) => s.projectId === p.id && sessionInWorkingSet(wset, s, byFolder)))
    .map((p) => ({ p, label: labels.get(p.id) ?? p.name, coordinator: sessions.find((s) => s.coordinator && s.projectId === p.id) }))
    .filter((r) => matchesSearchText(terms, r.label))
    .sort((a, b) => a.label.localeCompare(b.label) || a.p.id.localeCompare(b.p.id));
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
                onClick={() => openProject(p.id)}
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
