// The projects as the left pane reads them: the Active view groups by them and the Sessions view
// lists them. Empty while the workspace is not running: the list is the Agent's, and the mirrored
// session list carries no projectId, so a stopped workspace draws both views without projects.
import { useEffect, useMemo, useRef, useSyncExternalStore } from "react";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { foldScopeKey, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useProjects, useProjectsStore } from "./store.ts";
import { labelsOf } from "./labels.ts";
import type { Project } from "./api.ts";

const NONE: Project[] = [];

/** The waits before a failed read is tried again; after the last one, the next return to the tab,
 *  restart or new project id reads. */
export const RETRY_MS = [3_000, 15_000, 60_000];

export function useLeftProjects(): { projects: Project[]; labels: Map<string, string> } {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects } = useProjects();
  const shown = running ? projects ?? NONE : NONE;
  const labels = useMemo(() => labelsOf(shown), [shown]);
  return { projects: shown, labels };
}

/** Keeps the list read for the views above. The Projects section runs it: the Sessions view is
 *  mounted from the start, and the other views ask for nothing themselves. */
export function useLoadLeftProjects(): void {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { projects, scope } = useProjects();
  const load = useProjectsStore((s) => s.load);
  const failures = useProjectsStore((s) => (s.owner === scope ? s.failures : 0));
  const listCurrent = useSessionListIsCurrent();
  const active = running && listCurrent;

  // Once per scope and per start of the workspace.
  const asked = useRef(new Set<string>());
  useEffect(() => {
    if (!active) return;
    asked.current = new Set();
    useProjectsStore.setState({ failures: 0 });
    void load();
  }, [active, scope, load]);

  // A session naming a project the list does not hold is a project made since it was read (in the
  // dialog of another tab, or by another device). Each id is asked about once: one that stays
  // unknown (a deleted project) must not read again every time the other unknown ids change.
  const unknown = useSessionsStore((s) =>
    projects === null
      ? ""
      : [...new Set(s.sessions.map((x) => x.projectId).filter((id): id is string => !!id && !projects.some((p) => p.id === id)))].sort().join(","),
  );
  useEffect(() => {
    if (!active) return;
    const fresh = unknown.split(",").filter((id) => id && !asked.current.has(id));
    if (!fresh.length) return;
    for (const id of fresh) asked.current.add(id);
    void load();
  }, [active, unknown, load]);

  useEffect(() => {
    if (!active || failures < 1 || failures > RETRY_MS.length) return;
    const t = setTimeout(() => void load(), RETRY_MS[failures - 1]);
    return () => clearTimeout(t);
  }, [active, scope, failures, load]);

  // A project renamed or deleted elsewhere shows no new id: read again on return.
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
 *  what is there and asks for nothing, and redraws its row only when the label changes. */
export function useProjectLabel(projectId: string | undefined): string {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const scope = useSyncExternalStore(subscribeFoldScope, foldScopeKey);
  return useProjectsStore((s) =>
    running && projectId && s.owner === scope && s.projects ? labelsOf(s.projects).get(projectId) || "" : "",
  );
}
