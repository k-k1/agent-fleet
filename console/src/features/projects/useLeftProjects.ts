// The projects as the left pane reads them: the Active view groups by them and the Sessions view
// lists them. Empty while the workspace is not running: the list is the Agent's, and the mirrored
// session list carries no projectId, so a stopped workspace draws both views without projects.
import { useEffect, useMemo, useRef } from "react";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useProjects, useProjectsStore } from "./store.ts";
import { projectLabels } from "./labels.ts";
import type { Project } from "./api.ts";

const NONE: Project[] = [];

export function useLeftProjects(): { projects: Project[]; labels: Map<string, string> } {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects } = useProjects();
  const shown = running ? projects ?? NONE : NONE;
  const labels = useMemo(() => projectLabels(shown), [shown]);
  return { projects: shown, labels };
}

/** Keeps the list read for the views above. The Projects section runs it: the Sessions view is
 *  mounted from the start, and the other views ask for nothing themselves. */
export function useLoadLeftProjects(): void {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects, scope } = useProjects();
  const load = useProjectsStore((s) => s.load);
  const listCurrent = useSessionListIsCurrent();
  // A session naming a project the list does not hold is a project made since it was read (in the
  // dialog of another tab, or by another device).
  const unknown = useSessionsStore((s) =>
    projects === null
      ? ""
      : [...new Set(s.sessions.map((x) => x.projectId).filter((id): id is string => !!id && !projects.some((p) => p.id === id)))].sort().join(","),
  );
  // What the last read was asked for. The ids leaving again (the read brought them) asks nothing.
  const asked = useRef<{ scope: string; unknown: string } | null>(null);
  useEffect(() => {
    if (!running || !listCurrent) {
      asked.current = null;
      return;
    }
    const last = asked.current;
    if (last?.scope === scope && (unknown === "" || unknown === last.unknown)) return;
    asked.current = { scope, unknown };
    void load();
  }, [running, listCurrent, scope, unknown, load]);
  // A project deleted or made elsewhere with no session to show for it: read again on return.
  useEffect(() => {
    if (!running) return;
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, [running, load]);
}

/** The label of one session's project, "" when it has none or the project is not listed. Reads
 *  what is there and asks for nothing: a row is drawn many times over. */
export function useProjectLabel(projectId: string | undefined): string {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects } = useProjects();
  if (!running || !projectId || !projects) return "";
  return projectLabels(projects).get(projectId) || "";
}
