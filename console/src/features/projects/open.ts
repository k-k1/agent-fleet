// openProject opens a project's pane, or focuses the one that shows it. Apart from the view, so
// that a caller does not pull the conversation view in.
import { closeNavDrawer } from "../../app/useNavDrawer.ts";
import { allCells, openActive } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";

export function openProject(projectId: string): void {
  useLayoutStore.getState().openTarget({ content: { kind: "project", projectId } });
}

/** From the left pane: a keyboard user lands on the project's pane instead of staying in a list
 *  that is gone. The phone's drawer closes with the layout change, as on any navigation, so it is
 *  closed by hand only when there is none. Closing it early would pop its history entry, which
 *  cancels the confirmation an unsaved file is waiting on. */
export function openProjectFromRail(projectId: string, byKeyboard: boolean): void {
  const { layout, commitAction } = useLayoutStore.getState();
  const next = openActive(layout, { content: { kind: "project", projectId } });
  if (JSON.stringify(next) === JSON.stringify(layout)) closeNavDrawer();
  void commitAction(next).then((opened) => {
    if (!opened || !byKeyboard) return;
    requestAnimationFrame(() => {
      const views = document.querySelectorAll<HTMLElement>("[data-project-view]");
      [...views].find((el) => el.dataset.projectView === projectId)?.focus();
    });
  });
}

/** The same with the coordinator's conversation showing: a narrow pane that is there already can be
 *  on its list of sessions. */
export function openProjectTalk(projectId: string): void {
  openProject(projectId);
  const { layout, setPaneTarget } = useLayoutStore.getState();
  for (const { id, content: c } of allCells(layout).flatMap((x) => x.views)) {
    if (c.kind === "project" && c.projectId === projectId && c.showList) setPaneTarget(id, { content: { kind: "project", projectId } });
  }
}
