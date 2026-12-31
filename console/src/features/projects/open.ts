// openProject opens a project's pane, or focuses the one that shows it. Apart from the view, so
// that a caller does not pull the conversation view in.
import { useLayoutStore } from "../../layout/store.ts";

export function openProject(projectId: string): void {
  useLayoutStore.getState().openTarget({ content: { kind: "project", projectId } });
}
