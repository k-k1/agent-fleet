// openProject opens a project's pane, or focuses the one that shows it. Apart from the view, so
// that a caller does not pull the conversation view in.
import { allCells } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";

export function openProject(projectId: string): void {
  useLayoutStore.getState().openTarget({ content: { kind: "project", projectId } });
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
