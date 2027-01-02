// Opening a project's pane, and deciding when opening a session means that pane. Apart from the
// view, so that a caller does not pull the conversation view in.
import { closeNavDrawer } from "../../app/useNavDrawer.ts";
import { openProjectPane } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { mobileMatches } from "../../lib/device.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { popoutMode } from "../../lib/popoutMode.ts";
import { sessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { isManagedSession } from "../../types/session.ts";
import type { Session } from "../../types/session.ts";
import { useProjectsStore } from "./store.ts";

export interface OpenProjectOpts {
  /** Open in another pane, when none shows the project or its coordinator yet. */
  split?: boolean;
  /** A keyboard user lands on the project's pane instead of staying where the key was pressed. */
  byKeyboard?: boolean;
  /** The coordinator to show, for a caller that knows it before the session list does. */
  coordinator?: string;
}

const projectListed = (projectId: string): boolean => {
  const { owner, projects } = useProjectsStore.getState();
  return owner === foldScopeKey() && !!projects?.some((p) => p.id === projectId);
};

/** The session list, or nothing while it is still another member's or tenant's. */
const currentSessions = (): Session[] => {
  const { sessions, owner } = useSessionsStore.getState();
  return sessionListIsCurrent(owner, foldScopeKey()) ? sessions : [];
};

const coordinatorOf = (projectId: string): Session | undefined =>
  currentSessions().find((s) => s.coordinator && s.projectId === projectId);

/** The project this session coordinates now, "" when the Console knows of none: then the session
 *  opens as any other. */
export function coordinatedProject(name: string): string {
  const s = currentSessions().find((x) => x.name === name);
  return s?.coordinator && s.projectId && projectListed(s.projectId) ? s.projectId : "";
}

/** For a link that can arrive before the projects were read (a push tap at boot): the read to wait
 *  for when the session says it coordinates a project that is not listed, null when none is needed. */
export function readCoordinatedProject(name: string): Promise<void> | null {
  const s = currentSessions().find((x) => x.name === name);
  return s?.coordinator && s.projectId && !projectListed(s.projectId) ? useProjectsStore.getState().load() : null;
}

/** Opens a project's pane, or focuses the one that shows it, with its coordinator's conversation.
 *  The phone's drawer closes with the layout change, as on any navigation, so it is closed by hand
 *  only when there is none. Closing it early would pop its history entry, which cancels the
 *  confirmation an unsaved file is waiting on. */
export function openProject(projectId: string, { split = false, byKeyboard = false, coordinator: known }: OpenProjectOpts = {}): void {
  const { layout, commitAction } = useLayoutStore.getState();
  const lead = coordinatorOf(projectId);
  const coordinator = known ?? lead?.name ?? "";
  const next = openProjectPane(layout, projectId, coordinator, {
    // A minimal pop-out tab has one pane by design.
    split: split && popoutMode() !== "popout",
    single: popoutMode() === "popout",
    phone: mobileMatches(),
    managed: isManagedSession(currentSessions().find((s) => s.name === coordinator)),
  });
  if (JSON.stringify(next) === JSON.stringify(layout)) closeNavDrawer();
  void commitAction(next).then((opened) => {
    if (!opened || !byKeyboard) return;
    requestAnimationFrame(() => {
      const views = document.querySelectorAll<HTMLElement>("[data-project-view]");
      [...views].find((el) => el.dataset.projectView === projectId)?.focus();
    });
  });
}

/** From the left pane's own buttons. */
export function openProjectFromRail(projectId: string, byKeyboard: boolean): void {
  openProject(projectId, { byKeyboard });
}
